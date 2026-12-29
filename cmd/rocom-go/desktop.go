package main

// Windows 桌面版的启动体验:日志落盘 + 自动开浏览器。
//
// 背景:exe 双击运行时黑窗口就是用户唯一的排查入口,窗口一关日志全没;
// 而用户又常常「关掉窗口后想回看刚才发生了什么」。故把日志同时写一份到
// 可执行文件同目录的 logs/ 下,按天分文件,保留最近若干份。
//
// 自动开浏览器:首次监听成功后打开 http://127.0.0.1:<port>/?account=...
// (不带路径与账号,交给前端自己记住上次选择),省去用户手敲地址。

import (
	"bytes"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"time"
)

const (
	logKeepFiles = 7 // 保留最近 7 天的日志
	logDirName   = "logs"
	// logMaxFileBytes 是单个日志文件的软上限(10MB):超过就按行裁掉最旧的 1/4,
	// 避免长时间挂机日志文件无限膨胀(用户要求「exe 自己去除前面的日志」)。
	logMaxFileBytes = 10 << 20
)

// multiWriter 让日志同时进 stdout(黑窗口可见)与文件。
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// teeWriter 依次写多个 writer,**某个失败也继续写下一个**。
//
// 与 io.MultiWriter 的区别就在这里:后者遇错即停。Windows GUI 子系统下
// os.Stdout 是无效句柄(没有控制台),先写它会报错,把后面的日志文件写出
// 整个短路掉 —— 实测「窗口有日志、logs\ 里只有 BOM」。
type teeWriter struct {
	ws []io.Writer
}

func (t *teeWriter) Write(p []byte) (int, error) {
	for _, w := range t.ws {
		_, _ = w.Write(p) // 忽略单个 writer 的错误,继续下一个
	}
	return len(p), nil
}

// setupLogging 把标准日志同时写到控制台和 logs/rocom-YYYYMMDD.log。
//
// 返回清理函数(关闭文件)。拿不到可写目录时静默降级为「只写控制台」——
// 日志落盘失败不该让程序起不来。
func setupLogging() func() {
	exe, err := os.Executable()
	if err != nil {
		return func() {}
	}
	dir := filepath.Join(filepath.Dir(exe), logDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return func() {}
	}
	name := filepath.Join(dir, "rocom-"+time.Now().Format("20060102")+".log")
	// 新文件先写 UTF-8 BOM:Windows 记事本靠它判定编码,否则中文日志会显示成乱码
	// (用户打开日志是为了看内容,乱码等于没有日志)。
	newFile := false
	if st, err := os.Stat(name); err != nil || st.Size() == 0 {
		newFile = true
	}
	f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return func() {}
	}
	if newFile {
		_, _ = f.Write([]byte{0xEF, 0xBB, 0xBF})
	}
	// ⚠️ 不能用 io.MultiWriter:它**遇错即停**。Windows GUI 子系统(-H windowsgui)
	// 下没有控制台,os.Stdout 是无效句柄 —— 先写 stdout 会立刻报错,后面的
	// 文件写出就被短路掉了(实测:窗口日志正常、logs\ 里却只有 3 字节的 BOM)。
	// 这里用「一个失败也照样写下一个」的 teeWriter。
	log.SetOutput(&teeWriter{ws: []io.Writer{os.Stdout, &syncWriter{w: f}}})
	// GUI 模式下把日志同时排队投给窗口(窗口可能还没建好 —— 队列会先攒着,
	// 等窗口的 EDIT 控件就绪后一次性刷进去,启动那几行就不会丢)。
	// 非 Windows 的 guiLogHook 是恒等函数,不接窗口。
	log.SetOutput(guiLogHook(log.Writer()))
	pruneLogs(dir)
	trimLogFile(name)
	// 每秒刷盘一次:os.File 本身无缓冲,但多路写入 + 控制台重定向时,
	// 崩溃/强杀(kill -9、任务管理器结束进程)可能让最后几行丢失。
	// 定期 Sync 能把窗口压到 1 秒内,用户「刚看到的日志」基本不会丢。
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		n := 0
		for {
			select {
			case <-t.C:
				_ = f.Sync()
				// 每 30 秒检查一次单文件大小,超上限就裁掉最旧的 1/4。
				n++
				if n >= 30 {
					n = 0
					trimLogFile(name)
				}
			case <-stop:
				return
			}
		}
	}()
	return func() {
		close(stop)
		_ = f.Sync()
		_ = f.Close()
	}
}

// pruneLogs 只保留最近的 logKeepFiles 份日志。
func pruneLogs(dir string) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range ents {
		if !e.IsDir() && filepath.Ext(e.Name()) == ".log" {
			names = append(names, e.Name())
		}
	}
	if len(names) <= logKeepFiles {
		return
	}
	sort.Strings(names)
	for _, n := range names[:len(names)-logKeepFiles] {
		_ = os.Remove(filepath.Join(dir, n))
	}
}

// trimLogFile 当单个日志文件超过 logMaxFileBytes 时,按行裁掉最旧的 1/4
// (保留 UTF-8 BOM 与完整行),防止挂机多天后日志文件无限膨胀。
// f 是以 O_APPEND 打开的,覆写后下次写入自动落到新末尾,不会串位。
func trimLogFile(name string) {
	trimLogFileLimit(name, logMaxFileBytes)
}

func trimLogFileLimit(name string, maxBytes int64) {
	st, err := os.Stat(name)
	if err != nil || st.Size() <= maxBytes {
		return
	}
	b, err := os.ReadFile(name)
	if err != nil {
		return
	}
	bom := []byte(nil)
	if bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}) {
		bom, b = b[:3], b[3:]
	}
	lines := bytes.Split(b, []byte("\n"))
	drop := len(lines) / 4
	if drop <= 0 {
		return
	}
	rest := bytes.Join(lines[drop:], []byte("\n"))
	out := make([]byte, 0, len(bom)+len(rest))
	out = append(out, bom...)
	out = append(out, rest...)
	if err := os.WriteFile(name, out, 0o644); err != nil {
		return
	}
	log.Printf("日志文件已自动清除旧内容: %d → %d 字节", st.Size(), len(out))
}

// openBrowser 尽力打开系统默认浏览器;失败不影响服务。
func openBrowser(url string) {
	switch runtime.GOOS {
	case "windows":
		// 用 rundll32 而不是 `cmd /c start`:后者在路径含空格/& 时会解析出错。
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		_ = exec.Command("open", url).Start()
	default:
		_ = exec.Command("xdg-open", url).Start()
	}
}

// webURLFor 把 -addr 换成浏览器能访问的地址(:4939 → http://127.0.0.1:4939)。
func webURLFor(addr string, tls bool) string {
	host, port := "127.0.0.1", "4939"
	if addr != "" {
		if i := lastIndexByte(addr, ':'); i >= 0 {
			if addr[:i] != "" && addr[:i] != "0.0.0.0" && addr[:i] != "[::]" {
				host = addr[:i]
			}
			port = addr[i+1:]
		}
	}
	scheme := "http"
	if tls {
		scheme = "https"
	}
	return scheme + "://" + host + ":" + port + "/"
}

func lastIndexByte(s string, c byte) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == c {
			return i
		}
	}
	return -1
}

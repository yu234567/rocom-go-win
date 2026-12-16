//go:build windows

package main

// Windows 图形界面:主窗口 + 「打开网页 / 重连游戏 / 退出」按钮 + 实时日志区。
//
// 为什么用原生 Win32 而不是引入 GUI 框架:项目要求单文件可执行、零外部依赖,
// syscall 直调 user32 足够画这样一个窗口,不增加任何体积。
//
// 「重连游戏」= 用 Windows 防火墙临时阻断**游戏服务器那一跳(远端 IP:8195)**,
// 5 秒后恢复。只断游戏、不影响本机其它网络 —— 比禁用网卡温和得多,也正是
// 命令行时代让用户手动「断网再恢复」要达成的事(游戏重连时会重新协商会话密钥)。

import (
	"fmt"
	"io"
	"log"
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/zxsos/rocom-go-parse/capture"
)

var (
	user32 = syscall.NewLazyDLL("user32.dll")
	gdi32  = syscall.NewLazyDLL("gdi32.dll")

	pRegisterClassExW = user32.NewProc("RegisterClassExW")
	pCreateWindowExW  = user32.NewProc("CreateWindowExW")
	pDefWindowProcW   = user32.NewProc("DefWindowProcW")
	pGetMessageW      = user32.NewProc("GetMessageW")
	pTranslateMessage = user32.NewProc("TranslateMessage")
	pDispatchMessageW = user32.NewProc("DispatchMessageW")
	pPostQuitMessage  = user32.NewProc("PostQuitMessage")
	pSendMessageW     = user32.NewProc("SendMessageW")
	pPostMessageW     = user32.NewProc("PostMessageW")
	pShowWindow       = user32.NewProc("ShowWindow")
	pUpdateWindow     = user32.NewProc("UpdateWindow")
	pLoadCursorW      = user32.NewProc("LoadCursorW")
	pCreateFontW  = gdi32.NewProc("CreateFontW")
	pSetWindowPos = user32.NewProc("SetWindowPos")
	procMessageBoxW = user32.NewProc("MessageBoxW")

	// ⚠️ GetModuleHandleW 属于 kernel32,不是 user32 —— 放错 DLL 会在启动时
	// panic("Failed to find ... procedure"),而且 GUI 子系统没有控制台,
	// 用户只会看到窗口没出现、什么都没发生。
	kernel32          = syscall.NewLazyDLL("kernel32.dll")
	pGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")
)

const (
	wsOverlappedWindow = 0x00CF0000
	wsVisible          = 0x10000000
	wsChild            = 0x40000000
	wsBorder           = 0x00800000
	wsVScroll          = 0x00200000
	wsTabStop          = 0x00010000
	esMultiline        = 0x0004
	esAutoVScroll      = 0x0040
	esReadOnly         = 0x0800
	swShow             = 5
	wmDestroy          = 0x0002
	wmCommand          = 0x0111
	wmClose            = 0x0010
	wmSetFont          = 0x0030
	wmGetTextLength    = 0x000E
	wmVScroll          = 0x0115
	wmAppLog           = 0x8001 // WM_APP+1
	emSetSel           = 0x00B1
	emReplaceSel       = 0x00C2
	sbVert             = 1
	sbBottom           = 7
	idOpenWeb          = 1001
	idReconnect        = 1002
	idExit             = 1003
	idLog              = 1004
)

type wndClassEx struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type msgStruct struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      struct{ X, Y int32 }
}

func u16(s string) *uint16 { p, _ := syscall.UTF16PtrFromString(s); return p }

// GUI 开关:默认开窗口,传了 -nogui 就走命令行。
// 包成函数是为了让非 Windows 平台的 gui_other.go 提供同名符号时两边都能编译。
var guiEnabled = true

func useGUIMode() bool    { return guiEnabled }
func setUseGUIMode(v bool) { guiEnabled = v }

// —— 日志投递 ——
var (
	uiHwnd    uintptr // 主窗口
	logHwnd   uintptr // 日志编辑框
	logMu     sync.Mutex
	logQueue  []string
	logReady  bool
)

// guiLogWriter 把写进来的日志排进队列并唤醒 UI 线程追加,同时透传给原输出。
type guiLogWriter struct{ echo io.Writer }

// guiLogHook 由 setupLogging 调用:把「原有输出」包一层,让日志同时进窗口队列。
//
// 这样 setupLogging 一装好(远早于窗口建好)日志就已经在排队了:启动那几行
// (Web 界面 / 抓包配置…)不会因为「窗口还没准备好」而丢掉。
func guiLogHook(orig io.Writer) io.Writer { return guiLogWriter{echo: orig} }

func (g guiLogWriter) Write(p []byte) (int, error) {
	if g.echo != nil {
		_, _ = g.echo.Write(p)
	}
	logMu.Lock()
	logQueue = append(logQueue, string(p))
	if len(logQueue) > 800 {
		logQueue = logQueue[len(logQueue)-400:]
	}
	ready := logReady
	logMu.Unlock()
	if ready && uiHwnd != 0 {
		pPostMessageW.Call(uiHwnd, wmAppLog, 0, 0)
	}
	return len(p), nil
}

func drainLog() {
	if logHwnd == 0 {
		return
	}
	logMu.Lock()
	batch := logQueue
	// 每次只取最多 30 条:日志洪峰时(启动一口气打 50+ 行),
	// 一次性 SendMessage(emReplaceSel) 大文本会让 UI 线程卡住 —— 实测窗口假死。
	if len(batch) > 30 {
		logQueue = append([]string(nil), batch[30:]...)
		batch = batch[:30]
	} else {
		logQueue = nil
	}
	more := len(logQueue) > 0
	logMu.Unlock()
	if len(batch) == 0 {
		return
	}
	text := strings.Join(batch, "")
	// Win32 的 EDIT 控件只认 \r\n 换行:Go 的 log 输出的是 \n,
	// 直接塞进去会全部挤成一行(实测「…Web 界面:http://localhost:4939…2 秒后…」连成一坨)。
	if !strings.Contains(text, "\r\n") {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	n, _, _ := pSendMessageW.Call(logHwnd, wmGetTextLength, 0, 0)
	pSendMessageW.Call(logHwnd, emSetSel, n, n)
	// ⚠️ 必须转 UTF-16:直接把 UTF-8 字节传进去,编辑框会按本地 ANSI 解释,
	// 中文全变乱码(实测「鐏啝」那种)。Unicode 版控件只认 UTF-16。
	u, err := syscall.UTF16FromString(text)
	if err != nil || len(u) == 0 {
		return
	}
	buf := u
	// wParam=0:不把这次插入放进撤销栈。传 1(可撤销)时 EDIT 控件会无限增长
	// 撤销缓冲区,日志越写越多、越来越慢,最终 UI 线程卡死。
	pSendMessageW.Call(logHwnd, emReplaceSel, 0, uintptr(unsafe.Pointer(&buf[0])))
	pSendMessageW.Call(logHwnd, wmVScroll, sbVert, sbBottom)
	if more {
		// 本批只写了 30 条,队列里还有:主动再投一条消息继续处理,
		// 否则剩余的日志要等到下次有新日志写入才会显示(实测会「卡住不动」)。
		pPostMessageW.Call(uiHwnd, wmAppLog, 0, 0)
	}
}

// runGUI 建主窗口并进入消息循环,阻塞直到用户关窗。
func runGUI(webURL string, openOnStart bool) error {
	// ⚠️ 必须锁定 OS 线程:Windows 的窗口消息队列绑定在**创建窗口的那个线程**上,
	// 而 Go 的 goroutine 会被调度到不同线程。不锁的话 GetMessageW 可能跑到别的
	// 线程上执行,窗口线程收不到消息 → 整个窗口无响应(Responding=False 卡死)。
	// 这是「有时正常、有时卡死」的根因。
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hInst, _, _ := pGetModuleHandleW.Call(0)
	cursor, _, _ := pLoadCursorW.Call(0, 32512) // IDC_ARROW

	cls := u16("RocomGoMain")
	wc := wndClassEx{
		lpfnWndProc:   syscall.NewCallback(windowProc),
		hInstance:     hInst,
		hCursor:       cursor,
		hbrBackground: 6,
		lpszClassName: cls,
	}
	wc.cbSize = uint32(unsafe.Sizeof(wc))
	if r, _, err := pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return fmt.Errorf("注册窗口类失败: %v", err)
	}

	const winW, winH = 780, 560
	h, _, err := pCreateWindowExW.Call(0,
		uintptr(unsafe.Pointer(cls)),
		uintptr(unsafe.Pointer(u16("洛克王国地图助手  rocom-go"))),
		wsOverlappedWindow|wsVisible,
		80, 60, winW, winH, 0, 0, hInst, 0)
	if h == 0 {
		return fmt.Errorf("创建窗口失败: %v", err)
	}
	uiHwnd = h

	font, _, _ := pCreateFontW.Call(
		uintptr(0xFFFFFFF0), // -16
		0, 0, 0, 400, 0, 0, 0, 134, 0, 0, 5, 0,
		uintptr(unsafe.Pointer(u16("Microsoft YaHei UI"))))

	mk := func(class, text string, style uintptr, x, y, w, hh int32, id int32) uintptr {
		c, _, _ := pCreateWindowExW.Call(0,
			uintptr(unsafe.Pointer(u16(class))),
			uintptr(unsafe.Pointer(u16(text))),
			style, uintptr(x), uintptr(y), uintptr(w), uintptr(hh),
			h, uintptr(id), 0, 0)
		if font != 0 && c != 0 {
			pSendMessageW.Call(c, wmSetFont, font, 0)
		}
		return c
	}

	mk("BUTTON", "打开网页", wsChild|wsVisible|wsTabStop, 20, 14, 140, 36, idOpenWeb)
	mk("BUTTON", "重连游戏", wsChild|wsVisible|wsTabStop, 172, 14, 140, 36, idReconnect)
	mk("BUTTON", "退出", wsChild|wsVisible|wsTabStop, 324, 14, 100, 36, idExit)
	mk("STATIC", "重连游戏 = 断开游戏连接让其重连(复用 Npcap,不需管理员,不影响其它网络)",
		wsChild|wsVisible, 20, 56, 740, 20, 0)

	logHwnd = mk("EDIT", "",
		wsChild|wsVisible|wsBorder|wsVScroll|esMultiline|esAutoVScroll|esReadOnly,
		20, 84, 730, 420, idLog)

	// 日志的「进窗口」那层在 setupLogging 里就已经套好了(guiLogHook),这里只需
	// 把「窗口就绪」标上,并把此前积压的日志一次性刷进去。
	// ⚠️ 不要再 log.SetOutput 一次:那会把 setupLogging 装的「文件写出」顶掉
	//    (实测 GUI 模式下 logs\ 只剩启动两行就是这么来的)。
	logMu.Lock()
	logReady = true
	logMu.Unlock()
	drainLog() // 把窗口建好前攒下的日志(Web 界面 / 抓包配置 …)补上

	pShowWindow.Call(h, swShow)
	pUpdateWindow.Call(h)
	log.Printf("就绪。日志实时显示在这里,同时写入 exe 同目录 logs\\ 文件夹。")

	webURLShared = webURL
	if openOnStart {
		// 首次启动自动开浏览器(与命令行模式一致);之后用户自己点「打开网页」。
		go func() {
			time.Sleep(2 * time.Second)
			openBrowser(webURL)
		}()
	}

	var m msgStruct
	for {
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		pDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	// 窗口关闭 = 用户要退出整个程序:抓包与 Web 服务都在本进程里,直接结束。
	log.Printf("窗口已关闭,退出。")
	// 给日志一点时间落盘,再硬退出(主 goroutine 还阻塞在 RunLive 里,不会自己返回)。
	time.Sleep(200 * time.Millisecond)
	os.Exit(0)
	return nil
}

var webURLShared string

func windowProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmAppLog:
		drainLog()
		return 0
	case wmCommand:
		switch int32(wParam & 0xFFFF) {
		case idOpenWeb:
			// 不要在 UI 线程里调 rundll32:它偶尔会等待浏览器进程,让整个窗口假死。
			// 丢到 goroutine 里,UI 立刻继续响应。
			go func() {
				openBrowser(webURLShared)
				log.Printf("已在浏览器打开 %s", webURLShared)
			}()
		case idReconnect:
			go reconnectGame()
		case idExit:
			pPostQuitMessage.Call(0)
		}
		return 0
	case wmClose, wmDestroy:
		pPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := pDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
}

// reconnectGame 用 Npcap 发 RST 断开当前游戏连接(不需要管理员)。
//
// 防火墙和 SetTcpEntry 都需要管理员权限(实测非管理员下分别「拒绝访问」和
// 返回 317)。Npcap 发包不需要提权 —— 本程序已经在用 Npcap 抓包。
// RST 的 Seq/Ack 方向必须对(见 capture/reset.go 的注释),填反了包发出去了
// 但连接不断。
func reconnectGame() {
	log.Printf("重连游戏:正在断开当前游戏连接…")
	ok, msg := capture.BreakGameConnection()
	if !ok {
		log.Printf("  失败: %s", msg)
		return
	}
	log.Printf("  %s。游戏会自动重连并重新协商密钥,稍等几秒即可。", msg)
}

//go:build windows
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// web 预设导入:把浏览器里的地图页配置(JSON)拖到 exe 窗口上即可写回网页。
//
// 为什么必须绕一圈:地图页的配置存在**浏览器 localStorage**,而 localStorage
// 只能由页面脚本写 —— exe 是原生进程,读得了文件但改不了浏览器存储。故流程是:
//
//	拖入 .json → exe 解析并 POST /api/preset/web(暂存在服务端)→ 自动打开
//	http://localhost:4939/#/import-preset → 页面取走并写 localStorage → 提示完成
//
// 拖拽用 Shell API(DragAcceptFiles + WM_DROPFILES),这是 Windows 上唯一
// 不需要 OLE 初始化就能工作的方式 —— DoDragDrop 那套要 CoInitialize,和
// GUI 线程的消息循环混在一起容易出问题。

var (
	shell32            = syscall.NewLazyDLL("shell32.dll")
	pDragAcceptFiles   = shell32.NewProc("DragAcceptFiles")
	pDragQueryFileW    = shell32.NewProc("DragQueryFileW")
	pDragFinish        = shell32.NewProc("DragFinish")
)

// WM_DROPFILES:DragAcceptFiles 之后文件拖进窗口就收到这条消息。
// 单独声明成 uint32,与 windowProc 的 msg 类型一致。
const wmDropFiles uint32 = 0x0233

// enableDropFiles 让指定窗口接受文件拖放。必须在窗口创建之后调用。
func enableDropFiles(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	pDragAcceptFiles.Call(hwnd, 1)
}

// handleDropFiles 处理 WM_DROPFILES:读取拖入的文件并逐个导入。
//
// 支持一次拖多个文件(顺次处理),也接受 .txt(内容仍是 JSON)。
func handleDropFiles(hDrop uintptr) {
	// DragQueryFileW(wParam, 0xFFFFFFFF, NULL, 0) 返回文件个数(第一个返回值)。
	nr, _, _ := pDragQueryFileW.Call(hDrop, 0xFFFFFFFF, 0, 0)
	n := uint32(nr)
	if n == 0 {
		pDragFinish.Call(hDrop)
		return
	}
	paths := make([]string, 0, n)
	for i := uint32(0); i < n; i++ {
		buf := make([]uint16, 1024)
		lr, _, _ := pDragQueryFileW.Call(hDrop, uintptr(i), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		ln := uint32(lr)
		if ln == 0 {
			continue
		}
		paths = append(paths, syscall.UTF16ToString(buf[:ln]))
	}
	pDragFinish.Call(hDrop)
	// 真正的导入(读文件/校验/HTTP/弹框)扔到 goroutine:
	// 这是窗口消息线程,同步做会卡住界面(拖完文件窗口一动不动)。
	go func() {
		for _, p := range paths {
			importWebPresetFile(p)
		}
	}()
}

// importWebPresetFile 读一个预设文件、校验、POST 给后端,然后打开导入页。
func importWebPresetFile(path string) {
	log.Printf("导入 web 预设:%s", path)
	ext := strings.ToLower(filepath.Ext(path))
	if ext != ".json" && ext != ".txt" {
		showInfoDialog("预设导入失败",
			fmt.Sprintf("只支持 .json / .txt 文件,收到的是 \"%s\"", ext))
		log.Printf("  跳过:扩展名不支持 %s", ext)
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		showInfoDialog("预设导入失败", "读文件失败:"+err.Error())
		log.Printf("  读文件失败: %v", err)
		return
	}
	// 先本地校验一遍 JSON 与键名前缀,给用户明确的错误提示(比后端 400 好懂)。
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		showInfoDialog("预设导入失败", "文件不是合法 JSON:\n"+err.Error())
		log.Printf("  JSON 解析失败: %v", err)
		return
	}
	if inner, ok := raw["preset"].(map[string]any); ok {
		raw = inner
	}
	known := 0
	for k := range raw {
		if isPresetKey(k) {
			known++
		}
	}
	if known == 0 {
		showInfoDialog("预设导入失败",
			"这个文件里没有任何 web 预设键(应以 map. 开头,或 rangeRules.v1 等)。\n\n"+
				"请用网页 #/import-preset 页面的「导出当前预设」按钮导出。")
		log.Printf("  没有可识别的键")
		return
	}

	// POST 给后端(PUT,见 internal/server/api_preset.go)。
	u := webBaseURL() + "/api/preset/web"
	req, err := http.NewRequest(http.MethodPut, u, strings.NewReader(string(data)))
	if err != nil {
		showInfoDialog("预设导入失败", err.Error())
		return
	}
	req.Header.Set("Content-Type", "application/json")
	// 加超时:本地服务不可达时不能一直挂着(拖拽是用户主动动作,卡住会以为死机)。
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		showInfoDialog("预设导入失败",
			"连不上本地服务:\n"+err.Error()+"\n\n请确认 exe 仍在运行。")
		log.Printf("  POST 失败: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		buf := make([]byte, 512)
		n, _ := resp.Body.Read(buf)
		showInfoDialog("预设导入失败",
			fmt.Sprintf("服务端返回 %d:\n%s", resp.StatusCode, string(buf[:n])))
		log.Printf("  POST 返回 %d: %s", resp.StatusCode, string(buf[:n]))
		return
	}

	log.Printf("  已交给网页端 %d 个键,正在打开导入页", known)
	// 打开导入页:页面会自己取走预设写 localStorage 并给出结果提示。
	openBrowser(webBaseURL() + "/#/import-preset")
}

// webBaseURL 返回本机 web 地址(用 GUI 启动时记下的那个,与「打开网页」一致)。
func webBaseURL() string {
	if u := strings.TrimRight(webURLShared, "/"); u != "" {
		return u
	}
	return "http://127.0.0.1:4939"
}

// showInfoDialog 弹一个信息框(拖拽是用户主动动作,失败必须让他看见)。
func showInfoDialog(title, text string) {
	procMessageBoxW.Call(0,
		uintptr(unsafe.Pointer(u16(text))),
		uintptr(unsafe.Pointer(u16(title))),
		0x00000040) // MB_ICONINFORMATION
}

// isPresetKey 判断一个 localStorage 键是否属于 web 预设。
// 与前端 web/src/data/presetKeys.js 的 PRESET_KEYS、后端 api_preset.go 的
// isPresetKey 三处口径一致 —— 否则导出的键会被导入端过滤掉。
func isPresetKey(k string) bool {
	if strings.HasPrefix(k, "map.") {
		return true
	}
	switch k {
	case "rangeRules.v1", "petListFilter", "showcaseCards", "eggGuessCache.v1":
		return true
	}
	return false
}

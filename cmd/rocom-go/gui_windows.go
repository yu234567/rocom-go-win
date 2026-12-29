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
	"path/filepath"
	"runtime"
	"strconv"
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
	pLoadIconW        = user32.NewProc("LoadIconW")
	pGetWindowTextW   = user32.NewProc("GetWindowTextW")
	pSetWindowTextW   = user32.NewProc("SetWindowTextW")
	pCreateFontW  = gdi32.NewProc("CreateFontW")
	pSetWindowPos = user32.NewProc("SetWindowPos")
	procMessageBoxW = user32.NewProc("MessageBoxW")
	pCreateSolidBrush = gdi32.NewProc("CreateSolidBrush")
	pCreatePen        = gdi32.NewProc("CreatePen")
	pSelectObject     = gdi32.NewProc("SelectObject")
	pRoundRect        = gdi32.NewProc("RoundRect")
	pSetTextColor     = gdi32.NewProc("SetTextColor")
	pSetBkColor       = gdi32.NewProc("SetBkColor")
	pSetBkMode        = gdi32.NewProc("SetBkMode")
	pDrawTextW        = user32.NewProc("DrawTextW")
	pGetClientRect    = user32.NewProc("GetClientRect")
	pRegisterHotKey   = user32.NewProc("RegisterHotKey")
	pUnregisterHotKey = user32.NewProc("UnregisterHotKey")
	pSetFocus         = user32.NewProc("SetFocus")
	pGetKeyState      = user32.NewProc("GetKeyState")
	pCallWindowProcW  = user32.NewProc("CallWindowProcW")
	// DPI:pGetDpiForSystem / pGetDC / pReleaseDC 已在 overlay_windows.go 与
	// dragon_window_windows.go 声明,这里只补 GetDeviceCaps(LOGPIXELSX 回退用)。
	pGetDeviceCaps = gdi32.NewProc("GetDeviceCaps")
	// GetDpiForWindow:窗口实际 DPI(PerMonitor 下以它为准;GetDpiForSystem 在
	// 某些情况下仍返回 96,不可靠 —— 实测在本机 144 的桌面上它拿到了 96)。
	pGetDpiForWindow = user32.NewProc("GetDpiForWindow")

	// ⚠️ GetModuleHandleW 属于 kernel32,不是 user32 —— 放错 DLL 会在启动时
	// panic("Failed to find ... procedure"),而且 GUI 子系统没有控制台,
	// 用户只会看到窗口没出现、什么都没发生。
	kernel32          = syscall.NewLazyDLL("kernel32.dll")
	pGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")
)

const (
	wsOverlappedWindow = 0x00CF0000
	// wsFixedWindow:固定尺寸的顶层窗口。0x00CF0000 是完整 WS_OVERLAPPEDWINDOW
	// (含 WS_THICKFRAME 0x40000 可拖边框 + WS_MAXIMIZEBOX 0x10000 最大化),
	// 用户拖边缘会把控件挤乱 —— 去掉这两项后边框不可拖、也没有最大化按钮:
	//   WS_OVERLAPPED 0x00000000 | WS_CAPTION 0x00C00000 | WS_SYSMENU 0x00080000
	//   | WS_MINIMIZEBOX 0x00020000 = 0x00CA0000
	wsFixedWindow = 0x00CA0000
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
	wmSetText          = 0x000C
	wmGetText          = 0x000D
	wmVScroll          = 0x0115
	wmSize             = 0x0005
	wmGetMinMaxInfo    = 0x0024
	wmDpiChanged       = 0x02E0 // 用户改系统缩放后发来(PerMonitorV2)
	wmAppLog           = 0x8001 // WM_APP+1
	wmAppDpiCheck      = 0x8002 // WM_APP+2:定时检查系统 DPI 是否变了(见 watchDpi)
	emSetSel           = 0x00B1
	emReplaceSel       = 0x00C2
	emSetLimitText     = 0x00C5 // EM_SETLIMITTEXT:多行 EDIT 默认硬上限 30000 字符,必须手动抬高
	sbVert             = 1
	sbBottom           = 7
	idOpenWeb          = 1001
	idReconnect        = 1002
	idExit             = 1003
	idLog              = 1004
	idIntervalEdit     = 1005
	idIntervalApply    = 1006
	idCornerEdit       = 1007
	idMoveOverlay      = 1008
	idToggleOverlay    = 1009
	idWidthEdit        = 1010
	idHeightEdit       = 1011
	idZoomEdit         = 1012
	idZoomMinus        = 1013
	idZoomPlus         = 1014
	idOpacityEdit      = 1015
	idHotkeyEdit       = 1016
	idDragonMove       = 1017
	idPcapExport       = 1018
	wmDrawItem         = 0x002B
	wmCtlColorEdit     = 0x0133
	wmCtlColorStatic   = 0x0138
	wmCtlColorBtn      = 0x0135
	bsOwnerDraw        = 0x000B
	// odsSelected:WM_DRAWITEM 的 itemState 位(ODS_SELECTED,值 1)。按钮被按下/
	// 保持焦点时会置这一位 —— 用它判「按下」,而不是硬写 1(语义更清楚)。
	odsSelected = 0x0001
	wmHotKey           = 0x0312
	wmKeyDown          = 0x0100
	wmSysKeyDown       = 0x0104
	wmKillFocus        = 0x0008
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
	intervalEditHwnd uintptr // 「小窗刷新间隔(ms)」输入框
	cornerEditHwnd   uintptr // 「小窗圆角(px)」输入框
	widthEditHwnd    uintptr // 「小窗宽(px)」输入框
	heightEditHwnd   uintptr // 已废弃(宽高合并为单个「尺寸」框,恒为 0;保留字段避免大改)
	zoomValueHwnd    uintptr // 「地图大小」只读百分比显示
	opacityEditHwnd  uintptr // 「不透明度(%)」输入框
	hotkeyBtnHwnd    uintptr // 「快捷键」按钮(点击后直接按键录制)
	dragonMoveBtnHwnd uintptr // 「信息窗可拖」开关
	hotkeyRegistered bool    // 是否已成功注册全局快捷键
	hotkeyRecording  bool    // 是否正在录制快捷键
	moveBtnHwnd      uintptr // 「移动小窗/锁定小窗」按钮
	overlayBtnHwnd   uintptr // 「原生小窗」开关按钮
	pcapBtnHwnd      uintptr // 「开始抓包/停止抓包」按钮(点击切换)
	subtitleHwnd     uintptr
	tipHwnd          uintptr
	// 现代浅色主题的字体与画刷(进程内只建一次)
	fontNormal      uintptr
	fontTitle       uintptr
	fontSection     uintptr
	fontSmall       uintptr
	brushBg         uintptr
	brushCard       uintptr
	brushEdit       uintptr
	brushLog        uintptr
	brushPrimary    uintptr
	brushPrimaryDn  uintptr
	brushSecond     uintptr
	brushSecondDn   uintptr
	penCard         uintptr
	penInput        uintptr
	uiHwnd    uintptr // 主窗口
	logHwnd   uintptr // 日志编辑框
	logMu     sync.Mutex
	logQueue  []string
	logReady  bool
)

// logMaxChars 是窗口日志区保留的最大字符数(约 1000 行 × 60 字)。超了就按行删最早的
// 非关键行,避免 EDIT 控件无限增长导致重绘/滚动变慢(见 drainLog)。
//
// ⚠️ 实测 Win32 多行 EDIT 控件**默认文本上限只有 30000 字符**(2026-12-29 用真实
// CreateWindowExW + EM_REPLACESEL 逐次追加测出:写到 30000 就不再增长,后续新日志被
// 静默丢弃)。原先这里设 300000,导致 drainLog 的 `n > logMaxChars` 永远不成立、
// 从不裁剪 → 窗口日志到 30000 就卡死在旧内容上,新日志(场景切换/龙龙骰/采集记录)
// 全进不来 —— 用户反馈「日志上限后 exe 各种问题不显示」。
// 故:1) 创建 logHwnd 时用 EM_SETLIMITTEXT 把硬上限抬到 400000;
//    2) 这里把软上限降到 60000,超 60000 就裁到 45000,始终远离控件硬上限。
const logMaxChars = 60000

// logEditLimit 是给 EDIT 控件设的硬上限(须远大于 logMaxChars,给裁剪留余量)。
const logEditLimit = 400000

// logKeepMarkers 是「关键日志」的识别标记:含这些子串的行在队列裁剪时**优先保留**。
//
// 为什么需要:窗口日志队列超 800 条会砍掉前 400 条(见 guiLogWriter.Write),
// 而龙棋士战斗单位这类高频调试日志曾占全天 42%,一刷屏就把采集记录/错误冲掉 ——
// 用户排查「采了没记录」时,窗口里根本看不到那几行。
// 采集记录/采集提示是低频关键日志,必须保证不被裁掉。
var logKeepMarkers = []string{
	"采集记录", "采集提示", "采集点",
	"错误", "失败", "error", "Error", "panic",
}

func isKeepLog(s string) bool {
	for _, m := range logKeepMarkers {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

// getEditText 取 EDIT 控件的全部文本(UTF-16 转 Go 字符串)。
func getEditText(hwnd uintptr, n int) (string, bool) {
	if hwnd == 0 || n <= 0 {
		return "", false
	}
	buf := make([]uint16, n+1)
	pSendMessageW.Call(hwnd, wmGetText, uintptr(n+1), uintptr(unsafe.Pointer(&buf[0])))
	// 用 wmGetText(WM_GETTEXT) 而不是 wmGetTextLength:前者才带文本。
	return syscall.UTF16ToString(buf), true
}

// trimLogText 把窗口日志文本裁到 limit 个字符以内:从头开始删**非关键行**,
// 关键行(见 isKeepLog)保留。返回裁剪后的文本。
//
// 为什么要按行:以前的实现是按字符截头(cut := n - max*3/4),把最早的业务日志
// (场景切换/龙龙骰/宠物同步)全切掉了 —— 每天 `[采集诊断]` 几百行把关键行挤到
// 头部,一超上限就「看不到新日志了」(用户实测)。按行删普通行后,关键行能留下来。
func trimLogText(txt string, limit int) string {
	if len(txt) <= limit {
		return txt
	}
	lines := strings.Split(txt, "\r\n")
	// 从尾部往前保留:
	//   1) 关键行尽量全留(若关键行总长本身超限,则只留最近的关键行);
	//   2) 普通行用剩余额度补最近的。
	var keepLen int
	for _, ln := range lines {
		if isKeepLog(ln) {
			keepLen += len(ln) + 2
		}
	}
	keepBudget := limit
	if keepLen > limit {
		keepBudget = limit * 3 / 4 // 关键行也超标:留最近 3/4,剩下给普通行
	}
	used := 0
	outRev := make([]string, 0, len(lines))
	for i := len(lines) - 1; i >= 0; i-- {
		ln := lines[i]
		cost := len(ln) + 2
		if isKeepLog(ln) {
			if used+cost > keepBudget {
				continue // 关键行额度用完:只保留更近的
			}
			used += cost
			outRev = append(outRev, ln)
			continue
		}
		if used+cost <= limit {
			used += cost
			outRev = append(outRev, ln)
		}
	}
	// 反序拼回
	out := make([]string, len(outRev))
	for i := range outRev {
		out[len(outRev)-1-i] = outRev[i]
	}
	return strings.Join(out, "\r\n") + "\r\n"
}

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
		// 裁剪时**先保关键行**:把队列里非关键的旧行砍掉,关键行(采集记录/错误)
		// 尽量留下 —— 否则高频调试日志会把它们冲掉(见 logKeepMarkers 的说明)。
		keep := make([]string, 0, len(logQueue))
		drop := make([]string, 0, len(logQueue))
		for _, line := range logQueue {
			if isKeepLog(line) {
				keep = append(keep, line)
			} else {
				drop = append(drop, line)
			}
		}
		// 目标总长 400:先放全部关键行,再用最近的普通行补足。
		out := make([]string, 0, 400)
		if len(keep) > 400 {
			out = append(out, keep[len(keep)-400:]...)
		} else {
			out = append(out, keep...)
			need := 400 - len(out)
			if need > len(drop) {
				need = len(drop)
			}
			if need > 0 {
				out = append(out, drop[len(drop)-need:]...)
			}
		}
		logQueue = out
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
	// 控件行数上限:EDIT 只增不减,长时间跑图后日志区会有几万行,滚动/重绘越来越慢
	// (实测窗口发卡)。超过上限时**按行保留关键行**,砍掉最早的普通行。
	//
	// ⚠️ 以前是 `cut := n - logMaxChars*3/4` 直接按字符截头 —— 但截掉的是**最老的
	// 内容**,而那正是用户要查的业务日志(场景切换 / 龙龙骰 / 宠物同步);每天刷几十
	// 行 `[采集诊断]` 把关键行挤到头部后,一超上限就把「场景切换」「龙龙骰」全切没了,
	// 窗口看起来像「日志上限了没新日志」,实际上还在跑(用户实测 2026-12-28)。
	// 改成先取窗口全文按行切,用 isKeepLog 判断:非关键行从头部删,关键行留下。
	if n, _, _ := pSendMessageW.Call(logHwnd, wmGetTextLength, 0, 0); n > logMaxChars {
		if txt, ok := getEditText(logHwnd, int(n)); ok {
			trimmed := trimLogText(txt, logMaxChars*3/4)
			if trimmed != txt {
				if u, err := syscall.UTF16FromString(trimmed); err == nil && len(u) > 0 {
					pSendMessageW.Call(logHwnd, wmSetText, 0, uintptr(unsafe.Pointer(&u[0])))
					pSendMessageW.Call(logHwnd, wmVScroll, sbVert, sbBottom)
				}
			}
		}
	}
	if more {
		// 本批只写了 30 条,队列里还有:主动再投一条消息继续处理,
		// 否则剩余的日志要等到下次有新日志写入才会显示(实测会「卡住不动」)。
		pPostMessageW.Call(uiHwnd, wmAppLog, 0, 0)
	}
}

type drawItemStruct struct {
	CtlType    uint32
	CtlID      uint32
	itemID     uint32
	itemAction uint32
	itemState  uint32
	hwndItem   uintptr
	hdc        uintptr
	rcItem     struct{ Left, Top, Right, Bottom int32 }
	itemData   uintptr
}

func rgb(r, g, b uint8) uintptr {
	return uintptr(r) | uintptr(g)<<8 | uintptr(b)<<16
}

// drawModernButton 自绘扁平圆角按钮(主按钮蓝底白字,其余浅灰底深色字)。
func drawModernButton(d *drawItemStruct) {
	if d == nil || d.hdc == 0 {
		return
	}
	primary := d.CtlID == idOpenWeb || d.CtlID == idIntervalApply
	if d.CtlID == idToggleOverlay {
		// 文案固定「开启画中画」,高亮表示**当前是否已开启**(蓝=开,灰=关)。
		if ovWnd != nil && ovWnd.srv != nil && ovWnd.srv.OverlayOn() {
			primary = true
		}
	}
	if d.CtlID == idMoveOverlay {
		// 文案固定「移动窗口」,高亮表示**当前处于移动模式**(蓝=可拖,灰=已锁定)。
		if overlayMove.Load() {
			primary = true
		}
	}
	if d.CtlID == idPcapExport && pcapEngine != nil {
		// 录制中 → 高亮(蓝),表示正在导出抓包。
		if active, _, _ := pcapEngine.PcapDumpStatus(); active {
			primary = true
		}
	}
	text := rgb(31, 41, 55)
	if primary {
		text = rgb(255, 255, 255)
	}
	if d.CtlID == idExit {
		text = rgb(107, 114, 128)
	}
	// 圆角**拉到最大**:直径 = 按钮短边 → 两端是完整半圆(胶囊形)。
	bw := d.rcItem.Right - d.rcItem.Left
	bh := d.rcItem.Bottom - d.rcItem.Top
	short := bw
	if bh < short {
		short = bh
	}
	rr := short
	// **描边风格**(用户要的图 2 样式):
	//   普通态 → 只画一圈圆角描边,不填充(所以看不到灰色矩形底)
	//   高亮/按下 → 填充实色(蓝),文字反白
	pSetBkMode.Call(d.hdc, 1) // TRANSPARENT
	pSetTextColor.Call(d.hdc, text)
	// **必须先擦掉上一次的画面**:按钮是透明的,不擦的话上次点击留下的蓝色
	// 实心块与旧文字会残留 —— 表现为「所有按钮都变蓝」「快捷键文字叠影」。
	//
	// ⚠️ 擦除色必须与按钮**所在位置**的父窗口底色一致。这里**不能**用
	// d.rcItem 判断位置:WM_DRAWITEM 的 rcItem 是相对按钮客户区的坐标
	// (Left/Top 恒为 0),拿它跟父窗口坐标比会永远判成「卡片外」,于是卡片
	// 内的按钮被刷成页面灰底,在白色卡片上就是一块灰矩形(用户反馈)。
	// 改按控件 ID 判断:卡片外的顶部按钮用页面底色,其余(都在卡片内)用白色。
	eraseBg := brushCard
	switch d.CtlID {
	case idOpenWeb, idReconnect, idExit, idPcapExport, idIntervalApply:
		eraseBg = brushBg
	}
	ob0, _, _ := pSelectObject.Call(d.hdc, eraseBg)
	pFillRect.Call(d.hdc, uintptr(unsafe.Pointer(&d.rcItem)), eraseBg)
	pSelectObject.Call(d.hdc, ob0)
	if primary {
		bg := brushPrimary
		if d.itemState&odsSelected != 0 {
			bg = brushPrimaryDn
		}
		ob, _, _ := pSelectObject.Call(d.hdc, bg)
		op, _, _ := pGetStockObject.Call(8) // NULL_PEN
		oldPen, _, _ := pSelectObject.Call(d.hdc, op)
		pRoundRect.Call(d.hdc, uintptr(d.rcItem.Left), uintptr(d.rcItem.Top),
			uintptr(d.rcItem.Right), uintptr(d.rcItem.Bottom), uintptr(rr), uintptr(rr))
		pSelectObject.Call(d.hdc, oldPen)
		pSelectObject.Call(d.hdc, ob)
	} else {
		// 只描边:空画刷 + 浅灰笔。
		nullBrush, _, _ := pGetStockObject.Call(5) // NULL_BRUSH
		ob, _, _ := pSelectObject.Call(d.hdc, nullBrush)
		pen := penInput
		if d.itemState&odsSelected != 0 {
			pen = penCard // 按下时边框加深一点
		}
		oldPen, _, _ := pSelectObject.Call(d.hdc, pen)
		pRoundRect.Call(d.hdc, uintptr(d.rcItem.Left), uintptr(d.rcItem.Top),
			uintptr(d.rcItem.Right), uintptr(d.rcItem.Bottom), uintptr(rr), uintptr(rr))
		pSelectObject.Call(d.hdc, oldPen)
		pSelectObject.Call(d.hdc, ob)
	}
	var buf [64]uint16
	pGetWindowTextW.Call(d.hwndItem, uintptr(unsafe.Pointer(&buf[0])), 64)
	pDrawTextW.Call(d.hdc, uintptr(unsafe.Pointer(&buf[0])), ^uintptr(0),
		uintptr(unsafe.Pointer(&d.rcItem)), 0x25) // CENTER|VCENTER|SINGLELINE
}

// utf16ToString 小工具(仅按钮文字判断用)。
func utf16ToString(b []uint16) string {
	return syscall.UTF16ToString(b)
}

// dpiScale 恒为 1.0 —— **不做 DPI 缩放**(用户 2026-12-26 定:窗口固定 780×680)。
//
// 之前做过「跟随系统 DPI 放大」:manifest 声明 PerMonitorV2、按 GetDpiForSystem/
// GetDpiForWindow 算 dpiScale、处理 WM_DPICHANGED 重排控件。但用户拖缩放滑块时
// 系统会连发多轮 DPI 变更(中间还冒出 96 的过渡值),照着改会把 dpiScale 来回打乱 →
// 控件错位挤压。改成「固定尺寸、不跟 DPI」:进程仍 DPI-aware(PerMonitorV2,
// 保证 1:1 像素、不被系统位图拉伸),但尺寸/字体一律按 100% 画。
// 在 150% 屏上窗口显得小些,但不糊不错位。
var dpiScale = 1.0

// detectDPIScale 保留为 no-op(恒 1.0)。见 dpiScale 注释。
func detectDPIScale() { dpiScale = 1.0 }

// sc 把逻辑像素按 DPI 缩放成物理像素。
//
// 取整规则:负数(字体高度)先取绝对值算再带符号 —— 直接 +0.5 会在负数上越界
// (如 -15×1.5 应得 -22.5 → -23,原写法得 -22)。结果统一 round 到最近的整数。
func sc(v int32) int32 {
	f := float64(v) * dpiScale
	if f < 0 {
		return -int32(-f + 0.5)
	}
	return int32(f + 0.5)
}

// scEven 同 sc,但结果对齐到偶数 —— GDI 的 1px 描边/圆角落在奇数坐标上会产生
// 半像素抗锯齿,在 125%/150% 缩放下看起来发虚。用于需要清晰边缘的描边/边框。
func scEven(v int32) int32 {
	r := sc(v)
	if r%2 != 0 {
		if v < 0 {
			r--
		} else {
			r++
		}
	}
	return r
}

// ctl 记录一个子控件的**逻辑**坐标与尺寸,供窗口被拖动缩放时重排(见 relayout)。
type ctl struct {
	hwnd           uintptr
	x, y, w, h     int32
	isEdit         bool
	fontKind       uint8 // 0=无字体 1=normal 2=title 3=section 4=small;DPI 变化后按它重发字体
}

var (
	ctlMu sync.Mutex
	ctls  []ctl
	// baseWinW 是设计基准下的客户区宽度(逻辑像素),relayout 据此算宽度增量。
	baseWinW int32 = 780
)

// relayout 按当前客户区宽度重排所有登记过的控件。
//
// 规则(与 WM_PAINT 里画的卡片/日志框外框保持一致):
//   - 左边界 < 50 且宽度 ≥ 300 的「大块」(日志框):左不动、宽度 = 新宽度 - 左边界 - 右边距;
//   - 基准右边界距窗口右边 ≤ 12 的(退出按钮、卡片底等):跟着右边走;
//   - 其余控件:左不动、宽度不变(标题、输入框、按钮组)。
func relayout(hwnd uintptr) {
	var rc struct{ Left, Top, Right, Bottom int32 }
	pGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	curW := int32(float64(rc.Right-rc.Left) / dpiScale) // 换算回逻辑像素
	delta := curW - baseWinW

	ctlMu.Lock()
	list := ctls
	ctlMu.Unlock()
	for _, c := range list {
		x, y, w, h := c.x, c.y, c.w, c.h
		switch {
		case c.hwnd == logHwnd:
			// 日志框:宽度铺满(左右各 20 逻辑像素)。
			w = curW - x - 20
		case baseWinW-(x+w) <= 12:
			// 贴右边缘:跟着变宽的窗口右移。
			x += delta
		}
		if w < 10 {
			w = 10
		}
		pSetWindowPos.Call(c.hwnd, 0, uintptr(sc(x)), uintptr(sc(y)),
			uintptr(sc(w)), uintptr(sc(h)), 0x0004|0x0002) // SWP_NOZORDER|SWP_NOACTIVATE
		// EDIT 的圆角 region 是按创建时的宽高裁的,尺寸变了必须重裁 ——
		// 否则宽高比一变圆角就被拉成夸张的胶囊(实测日志框变成两端全圆)。
		if c.isEdit {
			r := uintptr(sc(18))
			if c.h > 80 {
				r = uintptr(sc(20))
			}
			hrgn, _, _ := pCreateRoundRectRgn.Call(0, 0, uintptr(sc(w+1)), uintptr(sc(h+1)), r, r)
			if hrgn != 0 {
				pSetWindowRgn.Call(c.hwnd, hrgn, 1)
			}
		}
	}
}

// initTheme 创建现代浅色主题的字体与画刷。
func initTheme() {
	newFont := func(height int32, weight uint32) uintptr {
		// 字体高度按 DPI 缩放(负值 = 字符高度,单位物理像素)。
		// 高度取**偶数**:GDI 在小字号上按整数像素对齐字形基线,奇数高度在 125%/150%
		// 等非整数倍缩放下会产生半像素偏移,表现为字发虚(用户反馈 150% 下模糊)。
		h := sc(height)
		if h%2 != 0 {
			h++
		}
		// iQuality 必须显式给 CLEARTYPE_QUALITY(5):默认的 DEFAULT_QUALITY(0)
		// 在非 100% DPI 下会退化成灰度抗锯齿,笔画发灰发糊。
		const cleartypeQuality = 5
		f, _, _ := pCreateFontW.Call(
			uintptr(h), 0, 0, 0, uintptr(weight), 0, 0, 0, cleartypeQuality, 0, 0, 5, 0,
			uintptr(unsafe.Pointer(u16("Microsoft YaHei UI"))))
		return f
	}
	fontNormal = newFont(-15, 400)
	fontTitle = newFont(-26, 700)
	fontSection = newFont(-18, 700)
	fontSmall = newFont(-13, 400)
	brushBg, _, _ = pCreateSolidBrush.Call(rgb(244, 246, 251))
	brushCard, _, _ = pCreateSolidBrush.Call(rgb(255, 255, 255))
	brushEdit, _, _ = pCreateSolidBrush.Call(rgb(255, 255, 255))
	brushLog, _, _ = pCreateSolidBrush.Call(rgb(243, 246, 251))
	brushPrimary, _, _ = pCreateSolidBrush.Call(rgb(37, 99, 235))
	brushPrimaryDn, _, _ = pCreateSolidBrush.Call(rgb(29, 78, 216))
	brushSecond, _, _ = pCreateSolidBrush.Call(rgb(232, 236, 244))
	brushSecondDn, _, _ = pCreateSolidBrush.Call(rgb(216, 222, 234))
	penCard, _, _ = pCreatePen.Call(0, 1, rgb(226, 232, 240)) // PS_SOLID
	penInput, _, _ = pCreatePen.Call(0, 1, rgb(203, 213, 225))
}

// runGUI 建主窗口并进入消息循环,阻塞直到用户关窗。
// freshWebURL 给 URL 加个时间戳:浏览器会当成新地址开新标签页,
// 避免一直复用旧标签页里那份旧 JS(旧页面缺少新功能,还可能和推送令牌打架)。
func freshWebURL(u string) string {
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	return u + sep + "v=" + strconv.FormatInt(time.Now().Unix(), 10)
}

func runGUI(webURL string, openOnStart bool) error {
	// ⚠️ 必须锁定 OS 线程:Windows 的窗口消息队列绑定在**创建窗口的那个线程**上,
	// 而 Go 的 goroutine 会被调度到不同线程。不锁的话 GetMessageW 可能跑到别的
	// 线程上执行,窗口线程收不到消息 → 整个窗口无响应(Responding=False 卡死)。
	// 这是「有时正常、有时卡死」的根因。
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// 先算 DPI 缩放:窗口尺寸、控件坐标、字体高度都按它缩放(见 sc / detectDPIScale)。
	detectDPIScale()

	hInst, _, _ := pGetModuleHandleW.Call(0)
	cursor, _, _ := pLoadCursorW.Call(0, 32512) // IDC_ARROW

	cls := u16("RocomGoMain")
	// 窗口/任务栏图标:资源 ID 1 是 rocom-go.rc 里的主图标(MAKEINTRESOURCE(1))。
	icon, _, _ := pLoadIconW.Call(hInst, 1)
	wc := wndClassEx{
		hIcon:         icon,
		hIconSm:       icon,
		lpfnWndProc:   syscall.NewCallback(windowProc),
		hInstance:     hInst,
		hCursor:       cursor,
		hbrBackground: 0,
		lpszClassName: cls,
	}
	wc.cbSize = uint32(unsafe.Sizeof(wc))
	if r, _, err := pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return fmt.Errorf("注册窗口类失败: %v", err)
	}

	// 窗口尺寸按 DPI 缩放(逻辑 780×680 → 物理像素)。
	winW, winH := sc(780), sc(680)
	h, _, err := pCreateWindowExW.Call(0,
		uintptr(unsafe.Pointer(cls)),
		uintptr(unsafe.Pointer(u16("洛克王国地图助手  rocom-go"))),
		wsFixedWindow|wsVisible,
		uintptr(sc(80)), uintptr(sc(60)), uintptr(winW), uintptr(winH), 0, 0, hInst, 0)
	if h == 0 {
		return fmt.Errorf("创建窗口失败: %v", err)
	}
	uiHwnd = h

	initTheme()
	// 允许把 web 预设 JSON 拖到窗口上导入(见 web_preset_drop_windows.go)。
	enableDropFiles(h)
	mkFont := func(class, text string, style uintptr, x, y, w, hh int32, id int32, f uintptr) uintptr {
		// 所有控件坐标/宽高按 DPI 缩放,与窗口尺寸、字体保持一致。
		c, _, _ := pCreateWindowExW.Call(0,
			uintptr(unsafe.Pointer(u16(class))),
			uintptr(unsafe.Pointer(u16(text))),
			// 位置与尺寸都对齐到偶数:1px 描边落在奇数坐标会被分配到两个物理像素,
			// 在 125%/150% 下表现为描边发虚、字发灰(用户反馈)。
			style, uintptr(scEven(x)), uintptr(scEven(y)), uintptr(scEven(w)), uintptr(scEven(hh)),
			h, uintptr(id), 0, 0)
		if f != 0 && c != 0 {
			pSendMessageW.Call(c, wmSetFont, f, 0)
		}
		// **不裁窗口 region**:按钮现在是描边风格(不填充),圆角由
		// drawModernButton 的 RoundRect 直接画出来;裁 region 反而会把
		// 描边裁掉、并在圆角外露出父窗口的方角。
		// EDIT 一律裁圆角:小输入框也要圆角,否则子 EDIT 的直角白底会把父窗口
		// 画的圆角描边盖住 —— 表现就是「输入框还是灰底直角框」(用户反馈)。
		if c != 0 && class == "EDIT" {
			r := uintptr(18)
			if hh > 80 {
				r = 20
			}
			r = uintptr(sc(int32(r)))
			hrgn, _, _ := pCreateRoundRectRgn.Call(0, 0, uintptr(sc(w+1)), uintptr(sc(hh+1)), r, r)
			if hrgn != 0 {
				pSetWindowRgn.Call(c, hrgn, 1)
			}
		}
		// 登记控件(逻辑坐标),供 WM_SIZE 按新宽度重排(见 relayout)。
		if c != 0 {
			fk := uint8(0)
			switch f {
			case fontNormal:
				fk = 1
			case fontTitle:
				fk = 2
			case fontSection:
				fk = 3
			case fontSmall:
				fk = 4
			}
			ctlMu.Lock()
			ctls = append(ctls, ctl{ hwnd: c, x: x, y: y, w: w, h: hh, isEdit: class == "EDIT", fontKind: fk })
			ctlMu.Unlock()
		}
		return c
	}
	mk := func(class, text string, style uintptr, x, y, w, hh int32, id int32) uintptr {
		return mkFont(class, text, style, x, y, w, hh, id, fontNormal)
	}
	btn := uintptr(wsChild | wsVisible | wsTabStop | bsOwnerDraw)
	edit := uintptr(wsChild | wsVisible | 0x2000)

	// —— 顶部标题 + 主操作 ——
	// 标题 STATIC 宽 280(24→304):右边要留给顶栏「应用」按钮(312 起),不能 360 撞上。
	mkFont("STATIC", "洛克王国地图助手", wsChild|wsVisible, 24, 14, 280, 36, 0, fontTitle)
	subtitleHwnd = mkFont("STATIC", "实时地图 · 原生悬浮小窗 · 数据统计", wsChild|wsVisible, 26, 50, 280, 22, 0, fontSmall)
	// 顶部按钮:客户区宽度只有 764(外框 780 减去左右边框各 8),按钮排的总右边界
	// 必须 ≤ 764 - 16(右边距),否则「退出」被窗口边框裁掉(实测默认就裁)。
	// 从右往左排:退出(62) 720→782 太宽,改为 退出右边界 748。
	// 「应用」已从卡片行 3 挪到顶栏(在「打开网页」左边) —— 用户要求。
	mkFont("BUTTON", "应用", btn, 312, 20, 76, 34, idIntervalApply, fontNormal)
	mkFont("BUTTON", "打开网页", btn, 396, 20, 96, 34, idOpenWeb, fontNormal)
	mkFont("BUTTON", "重连游戏", btn, 498, 20, 92, 34, idReconnect, fontNormal)
	pcapBtnHwnd = mkFont("BUTTON", "开始抓包", btn, 596, 20, 92, 34, idPcapExport, fontNormal)
	mkFont("BUTTON", "退出", btn, 694, 20, 54, 34, idExit, fontNormal)

	// —— 悬浮窗设置卡片;卡片底由 WM_PAINT 画 ——
	//
	// 排版用统一的列网格(2026-12-28 重排;用户反馈上一版「很乱」):
	//   列1 标签 x=42   框 x=124..188 (64 宽)   单位 x=194
	//   列2 标签 x=250  框 x=332..396 (64 宽)   单位 x=402
	//   列3 标签 x=458  框 x=540..604 (64 宽)   单位 x=610
	// 每行三列,标签起点/输入框起点纵向对齐,数字框宽度一致。
	mkFont("STATIC", "悬浮窗设置", wsChild|wsVisible, 42, 100, 240, 28, 0, fontSection)
	// 行 1:刷新间隔 / 圆角 / 不透明度
	mk("STATIC", "刷新间隔", wsChild|wsVisible, 42, 148, 72, 22, 0)
	intervalEditHwnd = mkFont("EDIT", strconv.Itoa(currentOverlayMs()), edit, 124, 148, 64, 20, idIntervalEdit, fontNormal)
	mk("STATIC", "ms", wsChild|wsVisible, 194, 148, 26, 22, 0)
	mk("STATIC", "圆角", wsChild|wsVisible, 250, 148, 44, 22, 0)
	cornerEditHwnd = mkFont("EDIT", strconv.Itoa(currentOverlayCorner()), edit, 332, 148, 64, 20, idCornerEdit, fontNormal)
	mk("STATIC", "px", wsChild|wsVisible, 402, 148, 26, 22, 0)
	mk("STATIC", "不透明度", wsChild|wsVisible, 458, 148, 72, 22, 0)
	opacityEditHwnd = mkFont("EDIT", strconv.Itoa(currentOverlayOpacity()), edit, 540, 148, 64, 20, idOpacityEdit, fontNormal)
	mk("STATIC", "%", wsChild|wsVisible, 610, 148, 22, 22, 0)

	// 行 2:尺寸(单个输入框,宽高同时调整) / 地图大小(－ ＋ 数值)
	mk("STATIC", "尺寸", wsChild|wsVisible, 42, 194, 44, 22, 0)
	widthEditHwnd = mkFont("EDIT", strconv.Itoa(currentOverlayWidth()), edit, 124, 194, 64, 20, idWidthEdit, fontNormal)
	mk("STATIC", "px", wsChild|wsVisible, 194, 194, 26, 22, 0)
	// heightEditHwnd 不再建独立输入框:宽高共用一个框(widthEditHwnd),应用时同时设宽高。
	heightEditHwnd = 0
	mk("STATIC", "地图大小", wsChild|wsVisible, 250, 194, 72, 22, 0)
	mkFont("BUTTON", "－", btn, 332, 188, 40, 28, idZoomMinus, fontNormal)
	mkFont("BUTTON", "＋", btn, 380, 188, 40, 28, idZoomPlus, fontNormal)
	zoomValueHwnd = mkFont("STATIC", strconv.Itoa(currentOverlayZoom())+"%", wsChild|wsVisible, 432, 194, 110, 22, 0, fontNormal)

	// 行 3:画中画快捷键 + 操作按钮(移动窗口/开启画中画)
	// 「应用」已挪到顶栏;这里只留 2 个按钮 → 拉开间距,不再挤成一排。
	mk("STATIC", "画中画快捷键", wsChild|wsVisible, 42, 240, 84, 22, 0)
	hotkeyBtnHwnd = mkFont("BUTTON", hotkeyDisplay(), btn, 124, 236, 140, 28, idHotkeyEdit, fontNormal)
	// 「移动窗口」一个按钮同时管画中画与信息窗:点一次都进入可拖+固定,
	// 再点一次都锁定(恢复鼠标穿透)。
	// 文案固定不变:状态只靠「开启画中画」的高亮表示,移动窗口不高亮。
	moveBtnHwnd = mkFont("BUTTON", "移动窗口", btn, 300, 234, 120, 32, idMoveOverlay, fontNormal)
	overlayBtnHwnd = mkFont("BUTTON", "开启画中画", btn, 452, 234, 120, 32, idToggleOverlay, fontNormal)
	tipHwnd = mkFont("STATIC", "「移动窗口」= 画中画与信息窗都可拖+切屏仍显示;再点一次「锁定窗口」恢复鼠标穿透",
		wsChild|wsVisible, 42, 278, 700, 22, 0, fontSmall)
	for _, h := range []uintptr{intervalEditHwnd, cornerEditHwnd, widthEditHwnd, opacityEditHwnd} {
		subclassEdit(h)
	}

	// —— 日志卡片 ——
	mkFont("STATIC", "运行日志", wsChild|wsVisible, 42, 352, 200, 24, 0, fontSection)
	logHwnd = mk("EDIT", "",
		wsChild|wsVisible|wsVScroll|esMultiline|esAutoVScroll|esReadOnly,
		42, 380, 696, 234, idLog)
	// ⚠️ Win32 多行 EDIT 默认文本硬上限 30000 字符,不抬的话窗口日志写到 30000
	// 就静默拒绝新日志(drainLog 的裁剪条件 logMaxChars=60000 永远不触发)。
	pSendMessageW.Call(logHwnd, emSetLimitText, uintptr(logEditLimit), 0)
	// 日志框同样支持 Ctrl+A 全选(只读多行框,全选后可复制整段日志,
	// 之前只能拖选或逐段复制,排查问题时很费劲)。
	subclassEdit(logHwnd)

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
	registerCurrentHotkey()

	webURLShared = webURL
	if openOnStart {
		// 首次启动自动开浏览器(与命令行模式一致);之后用户自己点「打开网页」。
		go func() {
			time.Sleep(2 * time.Second)
			openBrowser(freshWebURL(webURL))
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

// parseHotkey 解析 "Ctrl+Alt+P" 这类组合键。单独一个键不允许(容易误触/抢游戏按键)。
func parseHotkey(s string) (mods, vk uint32, ok bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, 0, false
	}
	parts := strings.Split(s, "+")
	var key string
	for i, part := range parts {
		t := strings.ToLower(strings.TrimSpace(part))
		if t == "" {
			return 0, 0, false
		}
		if i == len(parts)-1 {
			key = t
			break
		}
		switch t {
		case "ctrl", "control":
			mods |= 0x0002
		case "alt":
			mods |= 0x0001
		case "shift":
			mods |= 0x0004
		case "win", "windows":
			mods |= 0x0008
		default:
			return 0, 0, false
		}
	}
	if mods == 0 || key == "" {
		return 0, 0, false
	}
	switch {
	case len(key) == 1 && key[0] >= 'a' && key[0] <= 'z':
		vk = uint32(key[0] - 32)
	case len(key) == 1 && key[0] >= '0' && key[0] <= '9':
		vk = uint32(key[0])
	case len(key) >= 2 && key[0] == 'f':
		n, err := strconv.Atoi(key[1:])
		if err != nil || n < 1 || n > 12 {
			return 0, 0, false
		}
		vk = uint32(0x70 + n - 1)
	case key == "space":
		vk = 0x20
	case key == "tab":
		vk = 0x09
	default:
		return 0, 0, false
	}
	return mods | 0x4000, vk, true // MOD_NOREPEAT
}

// registerCurrentHotkey 按当前配置重新注册全局快捷键(空字符串=不注册)。
func registerCurrentHotkey() {
	if uiHwnd == 0 {
		return
	}
	if hotkeyRegistered {
		pUnregisterHotKey.Call(uiHwnd, 1)
		hotkeyRegistered = false
	}
	s := strings.TrimSpace(currentOverlayHotkey())
	if s == "" {
		return
	}
	mods, vk, ok := parseHotkey(s)
	if !ok {
		log.Printf("快捷键格式无效: %q(示例 Ctrl+Alt+P)", s)
		return
	}
	r, _, err := pRegisterHotKey.Call(uiHwnd, 1, uintptr(mods), uintptr(vk))
	if r == 0 {
		log.Printf("快捷键 %s 注册失败(可能被其它程序占用): %v", s, err)
		return
	}
	hotkeyRegistered = true
	log.Printf("已注册小窗快捷键: %s", s)
}

func hotkeyDisplay() string {
	if s := currentOverlayHotkey(); s != "" {
		return s
	}
	return "未设置"
}

func setHotkeyButtonText(s string) {
	if hotkeyBtnHwnd != 0 {
		pSetWindowTextW.Call(hotkeyBtnHwnd, uintptr(unsafe.Pointer(u16(s))))
	}
}

// startHotkeyRecord 进入录制态:把焦点交给主窗口,随后收到的按键由 windowProc 捕获。
func startHotkeyRecord() {
	hotkeyRecording = true
	setHotkeyButtonText("请按下组合键…")
	pSetFocus.Call(uiHwnd)
	log.Printf("快捷键录制中:按住 Ctrl/Alt/Shift 再按一个键;Backspace 清除,Esc 取消")
}

func vkToName(vk uint32) string {
	switch {
	case vk >= 0x41 && vk <= 0x5A:
		return string(rune(vk))
	case vk >= 0x30 && vk <= 0x39:
		return string(rune(vk))
	case vk >= 0x70 && vk <= 0x7B:
		return "F" + strconv.Itoa(int(vk-0x70+1))
	case vk == 0x20:
		return "Space"
	case vk == 0x09:
		return "Tab"
	}
	return ""
}

func handleHotkeyRecordKey(vk uint32) {
	switch vk {
	case 0x1B: // Esc 取消
		hotkeyRecording = false
		setHotkeyButtonText(hotkeyDisplay())
		log.Printf("已取消快捷键录制")
		return
	case 0x08, 0x2E: // Backspace / Delete 清空(禁用)
		hotkeyRecording = false
		setOverlayHotkey("")
		registerCurrentHotkey()
		saveOverlaySettings()
		setHotkeyButtonText("未设置")
		log.Printf("快捷键已清除(禁用)")
		return
	case 0x10, 0x11, 0x12, 0x5B, 0x5C: // Shift/Ctrl/Alt/Win 修饰键本身
		return
	}
	name := vkToName(vk)
	if name == "" {
		log.Printf("不支持的按键,请用字母/数字/F1~F12")
		return
	}
	var b strings.Builder
	if v, _, _ := pGetKeyState.Call(0x11); v&0x8000 != 0 {
		b.WriteString("Ctrl+")
	}
	if v, _, _ := pGetKeyState.Call(0x12); v&0x8000 != 0 {
		b.WriteString("Alt+")
	}
	if v, _, _ := pGetKeyState.Call(0x10); v&0x8000 != 0 {
		b.WriteString("Shift+")
	}
	if b.Len() == 0 {
		log.Printf("请至少按住一个修饰键(Ctrl/Alt/Shift)再按主键")
		return
	}
	combo := b.String() + name
	hotkeyRecording = false
	setOverlayHotkey(combo)
	registerCurrentHotkey()
	saveOverlaySettings()
	setHotkeyButtonText(combo)
	log.Printf("快捷键已设置为 %s", combo)
}

// applySettingsFromUI 读取设置区全部字段并应用/保存(「应用」按钮与输入框回车共用)。
func applySettingsFromUI() {
	readInt := func(hwnd uintptr) (int, bool) {
		if hwnd == 0 {
			return 0, false
		}
		var b [32]uint16
		pGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&b[0])), 32)
		v, err := strconv.Atoi(strings.TrimSpace(syscall.UTF16ToString(b[:])))
		return v, err == nil
	}
	ms, ok1 := readInt(intervalEditHwnd)
	corner, ok2 := readInt(cornerEditHwnd)
	// 尺寸:单个输入框,宽高同时设为该值(用户要求宽高一起调整)。
	size, ok3 := readInt(widthEditHwnd)
	opacity, ok5 := readInt(opacityEditHwnd)
	if !(ok1 && ok2 && ok3 && ok5) {
		log.Printf("设置无效:请填整数(间隔 50~2000ms,圆角 0~80,尺寸 120~1600,不透明度 10~100)")
		return
	}
	if opacity < 10 || opacity > 100 {
		log.Printf("不透明度需在 10~100 之间")
		return
	}
	msV := setOverlayInterval(ms)
	cV := setOverlayCorner(corner)
	wV, hV := setOverlaySize(size, size)
	opV := setOverlayOpacity(opacity)
	pSetWindowTextW.Call(intervalEditHwnd, uintptr(unsafe.Pointer(u16(strconv.Itoa(msV)))))
	pSetWindowTextW.Call(cornerEditHwnd, uintptr(unsafe.Pointer(u16(strconv.Itoa(cV)))))
	pSetWindowTextW.Call(widthEditHwnd, uintptr(unsafe.Pointer(u16(strconv.Itoa(wV)))))
	pSetWindowTextW.Call(opacityEditHwnd, uintptr(unsafe.Pointer(u16(strconv.Itoa(opV)))))
	saveOverlaySettings()
	log.Printf("设置已应用并保存: 间隔=%dms 圆角=%dpx 尺寸=%dx%d 地图大小=%d%% 不透明度=%d%%",
		msV, cV, wV, hV, currentOverlayZoom(), opV)
}

var (
	editOldProcs        = map[uintptr]uintptr{}
	editSubclassProcCb  = syscall.NewCallback(editSubclassProc)
)

// subclassEdit 让输入框支持 Ctrl+A 全选、回车应用。
func subclassEdit(h uintptr) {
	if h == 0 {
		return
	}
	old, _, _ := pGetWindowLongPtrW.Call(h, ^uintptr(3)) // GWLP_WNDPROC = -4
	if old == 0 {
		return
	}
	editOldProcs[h] = old
	pSetWindowLongPtrW.Call(h, ^uintptr(3), editSubclassProcCb)
}

func editSubclassProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	if msg == wmKeyDown {
		if wParam == 0x41 { // A
			if v, _, _ := pGetKeyState.Call(0x11); v&0x8000 != 0 { // Ctrl
				pSendMessageW.Call(hwnd, emSetSel, 0, ^uintptr(0))
				return 0
			}
		}
		if wParam == 0x0D { // Enter
			applySettingsFromUI()
			return 0
		}
	}
	old := editOldProcs[hwnd]
	if old == 0 {
		r, _, _ := pDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
		return r
	}
	r, _, _ := pCallWindowProcW.Call(old, hwnd, uintptr(msg), wParam, lParam)
	if msg == 0x0082 { // WM_NCDESTROY
		delete(editOldProcs, hwnd)
	}
	return r
}

func windowProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmDropFiles:
		// 拖入 web 预设文件:解析 → 交后端暂存 → 打开 #/import-preset 页写回
		// localStorage(见 web_preset_drop_windows.go 的说明)。
		handleDropFiles(wParam)
		return 0
	case wmHotKey:
		if wParam == 1 {
			if toggleOverlayFromGUI() {
				log.Printf("快捷键 %s: 原生小窗已开启", currentOverlayHotkey())
			} else {
				log.Printf("快捷键 %s: 原生小窗已关闭", currentOverlayHotkey())
			}
		}
		return 0
	case wmKeyDown, wmSysKeyDown:
		if hotkeyRecording {
			handleHotkeyRecordKey(uint32(wParam))
			return 0
		}
	case wmKillFocus:
		if hotkeyRecording {
			hotkeyRecording = false
			setHotkeyButtonText(hotkeyDisplay())
			log.Printf("快捷键录制已取消")
			return 0
		}
	case wmGetMinMaxInfo:
		// 限制窗口能被拖到多大/多小:太小会让控件互相压叠、按钮被裁(用户拖到
		// 边界时看到的样子)。最小 = 设计尺寸 × DPI(不必再小),最大放开到屏幕。
		if lParam != 0 {
			type point struct{ X, Y int32 }
			mmi := (*struct {
				Reserved     point
				MaxSize      point
				MaxPosition  point
				MinTrackSize point
				MaxTrackSize point
			})(unsafe.Pointer(lParam))
			mmi.MinTrackSize.X = sc(700)
			mmi.MinTrackSize.Y = sc(560)
		}
		return 0
	case wmDpiChanged:
		// 不做 DPI 缩放(见 dpiScale 注释):窗口固定 780×680。收到也不理。
		return 0
	case wmSize:
		// 用户拖动窗口边缘:按新客户区宽度重排子控件(见 relayout)。
		relayout(hwnd)
		pInvalidateRect.Call(hwnd, 0, 1) // 卡片/外框按新宽度重绘
		return 0
	case wmPaint:
		// 现代浅色背景 + 设置卡片。子控件都在上面自绘/透明,这里只负责底图。
		var ps paintStruct
		hdc, _, _ := pBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		if hdc != 0 {
			var rc struct{ Left, Top, Right, Bottom int32 }
			pGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
			pFillRect.Call(hdc, uintptr(unsafe.Pointer(&rc)), brushBg)
			// 卡片右边界与「距右 20 逻辑像素」对齐(设计基准宽 780),窗口拉宽时右边界跟着走。
			curWLog := int32(float64(rc.Right-rc.Left) / dpiScale)
			cardRight := curWLog - 20
			oldBrush, _, _ := pSelectObject.Call(hdc, brushCard)
			oldPen, _, _ := pSelectObject.Call(hdc, penCard)
			pRoundRect.Call(hdc, uintptr(scEven(20)), uintptr(scEven(88)), uintptr(scEven(cardRight)), uintptr(scEven(322)), uintptr(scEven(20)), uintptr(scEven(20)))
			pSelectObject.Call(hdc, oldPen)
			pSelectObject.Call(hdc, oldBrush)
			// 输入框外框:只画圆角**描边**(不填底),与用户给的参考一致 ——
			// 之前填了白底 + 圆角,但子 EDIT 是直角矩形盖在上面,看起来就是
			// 「灰框 + 直角矩形」两套边框。现在只留一圈描边,EDIT 本身无边框。
			drawFrame := func(x, y, w, h int32) {
				op, _, _ := pSelectObject.Call(hdc, penInput)
				nullBrush, _, _ := pGetStockObject.Call(5) // NULL_BRUSH(只描边不填充)
				ob, _, _ := pSelectObject.Call(hdc, nullBrush)
				// 圆角拉到最大:直径 = 高度 → 两端半圆(与按钮一致)。
				pRoundRect.Call(hdc, uintptr(scEven(x)), uintptr(scEven(y)), uintptr(scEven(x+w)), uintptr(scEven(y+h)), uintptr(scEven(h)), uintptr(scEven(h)))
				pSelectObject.Call(hdc, ob)
				pSelectObject.Call(hdc, op)
			}
			// 输入框外框:位置与上面的列网格对应(框 x=124/332/540,宽 64;行 y=148 与 194)。
			drawFrame(118, 144, 76, 28)
			drawFrame(326, 144, 76, 28)
			drawFrame(534, 144, 76, 28)
			drawFrame(118, 190, 76, 28)
			drawFrame(41, 379, cardRight-41-20, 236) // 日志框外框(宽度跟随窗口)
		}
		pEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		return 0
	case wmEraseBkgnd:
		return 1
	case wmCtlColorBtn:
		// owner-draw 按钮的背景也走这条消息;返回 NULL_BRUSH 让它透明,
		// 否则系统会先刷一层灰底,圆角描边外就是一块灰色矩形(用户反馈)。
		nullBrush, _, _ := pGetStockObject.Call(5) // NULL_BRUSH
		return nullBrush
	case wmCtlColorStatic:
		hdc := wParam
		if lParam == logHwnd {
			// 只读 EDIT(日志)走的是 STATIC 颜色消息,给它浅灰底。
			pSetBkColor.Call(hdc, rgb(243, 246, 251))
			pSetTextColor.Call(hdc, rgb(31, 41, 55))
			return brushLog
		}
		if lParam == zoomValueHwnd {
			// 这个标签会随 -/+ 变字;透明背景重绘不会擦旧字,会叠成一团黑块。
			// 固定在白卡片上,用白底不透明画即可。
			pSetBkMode.Call(hdc, 2) // OPAQUE
			pSetBkColor.Call(hdc, rgb(255, 255, 255))
			pSetTextColor.Call(hdc, rgb(31, 41, 55))
			return brushCard
		}
		pSetBkMode.Call(hdc, 1) // TRANSPARENT,卡片/背景透出
		if hwnd == subtitleHwnd || hwnd == tipHwnd {
			pSetTextColor.Call(hdc, rgb(107, 114, 128))
		} else {
			pSetTextColor.Call(hdc, rgb(31, 41, 55))
		}
		nullBrush, _, _ := pGetStockObject.Call(5) // NULL_BRUSH
		return nullBrush
	case wmCtlColorEdit:
		pSetBkColor.Call(wParam, rgb(255, 255, 255))
		pSetTextColor.Call(wParam, rgb(31, 41, 55))
		return brushEdit
	case wmDrawItem:
		if lParam != 0 {
			drawModernButton((*drawItemStruct)(unsafe.Pointer(lParam)))
		}
		return 1
	case wmAppLog:
		drainLog()
		return 0
	case wmCommand:
		switch int32(wParam & 0xFFFF) {
		case idOpenWeb:
			// 不要在 UI 线程里调 rundll32:它偶尔会等待浏览器进程,让整个窗口假死。
			// 丢到 goroutine 里,UI 立刻继续响应。
			go func() {
				u := freshWebURL(webURLShared)
				openBrowser(u)
				log.Printf("已在浏览器打开新页面 %s", u)
			}()
		case idReconnect:
			go reconnectGame()
		case idPcapExport:
			// 导出抓包:开始/停止写原始 .pcap 到 exe 同目录 pcap/(与 Web 端同款)。
			go togglePcapExportGUI()
		case idToggleOverlay:
			// 文案**固定**为「开启画中画」不变,状态只靠高亮表示:
			// 高亮(蓝)= 已开启;灰 = 未开启。点击切换。
			on := toggleOverlayFromGUI()
			pInvalidateRect.Call(overlayBtnHwnd, 0, 1)
			// 开关状态立刻落盘:退出 exe 再打开要保持上次的开关。
			saveOverlaySettings()
			if on {
				log.Printf("画中画已开启(网页保持打开并在地图页即可自动推帧)")
			} else {
				log.Printf("画中画已关闭")
			}
		case idMoveOverlay:
			// 文案**固定**为「移动窗口」不变;高亮 = 当前处于移动模式(可拖),
			// 再点一次取消高亮并锁定(恢复鼠标穿透)。
			if moving := toggleOverlayMove(); moving {
				toggleDragonMoveTo(true)
				pInvalidateRect.Call(moveBtnHwnd, 0, 1)
				log.Printf("窗口可拖动(再点一次「移动窗口」锁定)")
			} else {
				toggleDragonMoveTo(false)
				pInvalidateRect.Call(moveBtnHwnd, 0, 1)
				log.Printf("窗口已锁定(恢复鼠标穿透,不挡游戏操作)")
			}
		case idDragonMove:
			// 信息窗显示规则(说明性按钮):只在战斗中显示,不需要手动切换。
			log.Printf("信息窗规则:仅在战斗中显示;想拖动/固定它请用「移动窗口」")
		case idZoomMinus, idZoomPlus:
			z := currentOverlayZoom()
			if int32(wParam&0xFFFF) == idZoomPlus {
				z = z * 5 / 4
			} else {
				z = z * 4 / 5
			}
			z = setOverlayZoom(z)
			pSetWindowTextW.Call(zoomValueHwnd, uintptr(unsafe.Pointer(u16(strconv.Itoa(z)+"%"))))
			saveOverlaySettings()
			log.Printf("地图大小 = %d%%", z)
		case idHotkeyEdit:
			startHotkeyRecord()
		case idIntervalApply:
			applySettingsFromUI()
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

// reconnectGame 断开当前游戏连接,让游戏自动重连、刷新会话密钥。
//
// **只走 SetTcpEntry**(系统级删 TCP 连接表项):不构造、不发送任何网络包,
// 反作弊在网络层看不到异常。需要管理员权限 —— 程序默认启动即自提权(见
// elevate_windows.go),故正常情况下可用。
//
// ⚠️ 失败时**绝不回退到发伪造 RST**:用户明确要求不得向游戏链路发任何包(防封号)。
// 失败就如实打日志,让用户手动断网 / 重启游戏。
func reconnectGame() {
	log.Printf("重连游戏:正在断开当前游戏连接…")
	// ⚠️ **只用 SetTcpEntry**(操作系统内核删除连接表项,不构造、不发送任何网络包)。
	// 用户明确要求:不得向游戏链路发任何包(防封号),故**不再回退到发伪造 RST** ——
	// 失败就如实提示,让用户手动断网/重启游戏。
	if !isElevated() {
		log.Printf("  失败: 需要管理员权限才能做系统级断连(本程序一般以管理员启动,若未提权请手动重启游戏)")
		return
	}
	msg, ok := capture.BreakBySetTcpEntry(uint16(gamePort))
	if !ok {
		log.Printf("  失败: %s(没有发任何包;请手动断开网络或重启游戏)", msg)
		return
	}
	log.Printf("  %s", msg)
}

// gamePort 是抓包/游戏服务器端口(由 main 在启动时赋值),供 reconnectGame 的
// SetTcpEntry 找到「远端端口 = 游戏端口」的那条连接。默认 8195。
var gamePort = 8195

// pcapEngine 由 main 赋值(与 Web 端「导出抓包」按钮同一颗引擎)。
// 为 nil 时 GUI 按钮仍显示,但点击只提示不可用(离线回放等)。
var pcapEngine *capture.Engine

// pcapGUIExportDir 返回 pcap 导出目录:exe 同目录 pcap/(与 Web 端 /api/pcap 一致)。
func pcapGUIExportDir() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(filepath.Dir(exe), "pcap")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

// togglePcapExportGUI 点「开始抓包」:未录制 → 开始(文案变「停止抓包」);录制中 → 停止(文案还原)。
// 文件名与 Web 端同款:rocom-YYYYMMDD-HHMMSS.pcap → exe 同目录 pcap/。
func togglePcapExportGUI() {
	if pcapEngine == nil {
		log.Printf("pcap 导出不可用(离线回放模式)")
		return
	}
	if active, count, path := pcapEngine.PcapDumpStatus(); active {
		n, p := pcapEngine.StopPcapDump()
		log.Printf("已停止抓包:共 %d 个包 → %s", n, p)
		if pcapBtnHwnd != 0 {
			pSetWindowTextW.Call(pcapBtnHwnd, uintptr(unsafe.Pointer(u16("开始抓包"))))
			pInvalidateRect.Call(pcapBtnHwnd, 0, 1) // 让自绘按钮立刻恢复普通态(去掉蓝底)
		}
		_ = count
		_ = path
		return
	}
	dir, err := pcapGUIExportDir()
	if err != nil {
		log.Printf("pcap 导出失败: %v", err)
		return
	}
	name := "rocom-" + time.Now().Format("20060102-150405") + ".pcap"
	path := filepath.Join(dir, name)
	if err := pcapEngine.StartPcapDump(path); err != nil {
		log.Printf("开始抓包失败: %v", err)
		return
	}
	// 自动断一次游戏连接:让客户端重连、重新协商会话密钥,把 0x1002 ACK 录进 pcap。
	// 不这么做的话连接早已建立、密钥包不在文件里,导出的只有 0x4013 密文,别的工具解不开。
	log.Printf("开始抓包 → %s(再点一次「停止抓包」结束)。正在自动断开游戏连接以记录密钥包…", path)
	go reconnectGame() // 不能在 UI 线程同步做:SetTcpEntry/RST 会短暂阻塞
	if pcapBtnHwnd != 0 {
		pSetWindowTextW.Call(pcapBtnHwnd, uintptr(unsafe.Pointer(u16("停止抓包"))))
		pInvalidateRect.Call(pcapBtnHwnd, 0, 1) // 立刻切到「录制中」蓝底高亮
	}
}

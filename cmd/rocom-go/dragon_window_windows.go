//go:build windows
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"github.com/zxsos/rocom-go/internal/server"
)

// 龙龙骰奇遇「独立小窗」:exe 自己的置顶窗,不依赖网页。
//
// 数据来源:server 的 dragon 快照(管线从 0x131a 战斗详情等解析出来的**敌方**
// 战斗单位,带真实性格;见 internal/pipeline/dragons.go / dragons_battle.go)。
//
// 显示条件:
//   - 有奇遇数据(DragonSnapshot() 非 nil 且 Active);且
//   - **游戏在前台**(前台窗口属于游戏进程)—— 切到别的窗口就隐藏。
//
// 外观:半透明、无标题栏、单层背景、整窗圆角;每只敌人一张卡。
// 拖动:整窗可拖(WM_NCHITTEST → HTCAPTION),拖完位置存 dragon.pos。
// 固定:按 Ctrl 点击(或右键)切换「固定」——固定后不随前台切换隐藏。

var (
	dragonSrv  *server.Server
	dragonWnd  *dragonWindow
	dragonOnce bool
)

var pDeleteObject = gdi32.NewProc("DeleteObject")
var pGetTextExtentPoint32W = gdi32.NewProc("GetTextExtentPoint32W")

type gdiSize struct{ Cx, Cy int32 }

// measureText 用 GDI 精确量出当前选中字体下字符串的像素宽。
// drawText 的分段着色/字重依赖它推进 x —— 原先的 textWidth 是粗略估算,
// 混用粗体后会错位。
func measureText(hdc uintptr, s string) int32 {
	buf := syscall.StringToUTF16(s)
	var sz gdiSize
	pGetTextExtentPoint32W.Call(hdc, uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)-1), uintptr(unsafe.Pointer(&sz)))
	return sz.Cx
}

// 双缓冲:GDI 内存 DC,先画到内存再一次性 BitBlt,消除重绘闪烁。
var (
	pCreateCompatibleDC    = gdi32.NewProc("CreateCompatibleDC")
	pCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	pBitBlt                = gdi32.NewProc("BitBlt")
	pDeleteDC              = gdi32.NewProc("DeleteDC")
	pGetDC                 = user32.NewProc("GetDC")
	pReleaseDC             = user32.NewProc("ReleaseDC")
	pGetAsyncKeyState      = user32.NewProc("GetAsyncKeyState")
)

// ---- 前台窗口判断(只在其属于游戏时显示) ----

var (
	pGetForegroundWindow       = user32.NewProc("GetForegroundWindow")
	pGetWindowThreadProcessID  = user32.NewProc("GetWindowThreadProcessId")
	pOpenProcess               = kernel32.NewProc("OpenProcess")
	pQueryFullProcessImageName = kernel32.NewProc("QueryFullProcessImageNameW")
	pCloseHandle               = kernel32.NewProc("CloseHandle")
)

// gameProcessName 是 PC 版《洛克王国:世界》的进程名(实测窗口标题「洛克王国：世界」)。
const gameProcessName = "NRC-Win64-Shipping"

// foreIsGameOrSelf 报告当前前台窗口是否属于「游戏**或本程序自己**」。
//
// 为什么要把自己算进来:全屏游戏时想调画中画大小/设置,必须 Alt+Tab 切到
// exe 主窗口;若只认游戏,一切走开两个悬浮窗就全消失,根本没法边看边调
// (用户反馈)。把自己列进白名单后,切到本程序时悬浮窗保持显示。
func foreIsGameOrSelf() bool {
	return foreMatches(gameProcessName) || foreMatches(selfProcessName)
}

// foreIsGame 报告当前前台窗口是否属于游戏(不含本程序)。
func foreIsGame() bool {
	return foreMatches(gameProcessName)
}

// selfProcessName 是本程序自己的 exe 名(运行时取,避免写死)。
var selfProcessName = func() string {
	exe, err := os.Executable()
	if err != nil {
		return "rocom-go"
	}
	base := filepath.Base(exe)
	// 去掉扩展名,便于与 QueryFullProcessImageName 的结果做包含比较。
	if i := len(base) - 4; i > 0 && base[i] == '.' {
		base = base[:i]
	}
	return base
}()

// foreMatches 报告前台窗口的进程名是否包含 sub(大小写不敏感)。
func foreMatches(sub string) bool {
	fg, _, _ := pGetForegroundWindow.Call()
	if fg == 0 {
		return false
	}
	var pid uint32
	pGetWindowThreadProcessID.Call(fg, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 {
		return false
	}
	h, _, _ := pOpenProcess.Call(0x1000, 0, uintptr(pid)) // PROCESS_QUERY_LIMITED_INFORMATION
	if h == 0 {
		return false
	}
	defer pCloseHandle.Call(h)
	var buf [260]uint16
	n := uint32(260)
	r, _, _ := pQueryFullProcessImageName.Call(h, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
	if r == 0 {
		return false
	}
	exe := syscall.UTF16ToString(buf[:n])
	for i := len(exe) - 1; i >= 0; i-- {
		if exe[i] == '\\' || exe[i] == '/' {
			exe = exe[i+1:]
			break
		}
	}
	return containsFold(exe, sub)
}

func containsFold(s, sub string) bool {
	if len(sub) == 0 || len(s) < len(sub) {
		return false
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		ok := true
		for j := 0; j < len(sub); j++ {
			a, b := s[i+j], sub[j]
			if a >= 'A' && a <= 'Z' {
				a += 32
			}
			if b >= 'A' && b <= 'Z' {
				b += 32
			}
			if a != b {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// ---- 位置持久化 ----

func dragonPosFile() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(exe), "dragon.pos")
}

func loadDragonPos() (int32, int32, bool) {
	pf := dragonPosFile()
	if pf == "" {
		return 0, 0, false
	}
	b, err := os.ReadFile(pf)
	if err != nil {
		return 0, 0, false
	}
	var x, y int32
	if _, err := fmt.Sscanf(string(b), "%d,%d", &x, &y); err == nil {
		return x, y, true
	}
	return 0, 0, false
}

func saveDragonPos(x, y int32) {
	if pf := dragonPosFile(); pf != "" {
		_ = os.WriteFile(pf, []byte(fmt.Sprintf("%d,%d", x, y)), 0644)
	}
}

// newFont 同 gui_windows.go 的 initTheme 里的创建方式。
func newFont(height int32, weight uint32) uintptr {
	f, _, _ := pCreateFontW.Call(
		uintptr(height), 0, 0, 0, uintptr(weight), 0, 0, 0, 134, 0, 0, 5, 0,
		uintptr(unsafe.Pointer(u16("Microsoft YaHei UI"))))
	return f
}

type dragonWindow struct {
	hwnd uintptr
}

const (
	dgW       = 320
	dgPad     = 8
	dgCardH   = 62
	dgTimerID = 7
	// 小窗整体不透明度(%):在上一版 84 的基础上再降 20% → 67
	dgAlpha = 67
)

// 鼠标按下消息。窗口整块是 HTCAPTION(为了拖动),所以实际收到的是
// WM_NCLBUTTONDOWN(0x00A1);WM_LBUTTONDOWN 只在非 caption 区才来。
const (
	wmLButtonDown   = 0x0201
	wmNcLButtonDown = 0x00A1
)

// 配色:性格黄色、增益绿、减益红。
var (
	dgColBg      = rgb(20, 22, 28)  // 唯一的一层背景
	dgColName    = rgb(240, 244, 250)
	dgColDim     = rgb(150, 160, 175)
	// dgColPct:括号百分比的颜色 —— 纯白,与其余数值的灰色形成明显对比(用户要求「更亮一些」)
	dgColPct     = rgb(255, 255, 255)
	dgColNature  = rgb(255, 213, 79) // 性格:黄色
	dgColPos     = rgb(126, 231, 135) // + 增益:绿色
	dgColNeg     = rgb(255, 107, 107) // - 减益:红色
	dgColShiny   = rgb(255, 213, 79)
	// dgColSizeTag:体型/嗓音标签(大块头/小不点/婉转声/粗嗓门),青色与
	// 性格(黄)/增益(绿)/减益(红)区分。
	dgColSizeTag = rgb(120, 210, 255)
	// 性别符号着色:公 ♂ 蓝,母 ♀ 红(用户要求「公的是蓝色标记,母的是红色标记」)
	dgColGenderMale   = rgb(90, 170, 255)
	dgColGenderFemale = rgb(255, 120, 140)
)

// startDragonWindow 启动奇遇小窗线程(setupOverlay 里调用一次)。
func startDragonWindow(srv *server.Server) {
	if srv == nil || dragonOnce {
		return
	}
	dragonOnce = true
	dragonSrv = srv
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		runDragonWindow()
	}()
}

// runDragonWindow 建窗 + 消息循环(必须在锁定的 OS 线程)。
func runDragonWindow() {
	hInst, _, _ := pGetModuleHandleW.Call(0)
	cursor, _, _ := pLoadCursorW.Call(0, 32512)

	cls := u16("RocomGoDragon")
	wc := wndClassEx{
		lpfnWndProc:   syscall.NewCallback(dragonProc),
		hInstance:     hInst,
		hCursor:       cursor,
		hbrBackground: 0,
		lpszClassName: cls,
	}
	wc.cbSize = uint32(unsafe.Sizeof(wc))
	if r, _, _ := pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return
	}

	// 默认位置:屏幕右侧中部(用户当前用 1664,314 —— 屏幕 1920 边上)。
	// 有 dragon.pos 就用记忆的位置,否则贴右上角(不挡画面中央)。
	x, y := int32(0), int32(314)
	if px, py, ok := loadDragonPos(); ok {
		x, y = px, py
	} else {
		scrW, _, _ := pGetSystemMetrics.Call(smCxScreen)
		x = int32(scrW) - dgW - 16
		if x < 0 {
			x = 0
		}
	}
	h, _, _ := pCreateWindowExW.Call(
		// 默认带 WS_EX_TRANSPARENT(穿透,不挡游戏操作);主窗口「信息窗可拖」
		// 打开后去掉穿透进入可拖+固定模式(见 applyDragonStyle)。
		wsExTopMost|wsExToolWin|wsExLayered|wsExTransp|wsExNoAct,
		uintptr(unsafe.Pointer(cls)),
		uintptr(unsafe.Pointer(u16("龙龙骰奇遇透视"))),
		wsPopup,
		uintptr(x), uintptr(y), uintptr(dgW), uintptr(dgCardH+dgPad),
		0, 0, hInst, 0)
	if h == 0 {
		return
	}
	dragonWnd = &dragonWindow{hwnd: h}
	pSetLayeredWindowAttributes.Call(h, 0, uintptr(dgAlpha*255/100), lwaAlpha)
	pShowWindow.Call(h, 0)
	// **不再开独立定时器**:信息窗的内容只在「打新精灵」(战斗单位变化)时变,
	// 由 syncWindows 在数据变化时通知重绘即可,不需要按毫秒轮询。

	var m msgStruct
	for {
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		pDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// dragonProc 窗口过程。
func dragonProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmPaint:
		dragonPaint(hwnd)
		return 0
	case wmEraseBkgnd:
		return 1
	case wmNcHitTest:
		if dragonMoveOn {
			return htCaption
		}
		return 0
	case wmExitSizeMove:
		var rc struct{ L, T, R, B int32 }
		pGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
		saveDragonPos(rc.L, rc.T)
		return 0
	case wmClose:
		pShowWindow.Call(hwnd, 0)
		return 0
	}
	r, _, _ := pDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
}

// dragonPinned:固定后不随前台切换隐藏(用户可 Ctrl+点击切换)。
var dragonPinned bool

// dragonMoveOn:信息窗「可拖/固定」开关(由 exe 主窗口按钮控制)。
// 开 → 去掉鼠标穿透、可拖动、切屏不隐藏;关 → 穿透、只显示、切屏隐藏。
var dragonMoveOn bool

// toggleDragonMove 由主窗口「信息窗可拖」按钮调用,返回切换后的状态。
func toggleDragonMove() bool {
	dragonMoveOn = !dragonMoveOn
	dragonPinned = dragonMoveOn // 可拖 = 同时固定(切屏不隐藏)
	applyDragonStyle()
	return dragonMoveOn
}

// toggleDragonMoveTo 由「移动窗口」统一开关调用:直接设成指定状态(不再取反)。
func toggleDragonMoveTo(on bool) {
	dragonMoveOn = on
	dragonPinned = on
	applyDragonStyle()
}

// applyDragonStyle 按 dragonMoveOn 切换窗口鼠标穿透。
func applyDragonStyle() {
	if dragonWnd == nil || dragonWnd.hwnd == 0 {
		return
	}
	h := dragonWnd.hwnd
	ex, _, _ := pGetWindowLongPtrW.Call(h, uintptr(gwlExStyle))
	nw := (ex | wsExLayered | wsExTopMost | wsExToolWin | wsExNoAct)
	if dragonMoveOn {
		nw &^= wsExTransp // 收鼠标才能拖
	} else {
		nw |= wsExTransp // 穿透,不挡操作
	}
	pSetWindowLongPtrW.Call(h, uintptr(gwlExStyle), nw)
	pSetWindowPos.Call(h, hwndTopmost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpFrameChanged|swpNoActivate)
}

var (
	dragonLastH int32
	dragonLastW int32
	// dragonWantShow / dragonShown:由统一的 syncWindows 设置/驱动。
	dragonWantShow bool
	dragonShown    bool
	// dragonLastSig:上次绘制时的内容签名 —— 只有内容真的变了才重绘。
	// 信息窗的内容只在「打新精灵/换敌人」时变,不需要按毫秒轮询。
	dragonLastSig string
)

// dragonSig 把要显示的内容压成一个签名(名字/等级/性格/三围/异色)。
func dragonSig(d *server.DragonPayload) string {
	if d == nil {
		return ""
	}
	var b []byte
	for _, p := range d.Pets {
		b = append(b, p.Name...)
		b = append(b, '|')
		b = append(b, fmt.Sprintf("%d/%s/%s/%d/%d/%d/%v/%s", p.Lv, p.Nature, p.NatureEffect,
			p.Height, p.Weight, p.Voice, p.Shiny, p.Gender)...)
		// 百分位参与签名:否则同一只精灵百分位变化(理论上不变,但换形态/换 base 时会变)
		// 不会触发重绘。
		if p.HeightPct != nil {
			b = append(b, fmt.Sprintf("/h%.4f", *p.HeightPct)...)
		}
		if p.WeightPct != nil {
			b = append(b, fmt.Sprintf("/w%.4f", *p.WeightPct)...)
		}
		b = append(b, ';')
	}
	return string(b)
}

// dgSigChanged 报告内容是否与上次绘制不同(变了才需要重绘)。
func dgSigChanged(d *server.DragonPayload) bool {
	s := dragonSig(d)
	if s == dragonLastSig {
		return false
	}
	dragonLastSig = s
	return true
}

// ---- 绘制 ----

type gdiRC struct{ L, T, R, B int32 }

func fillRect(hdc, brush uintptr, r gdiRC) {
	pFillRect.Call(hdc, uintptr(unsafe.Pointer(&r)), brush)
}

func roundRectFill(hdc uintptr, brush, pen uintptr, r gdiRC, radius uintptr) {
	ob, _, _ := pSelectObject.Call(hdc, brush)
	op, _, _ := pSelectObject.Call(hdc, pen)
	pRoundRect.Call(hdc, uintptr(r.L), uintptr(r.T), uintptr(r.R), uintptr(r.B), radius, radius)
	pSelectObject.Call(hdc, op)
	pSelectObject.Call(hdc, ob)
}

func drawText(hdc uintptr, s string, x, y, w, h int32, col uintptr) int32 {
	buf := syscall.StringToUTF16(s)
	pSetTextColor.Call(hdc, col)
	r := gdiRC{x, y, x + w, y + h}
	pDrawTextW.Call(hdc, uintptr(unsafe.Pointer(&buf[0])), ^uintptr(0),
		uintptr(unsafe.Pointer(&r)), 0x0020|0x0100|0x0004) // SINGLELINE|NOCLIP|TABSTOP
	return x + measureText(hdc, s)
}

// textWidth 粗略估算文字宽度(中文按字宽,ASCII 按 0.55 字宽)。
// 用于把「性格 + 增益/减益」分段着色时逐段累加 x。
func textWidth(s string) int32 {
	var w float64
	for _, r := range s {
		if r < 128 {
			w += 7.2
		} else {
			w += 13.2
		}
	}
	return int32(w)
}

// dragonContentW 按内容算出信息窗应有的宽度(自适应,不留大片空白)。
// 取「三行里最宽的那行」+ 左右 padding。
// 原先这里用 textWidth 的粗略估算(ASCII 7.2px / 中文 13.2px)再乘 118% 余量,
// 与实际 GDI 绘制宽度差出 80~100px → 窗口比内容宽一大截,右边露出大片黑底
// (用户反馈「黑色背景不是自适应的,右边一大块留白」)。现改为用同一套字体在
// 屏幕 DC 上 GetTextExtentPoint32W 精确量宽 —— 与 dragonPaint 完全一致。
func dragonContentW(d *server.DragonPayload) int32 {
	if d == nil || len(d.Pets) == 0 {
		return 180
	}
	hdc, _, _ := pGetDC.Call(0)
	defer func() {
		if hdc != 0 {
			pReleaseDC.Call(0, hdc)
		}
	}()
	// measure 用真实字体量宽;拿不到 DC 时才退回估算。
	measure := func(font uintptr, s string) int32 {
		if hdc != 0 {
			pSelectObject.Call(hdc, font)
			return measureText(hdc, s)
		}
		return textWidth(s)
	}
	var maxW int32
	for _, p := range d.Pets {
		name := p.Name
		if name == "" {
			name = "未知精灵"
		}
		// 第 1 行:名字 + Lv + 性别(都用 dragonNameFont)。异色标贴右边界,另留一点。
		title := fmt.Sprintf("%s  Lv.%d", name, p.Lv)
		if p.Gender != "" {
			title += "  " + p.Gender
		}
		l1 := measure(dragonNameFont(), title)
		if p.Shiny {
			l1 += measure(dragonFont(), "异色") + 10
		}
		// 第 2 行:性格 + 增减 + 体型/嗓音标签(dragonFont)。
		l2 := measure(dragonFont(), p.Nature) + 8 + measure(dragonFont(), p.NatureEffect)
		for _, tag := range p.SizeTags {
			l2 += 8 + measure(dragonFont(), tag)
		}
		// 第 3 行:普通段 + 粗体括号百分比段,与 dragonPaint 的分段逐字对应。
		var l3 int32
		l3 += measure(dragonFont(), fmt.Sprintf("体重 %.2fkg", float64(p.Weight)/1000))
		if p.WeightPct != nil {
			l3 += measure(dragonStatsFont(), fmt.Sprintf("  (%.1f%%)", *p.WeightPct))
		}
		l3 += measure(dragonFont(), fmt.Sprintf("   身高 %.2fm", float64(p.Height)/100))
		if p.HeightPct != nil {
			l3 += measure(dragonStatsFont(), fmt.Sprintf("  (%.1f%%)", *p.HeightPct))
		}
		l3 += measure(dragonFont(), "   声 ")
		l3 += measure(dragonStatsFont(), fmt.Sprintf("%d", p.Voice))
		w := l1
		if l2 > w {
			w = l2
		}
		if l3 > w {
			w = l3
		}
		if w > maxW {
			maxW = w
		}
	}
	w := maxW + dgPad*2 + 4
	if w < 150 {
		w = 150
	}
	if w > 460 {
		w = 460
	}
	return w
}

func dragonPaint(hwnd uintptr) {
	var ps paintStruct
	hdc, _, _ := pBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		pEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		return
	}
	defer pEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))

	var d *server.DragonPayload
	if dragonSrv != nil {
		d = dragonSrv.DragonSnapshot()
	}
	n := 0
	if d != nil {
		n = len(d.Pets)
	}
	need := int32(dgCardH*n + dgPad)
	if need < dgCardH {
		need = dgCardH
	}
	// 宽度自适应内容(不再固定 320 导致右边大片留白)。
	cw := dragonContentW(d)

	// 双缓冲:内存 DC
	mdc, _, _ := pCreateCompatibleDC.Call(hdc)
	mbmp, _, _ := pCreateCompatibleBitmap.Call(hdc, uintptr(cw), uintptr(need))
	oldBmp, _, _ := pSelectObject.Call(mdc, mbmp)

	// **唯一一层背景**
	bgBrush, _, _ := pCreateSolidBrush.Call(dgColBg)
	fillRect(mdc, bgBrush, gdiRC{0, 0, cw, need})
	pDeleteObject.Call(bgBrush)
	pSetBkMode.Call(mdc, 1) // TRANSPARENT

	y := int32(2)
	for i := 0; i < n; i++ {
		p := d.Pets[i]

		// 第 1 行:名字 + Lv (+ 异色标)
		pSelectObject.Call(mdc, dragonNameFont())
		name := p.Name
		if name == "" {
			name = "未知精灵"
		}
		// 第 1 行:名字 + 等级,然后性别符号单独着色(公 ♂ 蓝 / 母 ♀ 红)
		title := fmt.Sprintf("%s  Lv.%d", name, p.Lv)
		x := drawText(mdc, title, dgPad, y+2, cw-dgPad*2, 20, dgColName)
		if p.Gender != "" {
			gcol := dgColGenderMale
			if p.Gender == "♀" {
				gcol = dgColGenderFemale
			}
			x = drawText(mdc, "  "+p.Gender, x, y+2, cw-dgPad*2, 20, gcol)
		}
		if p.Shiny {
			drawText(mdc, "异色", cw-dgPad-40, y+2, 40, 18, dgColShiny)
		}

		// 第 2 行:性格名(黄) + 增益(绿) + 减益(红),不再带「性格」二字
		pSelectObject.Call(mdc, dragonFont())
		nx := int32(dgPad)
		if p.Nature != "" {
			nx = drawText(mdc, p.Nature, nx, y+22, cw-dgPad*2, 18, dgColNature)
			nx += 8
		}
		if p.NatureEffect != "" {
			// NatureEffect 形如「物攻+ 魔攻-」,按空格拆分逐段上色。
			for _, seg := range splitSpaces(p.NatureEffect) {
				col := dgColDim
				if len(seg) > 0 {
					if seg[len(seg)-1] == '+' {
						col = dgColPos
					} else if seg[len(seg)-1] == '-' {
						col = dgColNeg
					}
				}
				nx = drawText(mdc, seg, nx, y+22, cw-nx-dgPad, 18, col)
				nx += 6
			}
		}
		// 体型/嗓音标签(大块头/小不点/婉转声/粗嗓门)接在同一行后面。
		for _, tag := range p.SizeTags {
			nx += 8
			nx = drawText(mdc, tag, nx, y+22, cw-nx-dgPad, 18, dgColSizeTag)
		}

		// 第 3 行:体重/身高/声 —— 括号百分比与声音数值用粗体+亮白,
		// 其余数值与标签保持普通字重(用户要求:括号和里面的百分比是粗体、更亮,
		// 括号前留两个空格不与数值挨太近,声音数值同样粗体+亮)。
		// 用 GDI 精确量宽推进 x,避免粗体/常规体混排时错位。
		pSelectObject.Call(mdc, dragonFont())
		sx := int32(dgPad)
		drawSeg := func(s string, bold bool, col uintptr) {
			if bold {
				pSelectObject.Call(mdc, dragonStatsFont())
			} else {
				pSelectObject.Call(mdc, dragonFont())
			}
			sx = drawText(mdc, s, sx, y+40, cw-sx-dgPad, 18, col)
		}
		drawSeg(fmt.Sprintf("体重 %.2fkg", float64(p.Weight)/1000), false, dgColDim)
		if p.WeightPct != nil {
			drawSeg(fmt.Sprintf("  (%.1f%%)", *p.WeightPct), true, dgColPct)
		}
		drawSeg(fmt.Sprintf("   身高 %.2fm", float64(p.Height)/100), false, dgColDim)
		if p.HeightPct != nil {
			drawSeg(fmt.Sprintf("  (%.1f%%)", *p.HeightPct), true, dgColPct)
		}
		drawSeg("   声 ", false, dgColDim)
		drawSeg(fmt.Sprintf("%d", p.Voice), true, dgColPct)
		pSelectObject.Call(mdc, dragonFont())

		y += dgCardH
	}

	// 一次性贴到窗口
	pBitBlt.Call(hdc, 0, 0, uintptr(cw), uintptr(need), mdc, 0, 0, 0x00CC0020) // SRCCOPY

	pSelectObject.Call(mdc, oldBmp)
	pDeleteObject.Call(mbmp)
	pDeleteDC.Call(mdc)
}

// splitSpaces 按空格切分(保留非空段)。
func splitSpaces(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == ' ' {
			if cur != "" {
				out = append(out, cur)
				cur = ""
			}
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

// ---- 字体缓存 ----

var (
	dragonFontH      uintptr
	dragonNameFontH  uintptr
	dragonStatsFontH uintptr
)

func dragonFont() uintptr {
	if dragonFontH == 0 {
		dragonFontH = newFont(-13, 400)
	}
	return dragonFontH
}
func dragonNameFont() uintptr {
	if dragonNameFontH == 0 {
		dragonNameFontH = newFont(-15, 700)
	}
	return dragonNameFontH
}
// dragonStatsFont:括号百分比的粗体(14px + weight 700,比周围数值更醒目)。
func dragonStatsFont() uintptr {
	if dragonStatsFontH == 0 {
		dragonStatsFontH = newFont(-14, 700)
	}
	return dragonStatsFontH
}

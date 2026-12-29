//go:build windows

package main

// 原生「鼠标穿透」悬浮窗(替代浏览器 PiP)。
//
// 浏览器原生 PiP 是 Chrome 的顶层窗口(always-on-top):鼠标落在它上面时 Windows
// 会把系统光标画出来(游戏的指针锁定就失效/呼出鼠标)。网页无法给它加穿透样式。
//
// 这里用原生 Win32 窗口:
//   - WS_EX_TRANSPARENT + WS_EX_LAYERED : 鼠标事件全部穿透给下面的游戏,不接收任何输入
//   - WS_EX_NOACTIVATE                   : 永不抢焦点
//   - WS_EX_TOPMOST | WS_EX_TOOLWINDOW   : 始终置顶、不出现在任务栏
//
// 画面来源:网页用现有 pipDraw 画到离屏 canvas → POST PNG 到 /api/overlay/frame;
// 本窗口定时轮询帧序号,有新帧就解码并重绘。地图渲染逻辑只有一份,不重复实现。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg"
	_ "image/png"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"github.com/zxsos/rocom-go/internal/server"
)

var (
	// 初始逻辑尺寸 340;run() 里按 DPI 换算成物理像素(避免 DWM 位图拉伸发糊)。
	ovW, ovH int32 = 340, 340
)

const (

	wsPopup    = 0x80000000
	wsExLayered = 0x00080000
	wsExTransp  = 0x00000020
	wsExNoAct   = 0x08000000
	wsExTopMost = 0x00000008
	wsExToolWin = 0x00000080

	wmTimer       = 0x0113
	wmPaint       = 0x000F
	wmEraseBkgnd  = 0x0014
	wmMouseActive = 0x0021
	vkMenu        = 0x12 // Alt 键的虚拟键码(wmLButtonDown/pGetAsyncKeyState 在 dragon_window_windows.go 已声明)
	wmAppShow     = 0x8002
	wmAppHide     = 0x8003
	wmAppInterval = 0x8004
	wmAppCorner   = 0x8005
	wmAppMove     = 0x8006
	wmAppSize     = 0x8007
	wmAppOpacity  = 0x8008
	wmAppFrame    = 0x8009 // 新帧到达(server 收到 /api/overlay/frame 后 Post)立刻重画
	wmNcHitTest   = 0x0084
	wmExitSizeMove = 0x0232
	wmEnterSizeMove = 0x0231
	htCaption     = 2
	swpFrameChanged = 0x0020
	swHide        = 0
	swShowNoAct   = 4
	hwndTopmost   = ^uintptr(0) // (HWND)-1
	swpNoActivate = 0x0010
	swpNoSize     = 0x0001
	swpNoMove     = 0x0002
	swpNoZOrder   = 0x0004
	lwaAlpha      = 0x0002
	biRGB         = 0
	smCxScreen    = 0
	maNoActivate  = 3
)

type bitmapInfoHeader struct {
	biSize          uint32
	biWidth         int32
	biHeight        int32
	biPlanes        uint16
	biBitCount      uint16
	biCompression   uint32
	biSizeImage     uint32
	biXPelsPerMeter int32
	biYPelsPerMeter int32
	biClrUsed       uint32
	biClrImportant  uint32
}

type bitmapInfo struct {
	bmiHeader bitmapInfoHeader
	bmiColors [1]uint32
}

type overlayWin struct {
	srv     *server.Server
	mu      sync.Mutex
	hwnd    uintptr
	ready   chan struct{}
	// dib:已转换好的 BGRA 像素缓存(只在收到新帧时转换一次,WM_PAINT 直接画)。
	dib     []byte
	dw, dh  int
	lastSeq uint64
	visible bool
	lastOn  bool // 主窗口「开启/关闭小窗」按钮最近一次同步到的状态
	// hiddenByFocus:因为游戏不在前台而临时隐藏(切回游戏要恢复显示)。
	hiddenByFocus bool
}

// 主窗口可调参数(带原子变量,供 GUI 线程与悬浮窗线程读写)。
var (
	overlayCorner atomic.Int32 // 圆角半径(px),0=直角
	overlaySizeW  atomic.Int32 // 悬浮窗宽(物理 px)
	overlaySizeH  atomic.Int32 // 悬浮窗高(物理 px)
	overlayZoom   atomic.Int32 // 小窗内地图缩放(百分比,400=4 倍)
	overlayOpacity atomic.Int32 // 小窗不透明度(百分比,93=当前观感)
)

func init() {
	overlayCorner.Store(16)
	overlaySizeW.Store(340)
	overlaySizeH.Store(340)
	overlayZoom.Store(400)
	overlayOpacity.Store(93)
}

var (
	ovWnd  *overlayWin
	ovOnce sync.Once

	pSetLayeredWindowAttributes = user32.NewProc("SetLayeredWindowAttributes")
	pInvalidateRect             = user32.NewProc("InvalidateRect")
	pBeginPaint                 = user32.NewProc("BeginPaint")
	pEndPaint                   = user32.NewProc("EndPaint")
	pSetTimer                   = user32.NewProc("SetTimer")
	pStretchDIBits              = gdi32.NewProc("StretchDIBits")
	pFillRect                   = user32.NewProc("FillRect")
	pGetStockObject             = gdi32.NewProc("GetStockObject")
	pGetSystemMetrics           = user32.NewProc("GetSystemMetrics")
	pKillTimer                  = user32.NewProc("KillTimer")
	pCreateRoundRectRgn         = gdi32.NewProc("CreateRoundRectRgn")
	pSetWindowRgn               = user32.NewProc("SetWindowRgn")
	pSetStretchBltMode          = gdi32.NewProc("SetStretchBltMode")
	pSetBrushOrgEx              = gdi32.NewProc("SetBrushOrgEx")
	pGetWindowLongPtrW          = user32.NewProc("GetWindowLongPtrW")
	pSetWindowLongPtrW          = user32.NewProc("SetWindowLongPtrW")
	pGetWindowRect              = user32.NewProc("GetWindowRect")
	pGetDpiForSystem            = user32.NewProc("GetDpiForSystem")
	pSetThreadDpiAwareness      = user32.NewProc("SetThreadDpiAwarenessContext")
)

// overlayMove 是否处于「移动模式」(临时关掉鼠标穿透/不抢焦点,便于拖动)。
var overlayMove atomic.Bool

var (
	overlayHotkeyMu    sync.RWMutex
	overlayHotkeyValue = "Ctrl+Alt+P"
)

func currentOverlayHotkey() string {
	overlayHotkeyMu.RLock()
	defer overlayHotkeyMu.RUnlock()
	return overlayHotkeyValue
}

func setOverlayHotkey(s string) {
	overlayHotkeyMu.Lock()
	overlayHotkeyValue = s
	overlayHotkeyMu.Unlock()
}

// gwlExStyle 用变量避免常量 -20 直接转 uintptr 溢出(运行时按 64 位符号扩展)。
var gwlExStyle int32 = -20

// overlayPosFile 返回记录小窗位置的文本文件(与 exe 同目录,内容 "x,y")。
func overlayPosFile() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(exe), "overlay.pos")
}

type overlaySettings struct {
	IntervalMs int `json:"intervalMs"`
	Corner     int `json:"corner"`
	Width      int `json:"width"`
	Height     int `json:"height"`
	Zoom       int `json:"zoom"`
	Opacity    int `json:"opacity"`
	Hotkey     string `json:"hotkey"`
	// On:画中画是否开启。**指针**是为了区分「老配置文件没这个字段」(nil)
	// 与「用户明确关了」(false) —— 老配置要按默认开启处理。
	On *bool `json:"on,omitempty"`
}

func overlayCfgFile() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(exe), "overlay.cfg")
}

// loadOverlaySettings 启动时读回上次「应用」的设置(间隔/圆角/宽高/地图缩放)。
func loadOverlaySettings(srv *server.Server) {
	// 默认值按用户当前在用的配置(2026-12-19 定):
	//   间隔 50ms / 圆角 100px(300px 窗口下呈圆形) / 300×300 / 地图大小 1220%
	//   / 不透明度 100% / 快捷键 Ctrl+M / 画中画默认开启。
	// 首次启动(没有 overlay.cfg)或配置文件缺字段时就用这套。
	cfg := overlaySettings{
		IntervalMs: 50, Corner: 100, Width: 300, Height: 300,
		Zoom: 1220, Opacity: 100, Hotkey: "Ctrl+M",
	}
	if pf := overlayCfgFile(); pf != "" {
		if b, err := os.ReadFile(pf); err == nil {
			_ = json.Unmarshal(b, &cfg)
		}
	}
	if cfg.IntervalMs < 50 {
		cfg.IntervalMs = 50
	}
	if cfg.IntervalMs > 2000 {
		cfg.IntervalMs = 2000
	}
	if cfg.Corner < 0 {
		cfg.Corner = 0
	}
	// 圆角上限放到 400:窗口宽度常见 300~340,圆角 ≥ 短边一半时就是完整的
	// 圆形/胶囊;之前卡在 80 导致「想拉满变圆却拉不动」(用户反馈)。
	if cfg.Corner > 400 {
		cfg.Corner = 400
	}
	if cfg.Width < 120 {
		cfg.Width = 120
	}
	if cfg.Width > 1600 {
		cfg.Width = 1600
	}
	if cfg.Height < 120 {
		cfg.Height = 120
	}
	if cfg.Height > 1600 {
		cfg.Height = 1600
	}
	if cfg.Zoom < 50 {
		cfg.Zoom = 50
	}
	if cfg.Zoom > 10000 {
		cfg.Zoom = 10000
	}
	if cfg.Opacity < 10 {
		cfg.Opacity = 10
	}
	if cfg.Opacity > 100 {
		cfg.Opacity = 100
	}
	overlayCorner.Store(int32(cfg.Corner))
	overlaySizeW.Store(int32(cfg.Width))
	overlaySizeH.Store(int32(cfg.Height))
	overlayZoom.Store(int32(cfg.Zoom))
	overlayOpacity.Store(int32(cfg.Opacity))
	setOverlayHotkey(cfg.Hotkey)
	srv.SetOverlayInterval(cfg.IntervalMs)
	srv.SetOverlayZoom(cfg.Zoom)
	// 画中画开关:**默认开启**。老配置文件没有 on 字段(nil)时也按开启处理,
	// 只有用户明确关过(false)才保持关闭。
	//
	// ⚠️ 这里只记状态,**不能直接 Show/Hide**:本函数在窗口创建前调用,
	// 此时 ovWnd 还没建好,ovPost 会丢消息(实测会「退出后不亮」)。
	// 真正应用在 setupOverlay 的窗口就绪之后(见 applyOverlayOnFromCfg)。
	on := true
	if cfg.On != nil {
		on = *cfg.On
	}
	overlayWantOn = on
}

// overlayWantOn:启动时从配置读到的「画中画应处于开启态」。
// 窗口还没建好时先记着,等 setupOverlay 里窗口就绪后再应用。
var overlayWantOn bool

// saveOverlaySettings 把当前参数写到 exe 同目录 overlay.cfg。
func saveOverlaySettings() {
	pf := overlayCfgFile()
	if pf == "" {
		return
	}
	cfg := overlaySettings{
		IntervalMs: currentOverlayMs(),
		Corner:     int(overlayCorner.Load()),
		Width:      int(overlaySizeW.Load()),
		Height:     int(overlaySizeH.Load()),
		Zoom:       int(overlayZoom.Load()),
		Opacity:    int(overlayOpacity.Load()),
		Hotkey:     currentOverlayHotkey(),
	}
	// 画中画开关状态一起存:退出再打开要保持上次的开关。
	if ovWnd != nil && ovWnd.srv != nil {
		on := ovWnd.srv.OverlayOn()
		cfg.On = &on
	}
	if b, err := json.MarshalIndent(cfg, "", "  "); err == nil {
		_ = os.WriteFile(pf, b, 0644)
	}
}

type paintStruct struct {
	hdc         uintptr
	fErase      int32
	rcPaint     struct{ Left, Top, Right, Bottom int32 }
	fRestore    int32
	fIncUpdate  int32
	rgbReserved [32]byte
}

// setupOverlay 由 main 调一次:启动原生悬浮窗线程并注册 server 的显示/隐藏钩子。
func setupOverlay(srv *server.Server) {
	ovOnce.Do(func() {
		loadOverlaySettings(srv)
		ovWnd = &overlayWin{srv: srv, ready: make(chan struct{})}
		srv.SetOverlayHooks(func() { ovPost(wmAppShow) }, func() { ovPost(wmAppHide) })
		// 新帧到达时立刻 PostMessage 唤醒重画(不等 wmTimer 轮询 → 省掉 ~1.5×ms 的串行等待)
		srv.SetOverlayFrameHook(func() { ovPost(wmAppFrame) })
		go ovWnd.run()
		<-ovWnd.ready // 等窗口建好再放 web 进来,避免第一次 show 丢消息
		// 恢复上次的画中画开关(默认开)。必须放在窗口就绪之后,否则
		// ShowOverlay 的钩子会因 hwnd 未就绪而丢消息。
		if overlayWantOn {
			srv.ShowOverlay()
		} else {
			srv.HideOverlay()
		}
		// 龙龙骰奇遇「独立小窗」:exe 自己的置顶窗(不依赖网页)。它按 dragon 快照
		// 自己显示/隐藏 —— 有龙棋士在场就出现。
		startDragonWindow(srv)
	})
}

func ovPost(msg uint32) {
	ov := ovWnd
	if ov == nil {
		return
	}
	ov.mu.Lock()
	h := ov.hwnd
	ov.mu.Unlock()
	if h != 0 {
		pPostMessageW.Call(h, uintptr(msg), 0, 0)
	}
}

// applyOverlayFrame 取最新帧(seq 变了才处理)→ PNG 解码 → 转 BGRA → Invalidate。
// 从原来的 wmTimer 里抽出来,wmAppFrame(新帧到达的唤醒)和 wmTimer(轮询兜底)共用。
func applyOverlayFrame(o *overlayWin, hwnd uintptr) {
	if o == nil || o.srv == nil {
		return
	}
	b, seq := o.srv.OverlayFrame()
	o.mu.Lock()
	changed := seq != o.lastSeq
	o.mu.Unlock()
	if !changed || len(b) == 0 {
		return
	}
	img, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return
	}
	rgba := image.NewRGBA(img.Bounds())
	draw.Draw(rgba, rgba.Bounds(), img, img.Bounds().Min, draw.Src)
	w, h := rgba.Bounds().Dx(), rgba.Bounds().Dy()
	// 一次性转成 BGRA 缓存(StretchDIBits 的 32bpp BI_RGB 要 BGRA 顺序)。
	dib := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		row := rgba.Pix[y*rgba.Stride : y*rgba.Stride+w*4]
		out := dib[y*w*4 : y*w*4+w*4]
		for x := 0; x < w; x++ {
			out[x*4] = row[x*4+2]
			out[x*4+1] = row[x*4+1]
			out[x*4+2] = row[x*4]
			out[x*4+3] = 255
		}
	}
	o.mu.Lock()
	o.dib, o.dw, o.dh = dib, w, h
	o.lastSeq = seq
	o.mu.Unlock()
	pInvalidateRect.Call(hwnd, 0, 0)
}

func (o *overlayWin) run() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// 让悬浮窗线程感知 DPI,避免系统把窗口位图拉伸导致发糊。
	pSetThreadDpiAwareness.Call(^uintptr(3)) // PER_MONITOR_AWARE_V2
	ovW = overlaySizeW.Load()
	ovH = overlaySizeH.Load()
	if ovW < 120 {
		ovW = 340
	}
	if ovH < 120 {
		ovH = 340
	}
	if o.srv != nil {
		o.srv.SetOverlaySize(int(ovW), int(ovH))
	}

	hInst, _, _ := pGetModuleHandleW.Call(0)
	cursor, _, _ := pLoadCursorW.Call(0, 32512)
	cls := u16("RocomGoOverlay")
	wc := wndClassEx{
		lpfnWndProc:   syscall.NewCallback(overlayProc),
		hInstance:     hInst,
		hCursor:       cursor,
		hbrBackground: 0,
		lpszClassName: cls,
	}
	wc.cbSize = uint32(unsafe.Sizeof(wc))
	if r, _, err := pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		log.Printf("悬浮窗注册窗口类失败: %v", err)
		close(o.ready)
		return
	}
	// 初始放主屏右上角(留 16px 边距)。
	scrW, _, _ := pGetSystemMetrics.Call(smCxScreen)
	x := int32(scrW) - ovW - 16
	y := int32(16)
	if x < 0 {
		x = 0
	}
	// 读取上次拖动保存的位置(有则用)。
	if pf := overlayPosFile(); pf != "" {
		if b, err := os.ReadFile(pf); err == nil {
			var sx, sy int32
			if _, err := fmt.Sscanf(string(b), "%d,%d", &sx, &sy); err == nil {
				x, y = sx, sy
			}
		}
	}
	h, _, err := pCreateWindowExW.Call(
		// 默认带 WS_EX_TRANSPARENT(鼠标穿透,不挡游戏点击);点主窗口
		// 「移动小窗」才去掉穿透进入可拖模式(见 applyOverlayMove)。
		wsExLayered|wsExTransp|wsExNoAct|wsExTopMost|wsExToolWin,
		uintptr(unsafe.Pointer(cls)),
		uintptr(unsafe.Pointer(u16("rocom-go 小窗"))),
		wsPopup,
		uintptr(x), uintptr(y), uintptr(ovW), uintptr(ovH),
		0, 0, hInst, 0)
	if h == 0 {
		log.Printf("悬浮窗创建失败: %v", err)
		close(o.ready)
		return
	}
	o.mu.Lock()
	o.hwnd = h
	o.mu.Unlock()
	// 按配置应用不透明度(WS_EX_LAYERED 已设)。
	applyOverlayOpacity(h)
	// 帧轮询间隔(ms)由主窗口输入框可调,默认 200(网页端按这个 ms 节流推帧)。
	ms := uintptr(o.srv.OverlayInterval())
	pSetTimer.Call(h, 1, ms, 0)
	applyOverlayCorner(h)
	close(o.ready)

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

func overlayProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	o := ovWnd
	switch msg {
	case wmAppShow:
		if o != nil {
			o.mu.Lock()
			o.visible = true
			o.mu.Unlock()
		}
		applyOverlayCorner(hwnd)
		pShowWindow.Call(hwnd, swShowNoAct)
		pSetWindowPos.Call(hwnd, hwndTopmost, 0, 0, uintptr(ovW), uintptr(ovH), swpNoMove|swpNoSize|swpNoActivate)
		pInvalidateRect.Call(hwnd, 0, 0)
		// 立即同步信息窗,别等定时器(否则会出现「先亮画中画、后亮信息窗」)。
		if o != nil {
			syncWindows(o)
		}
		return 0
	case wmAppHide:
		if o != nil {
			o.mu.Lock()
			o.visible = false
			o.mu.Unlock()
		}
		pShowWindow.Call(hwnd, swHide)
		// 关闭画中画时信息窗也立刻跟着消失(同一套判定)。
		if o != nil {
			syncWindows(o)
		}
		return 0
	case wmAppCorner:
		applyOverlayCorner(hwnd)
		return 0
	case wmAppOpacity:
		applyOverlayOpacity(hwnd)
		return 0
	case wmAppSize:
		// 主窗口改了宽高:立即改窗口尺寸(圆角区域、上报给网页的像素尺寸一起更新)。
		w, h := int32(wParam), int32(lParam)
		if w < 120 {
			w = 120
		}
		if w > 1600 {
			w = 1600
		}
		if h < 120 {
			h = 120
		}
		if h > 1600 {
			h = 1600
		}
		ovW, ovH = w, h
		if o != nil && o.srv != nil {
			o.srv.SetOverlaySize(int(w), int(h))
		}
		applyOverlayCorner(hwnd)
		pSetWindowPos.Call(hwnd, 0, 0, 0, uintptr(w), uintptr(h), swpNoMove|swpNoZOrder|swpNoActivate)
		pInvalidateRect.Call(hwnd, 0, 0)
		return 0
	case wmAppMove:
		applyOverlayMove(hwnd)
		return 0
	case wmNcHitTest:
		// 只在「移动小窗」模式(主窗口开关)下整窗可拖;平时穿透。
		if overlayMove.Load() {
			return htCaption
		}
		return 0
	case wmExitSizeMove:
		// 拖动/缩放结束:记住位置,重开 exe 还能在原位。
		var rc struct{ L, T, R, B int32 }
		pGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
		if pf := overlayPosFile(); pf != "" {
			_ = os.WriteFile(pf, []byte(fmt.Sprintf("%d,%d", rc.L, rc.T)), 0644)
		}
		// 拖动结束:恢复定时器(拖动期间暂停了,见 wmEnterSizeMove)。
		if o != nil && o.srv != nil {
			pSetTimer.Call(hwnd, 1, uintptr(o.srv.OverlayInterval()), 0)
		}
		return 0
	case wmEnterSizeMove:
		// 拖动开始:暂停定时器 —— 否则拖动时每 200ms 一次 SetWindowPos+重绘,
		// 表现为「一拖就闪」(用户反馈)。
		pKillTimer.Call(hwnd, 1)
		return 0
	case wmAppInterval:
		if o != nil && o.srv != nil {
			pKillTimer.Call(hwnd, 1)
			pSetTimer.Call(hwnd, 1, uintptr(o.srv.OverlayInterval()), 0)
		}
		return 0
	case wmMouseActive:
		return maNoActivate // 永不激活
	case wmTimer:
		if o != nil {
			o.mu.Lock()
			vis := o.visible
			o.mu.Unlock()
			// 统一判定**无条件**跑:画中画关着时信息窗也要有人驱动显隐,
			// 否则会出现「关掉画中画后信息窗状态卡住」。
			syncWindows(o)
			if vis {
				// 游戏按 ESC 可能会切换全屏/重排 z-order,定时重新置顶把悬浮窗找回来(不抢焦点)。
				pSetWindowPos.Call(hwnd, hwndTopmost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
			}
			// 各来源(按钮/网页卸载)开关悬浮窗后,同步主窗口按钮文字。
			if o.srv != nil {
				on := o.srv.OverlayOn()
				if on != o.lastOn {
					o.lastOn = on
					if overlayBtnHwnd != 0 {
						// 文案固定为「开启画中画」,只重绘让高亮跟着状态走。
						pInvalidateRect.Call(overlayBtnHwnd, 0, 1)
						// 状态是从别处(网页/快捷键)改的,也落盘一次,保证退出后
						// 再打开还是这个开关状态。
						saveOverlaySettings()
					}
				}
			}
		}
		if o != nil && o.srv != nil {
			applyOverlayFrame(o, hwnd)
		}
		return 0
	case wmAppFrame:
		// server 收到新帧 → 立刻 PostMessage 唤醒(不等 wmTimer 轮询)。
		// 之前浏览器 ms 一次、exe 也 ms 轮询 → 两个时钟错开,多等 1.5×ms。
		if o != nil && o.srv != nil {
			applyOverlayFrame(o, hwnd)
		}
		return 0
	case wmEraseBkgnd:
		return 1
	case wmPaint:
		var ps paintStruct
		hdc, _, _ := pBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		defer pEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		o.mu.Lock()
		dib, dw, dh := o.dib, o.dw, o.dh
		o.mu.Unlock()
		if len(dib) == 0 || dw == 0 || dh == 0 {
			brush, _, _ := pGetStockObject.Call(4) // BLACK_BRUSH
			rc := struct{ L, T, R, B int32 }{0, 0, ovW, ovH}
			pFillRect.Call(hdc, uintptr(unsafe.Pointer(&rc)), brush)
			return 0
		}
		bi := bitmapInfo{bmiHeader: bitmapInfoHeader{
			biSize:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
			biWidth:       int32(dw),
			biHeight:      int32(-dh), // 负 = 自上而下
			biPlanes:      1,
			biBitCount:    32,
			biCompression: biRGB,
		}}
		// 网页已按窗口物理像素 1:1 出图 → 直接拷贝(COLORONCOLOR);
		// 尺寸不一致(旧网页缓存/特殊 DPI)才用 HALFTONE 高质量缩放兜底。
		if dw == int(ovW) && dh == int(ovH) {
			pSetStretchBltMode.Call(hdc, 3) // COLORONCOLOR
		} else {
			pSetStretchBltMode.Call(hdc, 4) // HALFTONE
			pSetBrushOrgEx.Call(hdc, 0, 0, 0)
		}
		pStretchDIBits.Call(hdc, 0, 0, uintptr(ovW), uintptr(ovH), 0, 0, uintptr(dw), uintptr(dh),
			uintptr(unsafe.Pointer(&dib[0])), uintptr(unsafe.Pointer(&bi)), 0, 0x00CC0020) // SRCCOPY
		return 0
	}
	r, _, _ := pDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
}

// currentOverlayMs 给主窗口输入框显示当前间隔。
func currentOverlayMs() int {
	if ovWnd != nil && ovWnd.srv != nil {
		return ovWnd.srv.OverlayInterval()
	}
	return 200
}

// setOverlayInterval 由主窗口「应用」按钮调用:改 server 配置并通知悬浮窗重置定时器,
// web 端下次拉 /api/overlay/status 或 show 就会用新值节流推帧。
func setOverlayInterval(ms int) int {
	if ms < 50 {
		ms = 50
	}
	if ms > 2000 {
		ms = 2000
	}
	if ovWnd != nil && ovWnd.srv != nil {
		ovWnd.srv.SetOverlayInterval(ms)
		ovPost(wmAppInterval)
	}
	return ms
}

// applyOverlayCorner 给悬浮窗设置圆角(Windows 的 SetWindowRgn,圆角外完全透明且不接收/不显示内容)。
func applyOverlayCorner(h uintptr) {
	r := overlayCorner.Load()
	if r < 0 {
		r = 0
	}
	// 上限按窗口短边算:圆角半径超过短边一半就是完整圆/胶囊,再大没有意义。
	// 之前这里还有一处硬编码 80,导致输入框改成 400 也不生效(用户反馈)。
	maxR := ovW
	if ovH < maxR {
		maxR = ovH
	}
	maxR /= 2
	if maxR < 1 {
		maxR = 1
	}
	if r > maxR {
		r = maxR
	}
	if r == 0 {
		pSetWindowRgn.Call(h, 0, 1)
		return
	}
	// CreateRoundRectRgn 的宽高是椭圆直径,半径 r 对应 2r。
	hrgn, _, _ := pCreateRoundRectRgn.Call(0, 0, uintptr(ovW+1), uintptr(ovH+1), uintptr(r*2), uintptr(r*2))
	if hrgn != 0 {
		pSetWindowRgn.Call(h, hrgn, 1)
	}
}

func currentOverlayCorner() int { return int(overlayCorner.Load()) }

func setOverlayCorner(px int) int {
	if px < 0 {
		px = 0
	}
	// 上限 400:窗口宽度常见 300~340,拉到短边一半以上即呈圆形/胶囊。
	if px > 400 {
		px = 400
	}
	overlayCorner.Store(int32(px))
	ovPost(wmAppCorner)
	return px
}

func currentOverlayWidth() int  { return int(overlaySizeW.Load()) }
func currentOverlayHeight() int { return int(overlaySizeH.Load()) }

func currentOverlayZoom() int {
	if ovWnd != nil && ovWnd.srv != nil {
		return ovWnd.srv.OverlayZoom()
	}
	return 400
}

// setOverlaySize 由主窗口「应用」按钮调用:记住宽高并通知悬浮窗改尺寸。
func setOverlaySize(w, h int) (int, int) {
	if w < 120 {
		w = 120
	}
	if w > 1600 {
		w = 1600
	}
	if h < 120 {
		h = 120
	}
	if h > 1600 {
		h = 1600
	}
	overlaySizeW.Store(int32(w))
	overlaySizeH.Store(int32(h))
	if ovWnd != nil {
		ovWnd.mu.Lock()
		hw := ovWnd.hwnd
		ovWnd.mu.Unlock()
		if hw != 0 {
			pPostMessageW.Call(hw, wmAppSize, uintptr(w), uintptr(h))
		}
	}
	return w, h
}

// setOverlayZoom 由主窗口调用:改小窗内地图缩放百分比。
func setOverlayZoom(z int) int {
	if z < 50 {
		z = 50
	}
	if z > 10000 {
		z = 10000
	}
	overlayZoom.Store(int32(z))
	if ovWnd != nil && ovWnd.srv != nil {
		ovWnd.srv.SetOverlayZoom(z)
	}
	return z
}

// applyOverlayOpacity 应用小窗不透明度(10~100%)。
func applyOverlayOpacity(h uintptr) {
	v := overlayOpacity.Load()
	if v < 10 {
		v = 10
	}
	if v > 100 {
		v = 100
	}
	pSetLayeredWindowAttributes.Call(h, 0, uintptr(v*255/100), lwaAlpha)
}

func currentOverlayOpacity() int { return int(overlayOpacity.Load()) }

func setOverlayOpacity(v int) int {
	if v < 10 {
		v = 10
	}
	if v > 100 {
		v = 100
	}
	overlayOpacity.Store(int32(v))
	if ovWnd != nil {
		ovWnd.mu.Lock()
		hw := ovWnd.hwnd
		ovWnd.mu.Unlock()
		if hw != 0 {
			pPostMessageW.Call(hw, wmAppOpacity, 0, 0)
		}
	}
	return v
}

// applyOverlayMove 按 overlayMove 切换鼠标穿透状态(在窗口线程调用)。
func applyOverlayMove(hwnd uintptr) {
	// 由主窗口「移动小窗/锁定小窗」开关控制(exe 里的功能开关):
	//   move=true  → 去掉鼠标穿透,可拖动(但不抢焦点,点它不会激活窗口)
	//   move=false → 恢复鼠标穿透,点击落到游戏上(默认,不挡操作)
	move := overlayMove.Load()
	ex, _, _ := pGetWindowLongPtrW.Call(hwnd, uintptr(gwlExStyle))
	nw := (ex | wsExLayered | wsExTopMost | wsExToolWin | wsExNoAct)
	if move {
		nw &^= wsExTransp // 收鼠标才能拖/点击
	} else {
		nw |= wsExTransp // 穿透,不挡游戏点击
	}
	pSetWindowLongPtrW.Call(hwnd, uintptr(gwlExStyle), nw)
	pSetWindowPos.Call(hwnd, hwndTopmost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpFrameChanged|swpNoActivate)
}

// toggleOverlayMove 由主窗口「移动/锁定小窗」按钮调用,返回切换后的状态。
func toggleOverlayMove() bool {
	v := !overlayMove.Load()
	overlayMove.Store(v)
	ovPost(wmAppMove)
	return v
}

// toggleOverlayFromGUI 由 exe 主窗口「原生小窗」按钮调用,返回切换后是否开启。
func toggleOverlayFromGUI() bool {
	if ovWnd == nil || ovWnd.srv == nil {
		return false
	}
	if ovWnd.srv.OverlayOn() {
		ovWnd.srv.HideOverlay()
		return false
	}
	ovWnd.srv.ShowOverlay()
	return true
}

// syncWindows 是**两个悬浮窗唯一的显示判定点**(画中画 + 信息窗)。
//
// 合并成一个函数的原因:之前两个窗口各自在定时器里判自己的显示条件,于是
// 「点开画中画时信息窗先冒出来、关掉时画中画先消失」这类不同步现象 —— 用户
// 明确要求两者行为一致。现在由这里一次算好,两边同时应用。
//
// 规则(同一套):
//
//	移动模式(overlayMove=true): 两个窗口都显示(可拖/切屏不隐藏)
//	普通模式:                    仅当「游戏在前台」时显示
//	信息窗额外条件:              必须在战斗中且有敌方数据
func syncWindows(o *overlayWin) {
	if o == nil || o.srv == nil {
		return
	}
	// 前台是「游戏**或本程序自己**」都算可见:否则全屏游戏时切到 exe 调设置,
	// 两个悬浮窗会立刻消失,根本没法边看边调(用户反馈)。
	gameFore := foreIsGameOrSelf()

	// —— 画中画 ——
	// 只在用户「开启画中画」(o.visible)时才谈显隐。
	// **「移动窗口」只决定能不能拖,不再影响切屏隐藏**(用户反馈:移动状态下
	// 切屏还显示两个窗口是错的)。
	o.mu.Lock()
	vis := o.visible
	o.mu.Unlock()
	if !vis {
		if o.hiddenByFocus {
			o.hiddenByFocus = false
		}
	} else if !gameFore {
		if !o.hiddenByFocus {
			o.hiddenByFocus = true
			pShowWindow.Call(o.hwnd, swHide)
		}
	} else if o.hiddenByFocus {
		o.hiddenByFocus = false
		pShowWindow.Call(o.hwnd, swShowNoAct)
	}

	// —— 信息窗 ——
	// 与画中画同一条规则(只看游戏是否前台)+「必须在战斗中」。
	d := o.srv.DragonSnapshot()
	inBattle := o.srv.AnyInBattle()
	canShow := d != nil && len(d.Pets) > 0 && inBattle && gameFore
	dragonWantShow = canShow
	if dragonWnd != nil && dragonWnd.hwnd != 0 {
		if !canShow {
			if dragonShown {
				dragonShown = false
				pShowWindow.Call(dragonWnd.hwnd, swHide)
			}
		} else {
			// 显示前**先按内容定尺寸 + 设圆角**。这两步原来在 dragonRefresh 里,
			// 但那个函数后来没人调用了 → 圆角与自适应宽度全失效(用户反馈)。
			resizeDragon(d)
			if !dragonShown {
				dragonShown = true
				pShowWindow.Call(dragonWnd.hwnd, swShowNoAct)
				pInvalidateRect.Call(dragonWnd.hwnd, 0, 0)
			} else if dgSigChanged(d) {
				// 内容变了(打了新精灵/换了敌人)才重绘 —— 信息不实时变化,不必轮询。
				pInvalidateRect.Call(dragonWnd.hwnd, 0, 0)
			}
		}
	}
}

// resizeDragon 按内容设置信息窗的宽高与圆角(自适应宽度 + 整窗圆角)。
// 只在尺寸真的变了才 SetWindowPos/SetWindowRgn,避免每次调用都重排。
func resizeDragon(d *server.DragonPayload) {
	if dragonWnd == nil || dragonWnd.hwnd == 0 || d == nil {
		return
	}
	h := int32(dgCardH*len(d.Pets) + dgPad)
	if h < dgCardH {
		h = dgCardH
	}
	w := dragonContentW(d)
	if h == dragonLastH && w == dragonLastW {
		return
	}
	dragonLastH, dragonLastW = h, w
	pSetWindowPos.Call(dragonWnd.hwnd, 0, 0, 0, uintptr(w), uintptr(h), swpNoMove|swpNoZOrder|swpNoActivate)
	if hr, _, _ := pCreateRoundRectRgn.Call(0, 0, uintptr(w+1), uintptr(h+1), 22, 22); hr != 0 {
		pSetWindowRgn.Call(dragonWnd.hwnd, hr, 1)
	}
}

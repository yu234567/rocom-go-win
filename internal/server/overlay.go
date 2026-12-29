package server

import (
	"crypto/rand"
	"encoding/json"
	"encoding/hex"
	"io"
	"log"
	"net/http"
	"sync"
)

// overlayFrameToken:只接受带这个令牌的推帧请求。旧版页面(比如 exe 更新前一直没刷新
// 的标签页)不会带它,即使它还在后台轮询到 on=true,也塞不进黑帧/旧尺寸帧。
var overlayFrameToken = func() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}()

// 原生悬浮窗(点击穿透 + 置顶 + 不抢焦点)的数据桥:
//
// 地图渲染在浏览器里(复用 pipDraw 的离屏 canvas),浏览器把每帧 PNG POST 到
// /api/overlay/frame;exe 里的原生窗口(见 cmd/rocom-go/overlay_windows.go)
// 定时轮询「帧序号」有变化就重画。这样地图绘制逻辑只有一份,原生窗口不碰任何
// 地图/数据解析代码 —— 而且带 WS_EX_TRANSPARENT,鼠标事件全部穿透给游戏,
// 不会像浏览器 PiP 那样在游戏光标锁定位置冒出系统光标。
//
// 所有状态挂在 Server 上(带锁),show/hide 通过钩子回调 exe 的窗口线程。
type overlayState struct {
	mu    sync.Mutex
	frame []byte
	// seq:每接受一帧 +1(单调递增)。exe 只在 seq 变化时重画,天然只画最新帧。
	seq uint64
	on  bool
	// intervalMs:悬浮窗刷新间隔(毫秒);0=用默认 200。exe 窗口可调(适配不同机型性能)。
	intervalMs int
	// pxW/pxH:原生悬浮窗的物理像素尺寸(由 exe 上报;网页按它 1:1 出图,避免二次缩放发糊)。
	pxW, pxH int
	// zoom:悬浮窗内地图显示大小(百分比,100=与主地图 1:1;由 exe 输入框可调)。
	zoom int
	show       func()
	hide       func()
	// frameHook:收到新帧时调用(exe 端注册 → PostMessage 唤醒窗口立刻重画),
	// 不等 exe 的 WM_TIMER 轮询 —— 之前浏览器每 ms 发一帧、exe 每 ms 轮询一次,
	// 两个时钟互相错开 → 平均多等 1.5×ms、最坏 2×ms(用户问「为什么小窗延迟比主地图高」)。
	frameHook func()
}

// SetOverlayHooks 由 exe 主程序注册悬浮窗的显示/隐藏钩子(非 Windows 传 nil)。
func (s *Server) SetOverlayHooks(show, hide func()) {
	s.overlay.mu.Lock()
	s.overlay.show, s.overlay.hide = show, hide
	s.overlay.mu.Unlock()
}

// SetOverlayFrameHook 注册「新帧到达」回调(exe 端用来 PostMessage 立刻重画)。
func (s *Server) SetOverlayFrameHook(fn func()) {
	s.overlay.mu.Lock()
	s.overlay.frameHook = fn
	s.overlay.mu.Unlock()
}

// OverlayFrame 返回最新一帧 PNG 与序号(序号变了才需要重画)。
func (s *Server) OverlayFrame() ([]byte, uint64) {
	s.overlay.mu.Lock()
	defer s.overlay.mu.Unlock()
	return s.overlay.frame, s.overlay.seq
}

// OverlayOn 报告悬浮窗当前是否开启(web 端据此决定是否持续推帧)。
func (s *Server) OverlayOn() bool {
	s.overlay.mu.Lock()
	defer s.overlay.mu.Unlock()
	return s.overlay.on
}

// SetOverlaySize 记录原生悬浮窗的物理像素尺寸(由 exe 窗口按 DPI 算好后上报)。
func (s *Server) SetOverlaySize(w, h int) {
	if w <= 0 || h <= 0 {
		return
	}
	s.overlay.mu.Lock()
	s.overlay.pxW, s.overlay.pxH = w, h
	s.overlay.mu.Unlock()
	s.broadcastOverlay()
}

// OverlayPx 返回悬浮窗物理像素尺寸;未知时返回 0,0。
func (s *Server) OverlayPx() (int, int) {
	s.overlay.mu.Lock()
	defer s.overlay.mu.Unlock()
	return s.overlay.pxW, s.overlay.pxH
}

// SetOverlayZoom 设置悬浮窗内地图缩放(百分比,50~10000)。由 exe 主窗口调用。
func (s *Server) SetOverlayZoom(z int) {
	if z < 50 {
		z = 50
	}
	if z > 10000 {
		z = 10000
	}
	s.overlay.mu.Lock()
	s.overlay.zoom = z
	s.overlay.mu.Unlock()
	s.broadcastOverlay()
}

// OverlayZoom 返回地图缩放百分比,未设置时 400(默认给大一点,开箱不觉得小)。
func (s *Server) OverlayZoom() int {
	s.overlay.mu.Lock()
	z := s.overlay.zoom
	s.overlay.mu.Unlock()
	if z <= 0 {
		return 400
	}
	return z
}

// ShowOverlay 打开悬浮窗(exe 主窗口按钮与 web 接口共用)。
func (s *Server) ShowOverlay() {
	s.overlay.mu.Lock()
	s.overlay.on = true
	fn := s.overlay.show
	s.overlay.mu.Unlock()
	log.Printf("原生悬浮窗显示")
	if fn != nil {
		fn()
	}
	s.broadcastOverlay()
}

// HideOverlay 关闭悬浮窗并清掉上一帧。
func (s *Server) HideOverlay() {
	s.overlay.mu.Lock()
	s.overlay.on = false
	s.overlay.frame = nil
	s.overlay.seq++ // 让 exe 感知「画面已清空」
	fn := s.overlay.hide
	s.overlay.mu.Unlock()
	log.Printf("原生悬浮窗隐藏")
	if fn != nil {
		fn()
	}
	s.broadcastOverlay()
}

func (s *Server) handleOverlayShow(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Overlay-Token") != overlayFrameToken {
		http.Error(w, "stale page", http.StatusForbidden)
		return
	}
	s.ShowOverlay()
	pw, ph := s.OverlayPx()
	writeJSON(w, map[string]any{"ok": true, "ms": s.OverlayInterval(), "pxW": pw, "pxH": ph, "zoom": s.OverlayZoom(), "token": overlayFrameToken})
}

// SetOverlayInterval 设置悬浮窗刷新间隔(ms,50~2000)。由 exe 主窗口的输入框调用。
func (s *Server) SetOverlayInterval(ms int) {
	if ms < 50 {
		ms = 50
	}
	if ms > 2000 {
		ms = 2000
	}
	s.overlay.mu.Lock()
	s.overlay.intervalMs = ms
	s.overlay.mu.Unlock()
	s.broadcastOverlay()
}

// OverlayInterval 返回当前悬浮窗刷新间隔(ms),0/未设置时返回默认 200。
func (s *Server) OverlayInterval() int {
	s.overlay.mu.Lock()
	ms := s.overlay.intervalMs
	s.overlay.mu.Unlock()
	if ms <= 0 {
		return 200
	}
	return ms
}

func (s *Server) handleOverlayHide(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Overlay-Token") != overlayFrameToken {
		http.Error(w, "stale page", http.StatusForbidden)
		return
	}
	s.HideOverlay()
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleOverlayFrame(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Overlay-Token") != overlayFrameToken {
		http.Error(w, "stale page", http.StatusForbidden)
		return
	}
	// 512x512 的 PNG 一般几十 KB,上限 8MB 足够且防内存被灌爆。
	b, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil || len(b) == 0 {
		http.Error(w, "empty frame", http.StatusBadRequest)
		return
	}
	// 串行化写帧:同一时刻只处理一帧,HTTP/1.1 的并发 POST 不会再乱序落库。
	// (早先试过让浏览器带 X-Overlay-Seq 来丢旧帧,但页面刷新后序号从 1 重数,
	//  服务端记着的旧值会把新页面的帧全判成 stale → 小窗永久不更新;已废弃。)
	s.overlay.mu.Lock()
	s.overlay.frame = b
	s.overlay.seq++ // 单调递增:exe 只按「seq 变了才重画」,天然只画最新一帧
	fh := s.overlay.frameHook
	s.overlay.mu.Unlock()
	// 新帧到了立刻叫 exe 重画(不要等 WM_TIMER 轮询 —— 两个 ms 时钟互相错开
	// 会白白多等 1.5×ms)。回调在锁外调用。
	if fh != nil {
		fh()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}

func (s *Server) handleOverlayStatus(w http.ResponseWriter, r *http.Request) {
	s.overlay.mu.Lock()
	on := s.overlay.on
	ms := s.overlay.intervalMs
	s.overlay.mu.Unlock()
	if ms <= 0 {
		ms = 200
	}
	pw, ph := s.OverlayPx()
	writeJSON(w, map[string]any{"on": on, "ms": ms, "pxW": pw, "pxH": ph, "zoom": s.OverlayZoom(), "token": overlayFrameToken})
}

func (s *Server) overlayPayload() map[string]any {
	s.overlay.mu.Lock()
	on := s.overlay.on
	ms := s.overlay.intervalMs
	if ms <= 0 {
		ms = 200
	}
	pw, ph := s.overlay.pxW, s.overlay.pxH
	z := s.overlay.zoom
	if z <= 0 {
		z = 400
	}
	s.overlay.mu.Unlock()
	return map[string]any{"on": on, "ms": ms, "pxW": pw, "pxH": ph, "zoom": z, "token": overlayFrameToken}
}

// broadcastOverlay 通过已有 SSE 连接立刻推给网页(设置变更不用等轮询)。
// 背景标签页的 setInterval 会被浏览器节流到分钟级,不推事件的话改缩放/尺寸会「像没生效」。
func (s *Server) broadcastOverlay() {
	if s.hub != nil {
		s.hub.Broadcast("overlay", "", s.overlayPayload())
	}
}

import { useState, useEffect, useRef, useCallback } from 'react'
import { renderToCanvas, readPalette } from './pipDraw'
import { frameSig, markerScale } from './pipGeom'
import { subscribe } from '../../api'

// —— 画中画(PiP)生命周期 ——
// 把地图实时画到一张离屏 canvas,经 captureStream → video → requestPictureInPicture
// 投成系统悬浮窗。开启后可以切到本站其它页面、切出浏览器,小窗照常更新。
//
// 三个容易踩的坑,都在下面正面处理了:
//  1. **不能用 requestAnimationFrame 驱动**:页面切后台/最小化时 RAF 被浏览器暂停,
//     小窗会当场冻死——这正是「开 PiP 就是为了切出去」的场景。故用 setInterval,
//     后台被节流到 ~1s 时小窗降频但仍在更新。
//  2. **必须手动推帧**:captureStream(0) 取手动模式,画完调 track.requestFrame()。
//     自动模式会强制按固定帧率重绘,玩家站着不动时也白烧 CPU。
//  3. **requestPictureInPicture 必须在用户手势内调用**:放在 effect 或 setTimeout 里
//     会被浏览器直接拒绝。

// 画布尺寸:系统悬浮窗实际显示通常不到 300px,512 已经留出余量;再大只是徒增
// 底图缩放采样的开销(每帧一次 drawImage 是这个链条上的主要成本)。
const SIZE = 512
// PIP_ZOOM_KEY:小窗独立缩放倍率的存储键。
const PIP_ZOOM_KEY = 'map.pipZoom.v1'
// 小窗缩放范围与默认值。原来上限只有 4 倍、默认 1 倍 —— 用户实测「默认太小、
// 放大几下就到顶」。上限放到 20 倍足够看清一条街,默认 2.5 倍让刚打开就能看清周边。
const PIP_ZOOM_MIN = 1
const PIP_ZOOM_MAX = 100
// 默认缩放按用户当前在用的值(2026-12-19 定,原 2.5 太远)。
const PIP_ZOOM_DEFAULT = 11.94
// 帧间隔:移动中 100ms(10fps),静止 500ms(2fps)。
const TICK_MOVING = 100
const TICK_IDLE = 500
// 静止判定:连续 N 帧签名没变就降到慢速档。取 20 帧 ≈ 2 秒,避免玩家短暂停止时
// 频繁在两档之间来回切(切档本身要重建 interval)。
const IDLE_FRAMES = 20

// 能力检测:三个条件缺一不可。iOS Safari 对 canvas.captureStream 支持有限,
// 桌面 Chrome / 安卓 Chrome 可用;不支持时按钮置灰并给出原因(见 MapViz)。
function detect() {
  if (typeof document === 'undefined') return { ok: false, why: '当前环境不支持' }
  if (!document.pictureInPictureEnabled) return { ok: false, why: '浏览器不支持画中画' }
  if (typeof HTMLCanvasElement === 'undefined'
    || typeof HTMLCanvasElement.prototype.captureStream !== 'function') {
    return { ok: false, why: '浏览器不支持 canvas 推流(captureStream)' }
  }
  const v = document.createElement('video')
  if (typeof v.requestPictureInPicture !== 'function') {
    return { ok: false, why: '浏览器不支持请求画中画' }
  }
  return { ok: true, why: '' }
}

// buildSnap 从引擎读一份本帧的绘制快照。全部读 ref/当前值,不触发重渲染。
// 引擎对象每次渲染都是新字面量,故必须读**最新的 engineRef.current**,
// 否则闭包里永远是首帧那份引擎、图层数据永不更新。
//
// 视野策略:**缩放跟随主地图,中心恒为玩家**。
//   - zoom 直接取主地图的 view.zoom(stRef),主地图放大/缩小小窗同步;
//   - 中心只跟玩家走,不跟主地图的 focus —— 小窗不可交互,若跟着主地图的拖动跑,
//     你在主地图查看别处时小窗就飘走了,而开小窗通常就是为了盯自己周围(抓稀有宠)。
function buildSnap(engine, palette, icons, zoomMul, overlayW) {
  const pos = engine.pos
  const paint = engine.paint
  const grid = paint?.gridRef?.current || { w: 0, h: 0 }
  const player = engine.frameStateRef.current // { u, v, heading }
  // 原始位置(pos):玩家静止时主图 RAF 会停,frameStateRef 随之冻结,小窗就「定住」。
  // 把原始位置也放进快照并参与签名 —— 只要服务器还在推位置,小窗就会重画
  // (用户实测「只有 Ctrl+R 才更新」正是平滑位置停更导致的)。
  const raw = engine.pos
  const hasMap = engine.hasMap && pos && pos.img
  // 主地图视图状态:{ zoom, follow, vp }。vp 未必测到(首帧),取 0 时 markerScale 回退 1。
  const st = engine.stRef?.current || {}
  const vpShort = Math.min(st.vp?.w || 0, st.vp?.h || 0)
  // 原生小窗:渲染画布固定 512,输出时再缩到悬浮窗物理像素宽度。要让小窗里的
  // 标记看起来和网页一样大(而不是跟着主地图视口一起缩小),这里按 512/小窗宽度
  // 反向补偿;512 之外的小窗布局/尺寸调整都自动适配。
  const markerScaleForOverlay = overlayW > 0
    ? Math.max(0.5, Math.min(4, SIZE / overlayW))
    : markerScale(vpShort, SIZE)

  const snap = {
    w: SIZE, h: SIZE,
    // 主地图缩放 × 小窗自己的倍率(见 pipZoom)。
    // 画中画**完全独立**缩放:只用小窗自己的倍率,不再乘主地图的 zoom。
    // 主地图还在右边随时能看,小窗跟它一起缩放反而互相干扰(用户要求解耦)。
    zoom: zoomMul || 1,
    // 标记缩放:让小窗与主地图的像素密度对齐(推导见 pipGeom 的 markerScale)。
    scale: markerScaleForOverlay,
    // 焦点:优先玩家当前位置(PiP 常跟随玩家);没有位置数据时退回地图中心。
    // 用原始位置 raw 兜底:frameStateRef 在 RAF 停止时是旧值,raw 才是最新的。
    focus: player ? { u: player.u, v: player.v } : (raw ? { u: raw.u, v: raw.v } : { u: 0.5, v: 0.5 }),
    // rawPos 参与签名(见 frameSig 的说明),保证静止时小窗也会跟着位置变化重画。
    rawPos: raw ? `${Math.round((raw.u || 0) * 1000)},${Math.round((raw.v || 0) * 1000)}` : '',
    palette, icons,
    sceneImg: hasMap ? pos.img : '',
    layerImg: pos && pos.layer ? pos.layer.img : '',
    layerRect: pos && pos.layer ? pos.layer : null,
    pois: engine.pois ? engine.pois.marks : null,
    // 实时采集物:画中画里也要有(原先漏了,切到小窗后看不到身边的采集物)。
    gathers: engine.gathers ? engine.gathers.marks : null,
    // 实时采集物图标尺寸(px):跟随主地图的「图标大小」设置,两边观感一致。
    gatherIconPx: engine.gathers ? engine.gathers.iconPx : 30,
    // 稀有精灵图标尺寸(px):跟随侧栏「稀有图标大小」(与主地图 --rare-size 同源)。
    rareIconPx: engine.wilds ? engine.wilds.rarePx : 32,
    // 采集物候选点（gather:）自己的图标尺寸，跟随主地图「采集物 › 图标大小」。
    poiGatherPx: engine.pois ? engine.pois.gatherPx : 26,
    // 已采集点位的不透明度(0~1):跟随主地图侧栏的同一设置,两边观感一致。
    collectedOpacity: engine.pois ? (engine.pois.collectedOpacity ?? 50) / 100 : 0.5,
    wilds: engine.wilds ? engine.wilds.marks : null,
    nests: engine.home ? engine.home.marks : null,
    routes: engine.routes ? engine.routes.marks : null,
    paint: paint && paint.on && paint.ready
      ? { on: true, bits: paint.bitsRef.current, gw: grid.w, gh: grid.h, edge: paint.edge, ver: paint.ver }
      : { on: false },
    player: hasMap ? player : null,
    nomap: pos ? { name: pos.sceneName, x: pos.x, y: pos.y, z: pos.z } : null,
  }
  // 参与签名的标记数组:引用不变即视为内容未变(它们都是 useMemo 产物)。
  snap.sigMarks = [snap.pois, snap.gathers, snap.wilds, snap.nests, snap.routes]
  return snap
}

export function usePip(engine, theme) {
  const [cap] = useState(detect)
  const [active, setActive] = useState(false)
  // 原生鼠标穿透悬浮窗(见 exe 的 overlay_windows.go):复用自己的离屏 canvas,把帧 POST 给 exe。
  const [overlayActive, setOverlayActive] = useState(false)
  const [overlayMs, setOverlayMs] = useState(200)
  // pipZoom:小窗**独立**的缩放倍率(1 = 与主地图一致)。原先小窗只能跟随主地图,
  // 想让小窗看得更近/更远就得连主地图一起缩放,很别扭 —— 用户要求给一对 +/-。
  // 存 localStorage,重开页面保持上次的观感。
  const [pipZoom, setPipZoom] = useState(() => {
    try {
      const v = parseFloat(localStorage.getItem(PIP_ZOOM_KEY) || String(PIP_ZOOM_DEFAULT))
      return Number.isFinite(v) && v >= PIP_ZOOM_MIN && v <= PIP_ZOOM_MAX ? v : PIP_ZOOM_DEFAULT
    } catch { return 1 }
  })
  const pipZoomRef = useRef(pipZoom)
  pipZoomRef.current = pipZoom
  useEffect(() => {
    try { localStorage.setItem(PIP_ZOOM_KEY, String(pipZoom)) } catch { /* 隐私模式忽略 */ }
  }, [pipZoom])
  const zoomStep = useCallback((f) => {
    setPipZoom((z) => {
      const n = Math.min(PIP_ZOOM_MAX, Math.max(PIP_ZOOM_MIN, z * f))
      return Math.round(n * 100) / 100
    })
  }, [])
  const zoomIn = useCallback(() => zoomStep(1.25), [zoomStep])
  const zoomOut = useCallback(() => zoomStep(1 / 1.25), [zoomStep])

  // 引擎与主题的最新值:绘制循环要在 interval 里读最新的,不能闭包到首帧。
  const engineRef = useRef(engine)
  engineRef.current = engine
  const paletteRef = useRef(null)
  const iconsRef = useRef({})
  // 最新帧快照(供小窗绘制用)
  const snapRef = useRef(null)

  const canvasRef = useRef(null)
  const videoRef = useRef(null)
  const hostNodeRef = useRef(null) // pip-video-host 的 DOM 节点(见 hostRef)
  const streamRef = useRef(null)
  // manualRef:当前流是不是手动推帧模式(见 start 里对 requestFrame 的探测)。
  const manualRef = useRef(true)
  const timerRef = useRef(0)
  const overlayTimerRef = useRef(0) // 原生小窗的自调度渲染定时器(空闲会自动停)
  const sigRef = useRef('')
  const idleRef = useRef(0)
  const [videoEl, setVideoEl] = useState(null)
  const overlayRef = useRef(false)
  const sendingRef = useRef(false)
  const overlayDirtyRef = useRef(false) // 有新画面等待推送
  const overlayLastSendRef = useRef(0)
  const overlayMsRef = useRef(200) // 来自 exe 的可调刷新间隔(ms)
  const overlayPxRef = useRef({ w: 340, h: 340 }) // exe 悬浮窗物理像素尺寸
  const outCanvasRef = useRef(null) // 按悬浮窗尺寸重采样的输出画布(1:1 给 exe,避免二次缩放)
  const overlayZoomRef = useRef(4) // 悬浮窗内地图缩放(exe 可调,百分比/100)
  const overlayTokenRef = useRef('') // 推帧令牌:拒绝旧页面/旧标签页的帧
  const overlayLastChangeRef = useRef(0) // 最近一次画面变化时刻(5 秒静止停循环)
  // 403 重推要用它:fetch 回调是异步的,那时 flushOverlay 闭包可能已过期,
  // 走 ref 拿最新的那个函数(与 engineRef 同一手法)。
  const flushOverlayRef = useRef(null)

  // 主题变化后重读配色:canvas 拿不到 var(),只能读 computed style 后缓存。
  // 配色不进内容签名(它是绘制参数不是内容),故必须手动作废签名——否则换主题后
  // 小窗还是旧配色,直到下一次玩家移动才刷新。
  useEffect(() => {
    paletteRef.current = readPalette()
    sigRef.current = ''
  }, [theme])

  // video 的挂载点:App 根部放一个 <div ref={hostRef}>,video 由这里 appendChild 进去。
  // 为什么不直接渲染 <video> 标签:video 元素必须在 PiP 开启前就存在于 DOM 且准备好,
  // 而 React 渲染时机受 PiP 开关状态影响,会导致首次点击时元素还没挂上、手势白费。
  //
  // 注意顺序:**ref 回调先于 useEffect 执行**,而 video 是在 effect 里创建的。
  // 故挂载只靠 ref 回调是不够的(首次回调时 video 还不存在),两边都要挂一次:
  // ref 回调挂「后建先挂」的情况(effect 已跑过),effect 挂「先建后挂」的首帧。
  const hostRef = useCallback((node) => {
    hostNodeRef.current = node
    if (!node) return
    const v = videoRef.current
    if (v && v.parentNode !== node) node.appendChild(v)
  }, [])

  // 离屏 canvas + video:只建一次,与 PiP 开关无关(video 元素须常驻 DOM 才能
  // 立刻响应手势;用 ref 挂载而非 JSX,避免受 PiP 开关状态影响而反复重建)。
  useEffect(() => {
    const cv = document.createElement('canvas')
    cv.width = SIZE
    cv.height = SIZE
    canvasRef.current = cv
    return () => { canvasRef.current = null }
  }, [])

  // video 元素:由 App 根部的 <div ref={videoHostRef}> 挂载(见 App.jsx)。
  // 用 state 存元素以便渲染到 React 树;muted + playsInline 是自动播放的前提。
  useEffect(() => {
    const v = document.createElement('video')
    v.muted = true
    v.defaultMuted = true
    v.playsInline = true
    v.autoplay = true
    v.className = 'pip-video'
    setVideoEl(v)
    videoRef.current = v
    // 首帧时 hostRef 的回调已经跑过了(那时 video 还不存在),这里补挂。
    if (hostNodeRef.current) hostNodeRef.current.appendChild(v)
    return () => {
      // StrictMode 下 effect 会跑两次,这里必须彻底拆掉,否则残留第二条流。
      stop()
      overlayRef.current = false
      fetch('/api/overlay/hide', {
        method: 'POST',
        headers: { 'X-Overlay-Token': overlayTokenRef.current },
      }).catch(() => {})
      if (streamRef.current) {
        for (const t of streamRef.current.getTracks()) t.stop()
        streamRef.current = null
      }
      v.srcObject = null
      v.remove()
      videoRef.current = null
      setVideoEl(null)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  // 画一帧并手动推流。签名没变则完全跳过(不画、不推帧)。
  const drawFrame = useCallback(() => {
    const cv = canvasRef.current
    const eng = engineRef.current
    if (!cv || !eng) return false
    // ⚠️ 先唤醒主地图的 RAF:玩家站着不动时它会停(省 CPU),此时
    // frameStateRef / stRef 停在上一次的位置上,小窗就会「定住」——
    // 只有 Ctrl+R 重挂组件才恢复(用户实测)。每帧 poke 一次代价极小。
    eng.pokeFrame?.()
    if (!paletteRef.current) paletteRef.current = readPalette()
    const snap = buildSnap(eng, paletteRef.current, iconsRef.current,
      overlayRef.current ? overlayZoomRef.current : pipZoomRef.current,
      overlayRef.current ? overlayPxRef.current.w : 0)
    // 保存最新帧快照:小窗悬停时用它反算「悬停在哪只精灵上」(见 overlay-hover 订阅)。
    snapRef.current = snap
    const sig = frameSig(snap)
    // [临时调试] 暴露 PiP 帧循环状态,便于在控制台核对「为什么不动」。
    if (typeof window !== 'undefined') {
      window.__pipDbg = {
        draws: (window.__pipDbg?.draws || 0) + 1,
        skipped: sig === sigRef.current ? (window.__pipDbg?.skipped || 0) + 1 : 0,
        sig: sig.slice(0, 120),
        rawPos: snap.rawPos,
        player: snap.player,
        zoom: snap.zoom,
        hasRaf: !!eng.rafRef?.current,
      }
    }
    if (sig === sigRef.current) { idleRef.current++; return false }
    sigRef.current = sig
    idleRef.current = 0
    overlayLastChangeRef.current = performance.now()
    const ctx = cv.getContext('2d')
    if (!ctx) return false
    renderToCanvas(ctx, snap)
    if (overlayRef.current) overlayDirtyRef.current = true
    // 手动模式:画完才推这一帧(自动模式由浏览器自己按帧率取,不需要也不能推)。
    if (manualRef.current) {
      const track = streamRef.current && streamRef.current.getVideoTracks()[0]
      if (track && typeof track.requestFrame === 'function') {
        try { track.requestFrame() } catch { /* stream 已停,忽略 */ }
      }
    }
    return true
  }, [])

  // 向 exe 推帧:用 PNG 无损(JPEG 压缩会把地图细线/文字压糊),
  // 且按 exe 给的 ms 节流。drawFrame 只标记「有变化」,这里按节流决定什么时候发,
  // 免得改间隔后把中间帧吞掉导致小窗停在旧画面上。
  const flushOverlay = useCallback(() => {
    if (!overlayRef.current || !overlayDirtyRef.current || sendingRef.current) return
    const now = performance.now()
    // 与循环同节奏:循环已按 overlayMsRef 调用本函数,这里只挡「同一毫秒内重复调用」
    // (位置包 kick 与定时器 step 可能同时触发)。不按整周期节流 —— 否则计时器
    // 早到一点点(47ms<50)就被挡掉、要等下一个 tick,实际间隔翻倍。
    if (now - overlayLastSendRef.current < 8) return
    const cv = canvasRef.current
    if (!cv) return
    // 先在浏览器里高质量重采样到 exe 窗口的物理像素尺寸,Go 端 1:1 贴图;
    // 否则 512→340 由 GDI 缩放,细线/文字会从浏览器 PiP 那种清晰度掉一档。
    const px = overlayPxRef.current
    let out = outCanvasRef.current
    if (!out) {
      out = document.createElement('canvas')
      outCanvasRef.current = out
    }
    if (out.width !== px.w || out.height !== px.h) {
      out.width = px.w
      out.height = px.h
    }
    const octx = out.getContext('2d')
    if (!octx) return
    octx.imageSmoothingEnabled = true
    octx.imageSmoothingQuality = 'high'
    octx.drawImage(cv, 0, 0, px.w, px.h)
    sendingRef.current = true
    overlayDirtyRef.current = false
    overlayLastSendRef.current = now
    out.toBlob((blob) => {
      if (!blob) { sendingRef.current = false; return }
      fetch('/api/overlay/frame', {
        method: 'POST',
        body: blob,
        headers: { 'X-Overlay-Token': overlayTokenRef.current },
      })
        .then((resp) => {
          // 403 = 令牌过期(exe 重启后 token 变了,本页还拿着旧的)。
          // 之前只 catch 网络错误,403 被静默吞掉 → 永远不再推帧 → 小窗黑屏。
          // 拉新 token 后立刻重推一帧(不能等循环:静止 5 秒后循环已停,
          // 光置 dirty=true 永远不会被消费)。
          if (resp.status === 403) {
            fetch('/api/overlay/status').then((r) => r.json())
              .then((d) => {
                if (d && d.token) overlayTokenRef.current = d.token
                overlayDirtyRef.current = true
                overlayLastSendRef.current = 0 // 跳过节流,立刻重推
                // 等 .finally 把 sendingRef 复位后再推(否则会被「发送中」挡住)。
                setTimeout(() => flushOverlayRef.current?.(), 0)
              }).catch(() => { overlayDirtyRef.current = true })
          }
        })
        .catch(() => { overlayDirtyRef.current = true })
        .finally(() => {
          sendingRef.current = false
          // ⚠️ 这里**只**复位 sendingRef,绝不在这里再调 flushOverlay:
          // 上一版在此「发现 dirty 就立刻补发」→ 50ms 下 dirty 几乎恒真 →
          // toBlob 未回来时又被 drawFrame 置 true → 无限补发 → 主线程被 PNG 编码打满
          // → 整页卡死(用户实测「卡死」)。下一轮 step 自然会发,不必抢这一帧。
        })
    }, 'image/png')
  }, [])
  // 让 403 重推路径能拿到最新的 flushOverlay(drawFrame/flushOverlay 都是 [] 依赖,
  // 实际引用稳定,但走 ref 更稳,免得将来加依赖后拿到旧闭包)。
  flushOverlayRef.current = flushOverlay

  // 浏览器原生 PiP 的帧循环(界面已下线,保留代码兼容;原生小窗不再用定时器轮询,
  // 改为位置包/数据变化时按需绘制 —— 玩家不动时完全不渲染)。
  useEffect(() => {
    if (!active) return
    let cur = TICK_MOVING
    const tick = () => {
      drawFrame()
      flushOverlay()
      // 连续多帧内容没变 → 玩家站着不动,降到慢速档;一旦有变化 drawFrame 会清零。
      const want = idleRef.current >= IDLE_FRAMES ? TICK_IDLE : TICK_MOVING
      if (want !== cur) { cur = want; schedule() }
    }
    const schedule = () => {
      clearInterval(timerRef.current)
      timerRef.current = setInterval(tick, cur)
    }
    schedule()
    return () => clearInterval(timerRef.current)
  }, [active, drawFrame, flushOverlay])

  // 原生小窗的渲染循环:移动时按 exe 的 ms 采样(保持平滑,不依赖位置包节奏);
  // 连续多次内容不变后整个循环自动停掉 —— 既不卡顿,静止时也没有定时绘制。
  // 新位置包/图层数据变化会通过 ensureOverlayLoop 把它重新拉起。
  const ensureOverlayLoop = useCallback(() => {
    if (!overlayRef.current || overlayTimerRef.current) return
    // 采样间隔就用用户填的 ms(下限 50,上限 2000 与服务端一致)——
    // 之前 Math.min(TICK_MOVING=100, ms) 把上限卡在 100ms,填 50ms 也白填(用户实测延迟高)。
    const activeMs = Math.max(50, Math.min(2000, overlayMsRef.current || 200))
    const step = () => {
      overlayTimerRef.current = 0
      if (!overlayRef.current) return
      try {
        drawFrame()
        flushOverlay()
      } catch (e) {
        // catch 住但不打印整栈(防止日志刷屏);保证循环不断。
        // 之前任一次 drawFrame 抛异常 → step 后续一行不执行 → 定时器断 → 卡死。
        console.warn?.('[overlay] step 出错', e)
      } finally {
        // 5 秒没有画面变化就停止循环(不再额外降速);静止心跳已被上游过滤,
        // 不会把循环重新拉起。新位置/数据变化会通过 ensureOverlayLoop 恢复。
        if (overlayRef.current && performance.now() - overlayLastChangeRef.current < 5000) {
          overlayTimerRef.current = setTimeout(step, activeMs)
        }
      }
    }
    overlayTimerRef.current = setTimeout(step, activeMs)
  }, [drawFrame, flushOverlay])

  useEffect(() => {
    if (!overlayActive) return
    ensureOverlayLoop()
    return () => {
      if (overlayTimerRef.current) {
        clearTimeout(overlayTimerRef.current)
        overlayTimerRef.current = 0
      }
    }
  }, [overlayActive, ensureOverlayLoop])

  // 数据变化(野生宠/采集物/图层/设置等)时重绘。位置包不走这里(见下面的 onPos)。
  useEffect(() => {
    if (!overlayActive) return
    const changed = drawFrame()
    flushOverlay()
    // 只有画面内容真的变了才拉起循环;引擎对象因其它原因重渲染时不要平白重启。
    if (changed) ensureOverlayLoop()
  }, [engine, overlayActive, drawFrame, flushOverlay, ensureOverlayLoop])

  // 位置包到来时立即画一帧,并确保渲染循环在跑(平滑由循环按固定节奏采样)。
  useEffect(() => {
    if (!overlayActive) return
    const eng = engineRef.current
    if (!eng?.onPos) return
    const kick = (moved) => {
      // 静止心跳(moved=false)不唤醒渲染循环;数据变化走上面的 engine effect。
      if (moved === false) return
      if (!overlayRef.current) return
      drawFrame()
      flushOverlay()
      ensureOverlayLoop()
    }
    const off = eng.onPos(kick)
    return () => { if (off) off() }
  }, [overlayActive, drawFrame, flushOverlay, ensureOverlayLoop])

  // 原生悬浮窗的开关/设置由 exe 主窗口控制:轮询兜底 + SSE 即时推送。
  const applyOverlayState = useCallback((d) => {
    if (!d) return
    // token 变了(通常是 exe 重启后重新生成的):旧页面手里的 token 立即失效。
    // 必须把这一帧重推一次,否则 403 stale page 被静默吞掉 → exe 收不到帧 → 黑屏
    // (2026-12-22 用户反馈「重启 exe 后画中画黑屏」)。
    let tokenChanged = false
    if (d.token && d.token !== overlayTokenRef.current) {
      overlayTokenRef.current = d.token
      tokenChanged = true
    }
    if (d.ms) { overlayMsRef.current = d.ms; setOverlayMs(d.ms) }
    let redraw = false
    if (d.pxW > 0 && d.pxH > 0
      && (overlayPxRef.current.w !== d.pxW || overlayPxRef.current.h !== d.pxH)) {
      overlayPxRef.current = { w: d.pxW, h: d.pxH }
      redraw = true
    }
    if (d.zoom && overlayZoomRef.current !== d.zoom / 100) {
      overlayZoomRef.current = d.zoom / 100
      redraw = true
    }
    if (d.on && !overlayRef.current) {
      overlayRef.current = true
      setOverlayActive(true)
      sigRef.current = ''
      overlayLastSendRef.current = 0
      overlayDirtyRef.current = true
      overlayLastChangeRef.current = performance.now()
      drawFrame()
    } else if (!d.on && overlayRef.current) {
      overlayRef.current = false
      setOverlayActive(false)
    }
    if (d.on && overlayRef.current && (redraw || tokenChanged)) {
      sigRef.current = ''
      overlayDirtyRef.current = true
      const changed = drawFrame()
      flushOverlay() // token 变了即便内容没变也把当前帧重推一次(403 已被上面拦下)
      if (changed) ensureOverlayLoop()
    }
  }, [drawFrame, flushOverlay, ensureOverlayLoop])

  useEffect(() => {
    const sync = () => {
      fetch('/api/overlay/status').then((r) => r.json())
        .then(applyOverlayState).catch(() => {})
    }
    sync()
    const id = setInterval(sync, 1500)
    // SSE 即时事件:exe 改间隔/圆角/宽高/地图大小时立刻重绘,不依赖被节流的定时器。
    const off = subscribe('overlay', (d) => applyOverlayState(d), { onOpen: sync })
    return () => { clearInterval(id); off() }
  }, [applyOverlayState])

  // 退出清理:用户点小窗的 ✕、或切了别的视频进 PiP,都会触发 leavepictureinpicture。
  useEffect(() => {
    const v = videoRef.current
    if (!v) return
    const onLeave = () => { stop() }
    v.addEventListener('leavepictureinpicture', onLeave)
    return () => v.removeEventListener('leavepictureinpicture', onLeave)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [videoEl])

  const stop = useCallback(() => {
    clearInterval(timerRef.current)
    timerRef.current = 0
    setActive(false)
    const v = videoRef.current
    if (v && document.pictureInPictureElement === v) {
      document.exitPictureInPicture().catch(() => {})
    }
  }, [])

  // 开启:**必须**在 click 回调内同步调 requestPictureInPicture,不能 defer。
  const start = useCallback(() => {
    if (!cap.ok) return
    const cv = canvasRef.current
    const v = videoRef.current
    if (!cv || !v) return
    // 先出一帧,免得进 PiP 的第一瞬间是黑的。
    drawFrame()
    if (!streamRef.current) {
      // 优先手动推帧(captureStream(0) + track.requestFrame()):玩家静止时不烧 CPU。
      // ⚠️ 但 requestFrame 不是所有浏览器都实现(实测用户机器上就没有)→ 那种情况下
      // 手动模式会**永远停在第一帧**(小窗定住,只有重开才变)。故先探测,不支持则
      // 退回自动模式(captureStream()),宁可多耗点 CPU 也不能让画面冻住。
      const manual = typeof MediaStreamTrack !== 'undefined'
        && typeof MediaStreamTrack.prototype.requestFrame === 'function'
      streamRef.current = manual ? cv.captureStream(0) : cv.captureStream()
      manualRef.current = manual
      v.srcObject = streamRef.current
    }
    v.play().catch(() => {}) // 自动播放被拒不影响 PiP(悬浮窗会自己播)

    // —— 必须等元数据就绪才能进 PiP,否则浏览器直接拒绝 ——
    // 实测(Chromium):刚把 captureStream 挂到 srcObject 就调 requestPictureInPicture,
    // video.readyState 还是 0,抛 InvalidStateError "Metadata for the video element are
    // not loaded yet" —— 表现为「点了按钮没反应」。
    // 修复:先等 loadedmetadata。用户手势已在本次 click 中消耗,而手势的「粘性」
    // 允许在同步发起的异步回调里继续调该方法,故等一帧是安全的。
    const enter = () => {
      v.requestPictureInPicture().then(() => {
        setActive(true)
      }).catch(() => {
        // 手势过期/被拒:清掉流,下次点击重新建,不残留半开状态。
        if (streamRef.current) {
          for (const t of streamRef.current.getTracks()) t.stop()
          streamRef.current = null
          v.srcObject = null
        }
      })
    }
    if (v.readyState >= 1) enter()
    else v.addEventListener('loadedmetadata', enter, { once: true })
  }, [cap.ok, drawFrame])

  const toggle = useCallback(() => (active ? stop() : start()), [active, start, stop])

  // 图标(异色/炫彩角标)由 App 从 IconsContext 拿到后注入。
  const setIcons = useCallback((icons) => { iconsRef.current = icons || {} }, [])

  // 不再导出 zoom/zoomBy:小窗缩放跟随主地图,小窗不可交互,没有独立缩放的必要
  // (原先那对 ＋/－ 按钮已随此移除)。
  return { cap, active, start, stop, toggle, hostRef, setIcons, pipZoom, zoomIn, zoomOut }
}

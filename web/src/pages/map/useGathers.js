import { useState, useEffect, useMemo, useCallback } from 'react'
import { getGathers, subscribe } from '../../api'
import { useAsyncData } from '../../hooks/useAsyncData'

// —— 实时采集物图层(花/草/菌/矿/果树)——
//
// 只有**一个开关**,没有任何筛选:
//   - 实时层显示玩家周围**所有品种**此刻刷着的实体,不可按品种过滤 ——
//     「这会儿身边有什么」是客观事实,筛选只会让人误以为没有。
//
// 后端见 internal/pipeline/gathers.go。要点:
//   - 采完就消失:实体离开(被采走或走出 AOI)后端当场撤标记,**不留灰点**
//     (与野生宠相反 —— 采集物采完会按刷新规则再刷,留灰点会让人白跑一趟)。
//   - 换场景/传送整份作废:旧实体必然已不在视野,留着就是一屏假标记。
//   - 每次推送都是**全量**(实体进出按 150ms 合并),直接替换即可。

// 空数据的兜底常量:引用稳定,免得每次渲染都造新对象、打穿下游的 useMemo。
const NO_GATHERS = { gathers: [] }
const GATHER_LS_KEY = 'map.gatherLayer'
// 实时采集物图标尺寸(px)。默认 45 = 原 30px 的 150%(用户要求「默认加 50%」);
// 每次 ±2px,范围 16~80。存**像素**而非倍率:倍率步进在 30px 基准下一次跳 7px,手感太粗。
const GATHER_PX_LS_KEY = 'map.gatherIconPx'
export const GATHER_PX_DEFAULT = 45
export const GATHER_PX_STEP = 2
export const GATHER_PX_MIN = 16
export const GATHER_PX_MAX = 80
// 采集物刷新周期:约 22 小时。来源是玩家社区口径(B站「迎接22小时矿草刷新」等),
// 官方没有公开文档 —— 故这是个**估算值**,到点只把点恢复成「未采」,
// 不保证那时候真有货(服务器还会受刷新规则影响)。
export const GATHER_REFRESH_MS = 22 * 60 * 60 * 1000
// 「正在加载周围采集物」提示的保留时长。实测传送后服务器约 2.6 秒才补快照
// (0x0414 snap=true),取 5 秒留够余量;超时仍收掉,不让提示卡住。
const LOADING_MS = 5000

// 默认**开启**:这层只画此刻真有的那几个(个位数到二十来个),不像候选点那样糊屏;
// 而「现在能采什么」正是跑图时最想知道的。用 null 区分「用户没选过」。
const loadOn = () => {
  try {
    const v = localStorage.getItem(GATHER_LS_KEY)
    return v === null ? true : v === '1'
  } catch { return true }
}

// useGathers 管理实时采集物图层:订阅后端推送,按主开关决定画不画。
//
// 品种过滤**不在这里做**:候选点层(usePois)的「采集物」勾选组里取消某品种时,
// useMapEngine 会在拿到 pois.hiddenGatherKinds 后对本 hook 的 marks 再滤一层 ——
// 两层(候选点/实时实体)共用同一份勾选状态,勾哪里哪层就跟着变。
export function useGathers(account) {
  const { data, setData, refresh } = useAsyncData(
    useCallback(() => getGathers(), []),
    { fallback: NO_GATHERS, reloadKey: account },
  )
  // 收紧成 useMemo:`(data || {}).gathers || []` 每次渲染都造一个新数组,
  // 会让下面的 useMemo 依赖**每次都变**,等于缓存全废 —— 实时层每秒推好几次。
  const gathers = useMemo(() => (data || NO_GATHERS).gathers || [], [data])
  const [on, setOn] = useState(loadOn)
  // 图标缩放:默认 1.5(30px→45px),?大小按钮调节,存 localStorage。
  // 图标尺寸**直接按像素**存,不存倍率:用户要的是「点一下 +2px」这种线性步进,
  // 用倍率(每次 ×0.25)在 30px 基准下等于一次跳 7px,手感太粗。
  const [iconPx, setIconPx] = useState(() => {
    try {
      const v = parseInt(localStorage.getItem(GATHER_PX_LS_KEY) || '', 10)
      return Number.isFinite(v) && v >= GATHER_PX_MIN && v <= GATHER_PX_MAX ? v : GATHER_PX_DEFAULT
    } catch { return GATHER_PX_DEFAULT }
  })
  useEffect(() => {
    try { localStorage.setItem(GATHER_PX_LS_KEY, String(iconPx)) } catch { /* 忽略 */ }
  }, [iconPx])
  const growIcon = () => setIconPx((v) => Math.min(GATHER_PX_MAX, v + GATHER_PX_STEP))
  const shrinkIcon = () => setIconPx((v) => Math.max(GATHER_PX_MIN, v - GATHER_PX_STEP))

  useEffect(() => {
    try { localStorage.setItem(GATHER_LS_KEY, on ? '1' : '0') } catch { /* 隐私模式下忽略 */ }
  }, [on])

  // 「刚被重置、还没收到实体」的窗口。
  //
  // 为什么要它:同场景传送时后端会整份作废采集物(resetGathers),而服务器**不发**
  // 周边实体快照(0x014a) —— 实测只有重连/重登走完整进场景流程才发,否则要等玩家
  // 走动跨过 AOI 边界才按增量下发(0x0414 actor_enter)。这段时间地图上空着,
  // 用户无法区分「这里本来就没货」和「数据还没到」。
  //
  // 判据用后端给的 resetAt(不是前端猜哪次变化是传送):刚重置后 LOADING_MS 内、
  // 且当前没有实体时才提示;一旦收到实体立刻收掉。
  const resetAt = (data && data.resetAt) || 0
  const [tick, setTick] = useState(0)
  useEffect(() => {
    if (!resetAt || gathers.length > 0) return
    const id = setTimeout(() => setTick((t) => t + 1), 1000)
    return () => clearTimeout(id)
  }, [resetAt, gathers.length, tick])
  const loading = resetAt > 0 && gathers.length === 0 && Date.now() - resetAt < LOADING_MS

  // 后端每次都推全量列表(实体进出已按窗口合并),整体替换即可;
  // 断线重连期间的增量丢失了,故重连成功时补拉一次全量快照。
  useEffect(() => subscribe('gathers', (d) => setData(d), { onOpen: refresh }), [refresh, setData])

  const toggle = () => setOn((v) => !v)

  // marks 直接透传:品种过滤由 useMapEngine 套 useMemo 做(见文件头注释)。
  // 位置推送不碰它,引用在 gathers 不变时保持稳定(GatherLayer 级别的 memo 才吃得满)。
  const marks = useMemo(() => (on ? gathers : []), [gathers, on])
  // picked 是本场景采到过的刷新点 id(→ POI.R):交给 POI 图层把对应候选点淡化,
  // 这样「全部显示采集物」时能一眼看出哪些已经跑过了(查缺补漏)。
  //
  // ⚠️ 过期判断**只在数据变化时算一次**(useMemo 依赖 data),不挂定时器:
  // 3685 个点要是每秒重算一次会很浪费。采集物约 22 小时刷新(GATHER_REFRESH_MS),
  // 而 gathers 本身每次实体进出都会推新数据,顺带重算就足够了 ——
  // 最多「点了采集之后到下次推送之间」还显示已采,几秒级误差无所谓。
  const picked = useMemo(() => {
    const at = (data && data.pickedAt) || {}
    const ids = (data && data.picked) || []
    const now = Date.now()
    const out = new Set()
    for (const rid of ids) {
      const t = at[rid]
      // 没有时间戳(老数据)时按「已采」处理,保守起见不误报成可采。
      if (!t) { out.add(rid); continue }
      if (now - t * 1000 < GATHER_REFRESH_MS) out.add(rid)
    }
    return out
  }, [data])

  // loading:刚被清空、正在等服务器补快照(见上面 LOADING_MS 的说明)。
  return { marks, on, toggle, total: gathers.length, picked, iconPx, growIcon, shrinkIcon, loading }
}

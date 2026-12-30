import React, { useState, useEffect, useMemo, useCallback, useContext, useRef } from 'react'
import {
  getGatherRuns, startGatherRun, endGatherRun, addGatherRunItem, deleteGatherRun,
  getGathers, getPosition, subscribe,
} from '../../api'
import { AccountContext } from '../../context'
import { useAsyncData, useInterval } from '../../hooks/useAsyncData'
import { confirmDialog } from '../../components/confirm'
import { imgURL } from '../../components/icons'
import { fmtTime } from '../../utils/format'
import { IconTrash, IconRefresh } from '../../components/svg'

// —— 跑图记录(一次「开始记录 → 结束记录」的采集物收集清单)——
//
// 与实时地图的采集物图层(当前视野里此刻有什么)/采集点是否已采(gather_picked)不同:
// 这里记的是**玩家自己的一次跑图**:点「开始记录」→ 一边跑一边采 → 点「结束记录」,
// 这一趟采到的东西就存进库里,可翻历史、看统计。
//
// 数据来源:
//   - 记录本身:后端 gather_run 表(见 internal/store/gather_run.go)
//   - 「正在进行的记录里采到了什么」:必须采到**那一刻**才知道,不能事后补。
//     所以页面在「记录中」时订阅 SSE ``gathers``(实时采集物)并盯着 ``picked``(已采集合):
//     发现某刷新点**从「未采」变成「已采」**时,就从当前实时采集物里找到它的名/图标/坐标,
//     写进这条记录的 item(同点累加)。这样不用等后端管线改事件,记录也能跟着采到的动作走。
//
// 注意:因为「已采」刷新点是持久表(gather_picked),玩家若在看页面之前就已经采过,
// 这些点不会触发「未采→已采」;故页面在开始记录时会把「当前已经 picked 的点」记成基线,
// 只记录之后新变成已采的。

function fmtDur(sec) {
  if (sec == null || sec < 0) return '—'
  const h = Math.floor(sec / 3600)
  const m = Math.floor((sec % 3600) / 60)
  const s = Math.floor(sec % 60)
  if (h > 0) return `${h}小时${m}分`
  if (m > 0) return `${m}分${s}秒`
  return `${s}秒`
}

export default function GatherRuns() {
  const account = useContext(AccountContext)
  // 历史记录列表(含明细)
  const { data, loading, error, refresh, setData } = useAsyncData(
    useCallback(() => getGatherRuns(), []),
    { fallback: { runs: [] }, reloadKey: account },
  )
  const runs = useMemo(() => (data && data.runs) || [], [data])
  const runsRef = useRef(runs)
  runsRef.current = runs

  // 活跃记录(本页面「正在记录」的那一条):存 localStorage,刷新页面不丢。
  const [activeRun, setActiveRunState] = useState(() => {
    try {
      const s = localStorage.getItem('gatherRun.active')
      return s ? JSON.parse(s) : null
    } catch { return null }
  })
  const setActiveRun = useCallback((r) => {
    setActiveRunState(r)
    try {
      if (r) localStorage.setItem('gatherRun.active', JSON.stringify(r))
      else localStorage.removeItem('gatherRun.active')
    } catch { /* 忽略 */ }
  }, [])

  const [msg, setMsg] = useState('')
  const [busy, setBusy] = useState(false)
  // 现在时间(每秒走),给「已记录时长」用
  const [now, setNow] = useState(() => Date.now())
  useInterval(() => setNow(Date.now()), activeRun ? 1000 : 0)

  // 基线:开始记录时已经「已采」的刷新点 —— 它们不是这一趟采的,不该记进来。
  const baselineRef = useRef(new Set())
  // 已写进当前记录里的刷新点(避免重复上报同一刷新点)
  const recordedRef = useRef(new Set())
  // 当前实时采集物:刷新点 id → {n, icon, x, y, z}
  const liveRef = useRef(new Map())

  // 开始记录时,拉一次当前状态当基线(当前已采点 + 此刻活着的采集物)
  const snapBaseline = useCallback(async () => {
    try {
      const p = await getGathers()
      const base = new Set((p && p.picked) || [])
      baselineRef.current = base
      const live = new Map()
      for (const g of (p && p.gathers) || []) live.set(g.r, g)
      liveRef.current = live
    } catch {
      baselineRef.current = new Set()
    }
  }, [])

  const handleStart = useCallback(async () => {
    if (busy || activeRun) return
    setBusy(true)
    setMsg('')
    try {
      await snapBaseline()
      const pos = await getPosition()
      const sceneRes = (pos && pos.sceneResId) || 0
      const res = await startGatherRun({ label: '', sceneRes })
      const run = res.run
      recordedRef.current = new Set()
      setActiveRun(run)
      // 立刻刷新列表,把这条新记录放上去
      refresh()
      setMsg('已开始记录 —— 现在去采吧,采到的会实时记进来')
    } catch (e) {
      setMsg('开始记录失败: ' + e.message)
    } finally {
      setBusy(false)
    }
  }, [busy, activeRun, snapBaseline, refresh, setActiveRun])

  const handleEnd = useCallback(async () => {
    if (busy || !activeRun) return
    setBusy(true)
    setMsg('')
    try {
      const res = await endGatherRun(activeRun.id)
      setActiveRun(null)
      setData((d) => {
        const list = (d && d.runs) || []
        const idx = list.findIndex((x) => x.id === res.run.id)
        if (idx < 0) return { runs: [res.run, ...list] }
        const next = list.slice()
        next[idx] = res.run
        return { runs: next }
      })
      refresh()
      setMsg('已结束记录 —— 本次共采 ' + (res.run.items || []).length + ' 个品种')
    } catch (e) {
      setMsg('结束记录失败: ' + e.message)
    } finally {
      setBusy(false)
    }
  }, [busy, activeRun, setActiveRun, setData, refresh])

  // 记录中:订阅实时采集物,盯「未采→已采」的变化,写进当前记录。
  useEffect(() => {
    if (!activeRun) return
    const unsub = subscribe('gathers', async (d) => {
      if (!d) return
      // 更新实时采集物缓存(用于查名/图标/坐标)
      const live = new Map()
      for (const g of d.gathers || []) live.set(g.r, g)
      liveRef.current = live
      const picked = new Set(d.picked || [])
      const at = d.pickedAt || {}
      // 找新变成「已采」的点(基线之外、本次还没记过的)
      const fresh = []
      for (const rid of picked) {
        if (baselineRef.current.has(rid)) continue
        if (recordedRef.current.has(rid)) continue
        fresh.push(rid)
      }
      if (fresh.length === 0) return
      for (const rid of fresh) {
        recordedRef.current.add(rid)
        const g = liveRef.current.get(rid)
        // 刷新点是否还在实时层里:在就直接拿名/图标/坐标(实体比点位准);
        // 不在(常见:采完实体立刻撤)就只存 rid,名称/图标让列表那头兜底(点位表能查到)。
        const item = g
          ? { rid, name: g.n || '', icon: g.icon || '', x: g.x || 0, y: g.y || 0, z: g.z || 0,
              count: 1, at: at[rid] || Math.floor(Date.now() / 1000) }
          : { rid, count: 1, at: at[rid] || Math.floor(Date.now() / 1000) }
        try {
          const r = await addGatherRunItem(activeRun.id, item)
          if (r && r.run) {
            setData((dd) => {
              const list = (dd && dd.runs) || []
              const idx = list.findIndex((x) => x.id === r.run.id)
              if (idx < 0) return dd
              const next = list.slice()
              next[idx] = r.run
              return { runs: next }
            })
          }
        } catch (e) {
          console.warn('记录采集物失败', rid, e)
        }
      }
    })
    return unsub
  }, [activeRun, setData])

  // 删除一条记录
  const handleDelete = useCallback(async (run) => {
    const ok = await confirmDialog({
      message: `删除这条跑图记录?(${fmtTime(run.startedAt)} 开始)`,
      okText: '删除', danger: true,
    })
    if (!ok) return
    try {
      await deleteGatherRun(run.id)
      setData((d) => ({ runs: ((d && d.runs) || []).filter((x) => x.id !== run.id) }))
      if (activeRun && activeRun.id === run.id) setActiveRun(null)
    } catch (e) {
      setMsg('删除失败: ' + e.message)
    }
  }, [activeRun, setData, setActiveRun])

  // 汇总:本账号累计采过多少品种、总次数、最近一次什么时候
  const summary = useMemo(() => {
    let species = 0, total = 0, last = 0
    for (const r of runs) {
      const its = r.items || []
      species += its.length
      for (const it of its) total += it.count || 0
      if (r.startedAt > last) last = r.startedAt
    }
    return { species, total, last, runs: runs.length }
  }, [runs])

  // 正在记录的实时条目数(用于顶部状态)
  const activeItems = useMemo(() => {
    if (!activeRun) return []
    const r = runs.find((x) => x.id === activeRun.id)
    return (r && r.items) || []
  }, [activeRun, runs])

  const renderItem = (it) => (
    <div key={it.rid} className="gr-run-item">
      {it.icon
        ? <img className="gr-run-item-icon" src={imgURL(it.icon)} alt="" draggable={false} />
        : <span className="gr-run-item-dot" />}
      <div className="gr-run-item-main">
        <span className="gr-run-item-name">{it.name || '采集物'} <em>#{it.rid}</em></span>
        <span className="gr-run-item-sub">
          {it.x || it.y ? `X ${it.x} · Y ${it.y} · Z ${it.z}` : '坐标未记录'}
          {it.count > 1 ? ` · ×${it.count}` : ''}
        </span>
      </div>
    </div>
  )

  return (
    <div className="gather-runs-page">
      <div className="gr-toolbar">
        <div className="gr-toolbar-left">
          <h2>跑图记录</h2>
          <p className="gr-hint">点「开始记录」出去采,采到的采集物会自动记进这一趟;点「结束记录」保存。</p>
        </div>
        <div className="gr-toolbar-right">
          {!activeRun
            ? <button className="btn primary" onClick={handleStart} disabled={busy}>
                {busy ? '正在开始…' : '● 开始记录'}
              </button>
            : <button className="btn danger" onClick={handleEnd} disabled={busy}>
                {busy ? '正在结束…' : '■ 结束记录'}
              </button>}
          <button className="btn" onClick={refresh} title="刷新"><IconRefresh size={14} /></button>
        </div>
      </div>

      {msg && <div className="gr-msg">{msg}</div>}

      {/* 正在记录:状态条 */}
      {activeRun && (
        <div className="gr-active">
          <span className="gr-active-dot" />
          <div className="gr-active-main">
            <b>正在记录</b>
            <span className="gr-active-sub">
              开始于 {fmtTime(activeRun.startedAt)} · 已过 {fmtDur(Math.floor((now - activeRun.startedAt * 1000) / 1000))}
              {activeItems.length > 0 ? ` · 已记录 ${activeItems.length} 个` : ' · 还没采到新的'}
            </span>
          </div>
        </div>
      )}

      {/* 汇总 */}
      <div className="gr-summary">
        <div className="gr-summary-card">
          <span className="gr-summary-num">{summary.runs}</span>
          <span className="gr-summary-label">跑图次数</span>
        </div>
        <div className="gr-summary-card">
          <span className="gr-summary-num">{summary.species}</span>
          <span className="gr-summary-label">累计采到品种(次次合计)</span>
        </div>
        <div className="gr-summary-card">
          <span className="gr-summary-num">{summary.total}</span>
          <span className="gr-summary-label">累计采集次数</span>
        </div>
      </div>

      {error && <div className="gr-error">读取失败: {String(error.message || error)}</div>}
      {loading && runs.length === 0 && <div className="gr-hint">加载中…</div>}

      {/* 历史列表 */}
      {runs.length === 0 && !loading && (
        <div className="gr-empty">还没有跑图记录 —— 点上面的「开始记录」试试。</div>
      )}

      <div className="gr-list">
        {runs.map((run) => {
          const items = run.items || []
          const totalCount = items.reduce((s, it) => s + (it.count || 0), 0)
          const dur = run.endedAt ? run.endedAt - run.startedAt : (Math.floor(Date.now() / 1000) - run.startedAt)
          const isActive = activeRun && activeRun.id === run.id
          return (
            <div key={run.id} className={'gr-run' + (isActive ? ' gr-run-active' : '')}>
              <div className="gr-run-head">
                <div className="gr-run-title">
                  {isActive && <span className="gr-run-badge">记录中</span>}
                  <b>{fmtTime(run.startedAt)}</b>
                  {run.endedAt
                    ? <span className="gr-run-dur">· {fmtDur(dur)}</span>
                    : <span className="gr-run-dur">· 进行中</span>}
                  <span className="gr-run-count">{items.length} 个品种 · {totalCount} 次</span>
                </div>
                <button className="btn danger gr-run-del" onClick={() => handleDelete(run)} title="删除">
                  <IconTrash size={14} />
                </button>
              </div>
              {items.length > 0
                ? <div className="gr-run-items">{items.map(renderItem)}</div>
                : <div className="gr-run-empty">这一趟没有记录到采集物</div>}
            </div>
          )
        })}
      </div>
    </div>
  )
}

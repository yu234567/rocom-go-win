import React, { useCallback, useContext, useMemo, useState } from 'react'
import { getPetBook, getHandbookGlasses } from '../../api'
import { AccountContext } from '../../context'
import { imgURL } from '../../components/icons'
import { GlassChip } from '../../components/badges'
import { Skeleton } from '../../components/Skeleton'
import { IconPaw } from '../../components/svg'
import { useAsyncData } from '../../hooks/useAsyncData'

// PetBook 精灵图鉴:名称表里**全部形态**按图鉴号排成网格。
//
// 与「炫彩图鉴」(HandbookGlasses)的区别:
//   - 炫彩图鉴只列**抓到过炫彩变体**的品种(169 个),回答「我有哪些色卡」;
//   - 本页列**全部图鉴形态**,回答「图鉴收了多少、还差哪些」。
//
// 已收集的格子点亮(彩色头像),没收集的置灰(灰度 + 降透明),点开看该形态
// 收集到的炫彩色卡。收集口径见后端 handlePetBook:图鉴捕捉次数 / 炫彩记录 /
// 当前拥有,三者取并集 —— 所以抓到过又放生的品种照样亮着。
export default function PetBook() {
  const account = useContext(AccountContext)
  const { data, loading, error } = useAsyncData(
    useCallback(async () => await getPetBook(), []),
    { reloadKey: account, fallback: { pets: [], total: 0, collected: 0 } },
  )
  // 炫彩色卡单独拉:点开某只时按 base 查它收集到的色卡(与炫彩图鉴同源)。
  const { data: glassData } = useAsyncData(
    useCallback(async () => (await getHandbookGlasses()).glasses || [], []),
    { reloadKey: account, fallback: [] },
  )
  const [onlyCollected, setOnlyCollected] = useState(false)
  const [openBase, setOpenBase] = useState(null)

  const glassByBase = useMemo(() => {
    const m = new Map()
    for (const g of glassData || []) m.set(g.base, g)
    return m
  }, [glassData])

  const entries = useMemo(() => {
    const list = (data && data.pets) || []
    return onlyCollected ? list.filter((e) => e.collected) : list
  }, [data, onlyCollected])

  const open = openBase != null ? entries.find((e) => e.base === openBase) : null
  const openGlass = open ? glassByBase.get(open.base) : null

  if (loading && !(data && data.pets?.length)) {
    return (
      <div className="pb-page">
        <div className="pb-grid">
          {Array.from({ length: 24 }, (_, i) => <Skeleton key={i} h={96} />)}
        </div>
      </div>
    )
  }
  if (error) return <div className="pb-page"><div className="muted">加载失败:{String(error.message || error)}</div></div>

  const total = data?.total || 0
  const got = data?.collected || 0
  const pct = total ? Math.round((got / total) * 1000) / 10 : 0

  return (
    <div className="pb-page">
      <div className="pb-head">
        <h2 className="pb-title"><IconPaw size={18} /> 精灵图鉴</h2>
        <div className="pb-progress">
          <div className="pb-bar"><i style={{ width: pct + '%' }} /></div>
          <span className="pb-count">{got} / {total} · {pct}%</span>
        </div>
        <label className="pb-toggle">
          <input type="checkbox" checked={onlyCollected} onChange={(e) => setOnlyCollected(e.target.checked)} />
          只看已收集
        </label>
      </div>

      <div className="pb-grid">
        {entries.map((e) => (
          <button
            key={e.base}
            type="button"
            className={'pb-cell' + (e.collected ? ' on' : '')}
            onClick={() => setOpenBase(e.base)}
            title={`${e.name}${e.book ? ' · #' + e.book : ''}${e.collected ? '' : '(未收集)'}`}
          >
            <span className="pb-cell-img">
              {e.head
                ? <img src={imgURL(e.head)} alt={e.name} loading="lazy" />
                : <span className="pb-cell-ph">?</span>}
              {e.glasses > 0 && <span className="pb-cell-badge">{e.glasses}</span>}
            </span>
            <span className="pb-cell-name">{e.name}</span>
            <span className="pb-cell-book">{e.book ? '#' + e.book : ''}</span>
          </button>
        ))}
        {entries.length === 0 && <div className="muted">没有可显示的形态</div>}
      </div>

      {open && (
        <div className="pb-modal-backdrop" onClick={() => setOpenBase(null)}>
          <div className="pb-modal" onClick={(e) => e.stopPropagation()}>
            <button className="pb-modal-x" onClick={() => setOpenBase(null)} aria-label="关闭">×</button>
            <div className="pb-modal-head">
              <span className="pb-modal-img">
                {open.head ? <img src={imgURL(open.head)} alt={open.name} /> : <span className="pb-cell-ph">?</span>}
              </span>
              <div>
                <div className="pb-modal-name">{open.name}</div>
                <div className="pb-modal-sub">
                  {open.book ? `图鉴 #${open.book}` : ''}
                  {open.collected ? '' : ' · 未收集'}
                </div>
                <div className="pb-modal-stats">
                  {open.catches > 0 && <span>图鉴捕捉 {open.catches} 次</span>}
                  {open.glasses > 0 && <span>炫彩 {open.glasses} 种</span>}
                </div>
              </div>
            </div>
            {openGlass && (openGlass.common?.length > 0 || openGlass.hidden?.length > 0) ? (
              <div className="pb-modal-glass">
                <div className="muted">已收集炫彩</div>
                <div className="pb-glass-row">
                  {(openGlass.common || []).map((v) => (
                    <GlassChip key={'c' + v} p={{ glassType: 1, glassValue: v }} />
                  ))}
                  {(openGlass.hidden || []).map((v) => (
                    <GlassChip key={'h' + v} p={{ glassType: 2, glassValue: v }} />
                  ))}
                </div>
              </div>
            ) : (
              <div className="muted pb-modal-empty">
                {open.collected ? '这只还没有收集到炫彩变体' : '尚未收集这只精灵'}
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  )
}

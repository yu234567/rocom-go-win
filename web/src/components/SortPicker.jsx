import React, { useEffect, useRef, useState } from 'react'
import { SORTS } from '../pages/pet-list/filters'
import { IconChevronDown } from './svg'

// SortPicker:多字段排序下拉。
//
// 支持选多个排序字段(优先级按加入顺序),每项可切升/降序。
// 值 shapes: [{ sort: 'level', order: 'desc' }, ...]  (空数组 = 未设,回落到旧单选 sort)
//
// 用户:「这个(排序下拉)实现一下多选看看行不,可以随便也将这个模块弄到自定义卡片里面」
//   → 该组件被「我的精灵」页的排序工具栏与「自定义展示」页共用。
export default function SortPicker({ value, onChange, options, className = '', title = '多选排序' }) {
  const list = Array.isArray(value) ? value : []
  const sorts = options || SORTS   // 允许调用方给自定义的字段清单(如图鉴:图鉴号/名称/阶段)
  const [open, setOpen] = useState(false)
  const rootRef = useRef(null)

  useEffect(() => {
    if (!open) return undefined
    const onDown = (e) => {
      if (rootRef.current && !rootRef.current.contains(e.target)) setOpen(false)
    }
    const onKey = (e) => { if (e.key === 'Escape') setOpen(false) }
    document.addEventListener('mousedown', onDown)
    window.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      window.removeEventListener('keydown', onKey)
    }
  }, [open])

  const has = (k) => list.some((s) => s.sort === k)
  const toggle = (k) => {
    if (has(k)) onChange(list.filter((s) => s.sort !== k))
    else onChange([...list, { sort: k, order: 'asc' }])
  }
  const setOrder = (k, order) => onChange(list.map((s) => (s.sort === k ? { ...s, order } : s)))
  const move = (i, d) => {
    const j = i + d
    if (j < 0 || j >= list.length) return
    const next = [...list]
    ;[next[i], next[j]] = [next[j], next[i]]
    onChange(next)
  }

  const label = list.length === 0
    ? '排序'
    : list.map((s) => (sorts.find((x) => x.key === s.sort)?.label || s.sort) + (s.order === 'desc' ? '↓' : '↑')).join(' ')

  return (
    <div className={'sortpicker' + (open ? ' open' : '') + (className ? ' ' + className : '')} ref={rootRef} title={title}>
      <button type="button" className="dropdown-trigger" onClick={() => setOpen((v) => !v)}
        aria-haspopup="listbox" aria-expanded={open}>
        <span className="dropdown-value">{label}</span>
        <span className="dropdown-caret"><IconChevronDown size={13} /></span>
      </button>
      {open && (
        <ul className="dropdown-menu sortpicker-menu" role="listbox">
          {sorts.map((s) => {
            const cur = list.find((x) => x.sort === s.key)
            const idx = list.findIndex((x) => x.sort === s.key)
            return (
              <li key={s.key} className={'sortpicker-item' + (cur ? ' on' : '')}>
                <label className="sortpicker-row">
                  <input type="checkbox" checked={!!cur} onChange={() => toggle(s.key)} />
                  <span className="sortpicker-name">{s.label}</span>
                </label>
                {cur && (
                  <span className="sortpicker-ctl">
                    <button type="button" className="sortpicker-ob"
                      onClick={() => setOrder(s.key, cur.order === 'asc' ? 'desc' : 'asc')}>
                      {cur.order === 'asc' ? '↑升序' : '↓降序'}
                    </button>
                    <button type="button" className="sortpicker-mv" disabled={idx === 0}
                      onClick={() => move(idx, -1)} title="上移">▲</button>
                    <button type="button" className="sortpicker-mv" disabled={idx === list.length - 1}
                      onClick={() => move(idx, 1)} title="下移">▼</button>
                  </span>
                )}
              </li>
            )
          })}
          {list.length > 0 && (
            <li className="sortpicker-foot">
              <button type="button" className="btn small" onClick={() => onChange([])}>清空排序</button>
            </li>
          )}
        </ul>
      )}
    </div>
  )
}

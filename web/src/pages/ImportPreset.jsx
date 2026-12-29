import React, { useEffect, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { collectPreset } from '../data/presetKeys'

// ImportPreset 页面:web 预设的导入/导出。
//
// 为什么需要这一页:地图页配置存在 localStorage,而 localStorage 只能由页面
// 脚本写 —— exe 是原生进程,读得了文件却改不了浏览器存储。故**导入**链路是:
//
//   exe 拖入 .json → PUT /api/preset/web(暂存)→ 自动开本页
//   → GET /api/preset/web 取走 → 逐键写 localStorage → 提示 → 可回地图页
//
// 取走即清空(后端 takeWebPreset),刷新页面不会重复导入 —— 否则会把用户
// 刚改的设置又覆盖回去。
//
// **导出**则是把当前 localStorage 里属于预设的设置项收集成 JSON 并下载,
// 拿到文件后拖到另一台机器的 exe 窗口即可迁移(导入链路的输入)。
export default function ImportPreset() {
  const navigate = useNavigate()
  const [state, setState] = useState('loading') // loading | empty | done | error
  const [keys, setKeys] = useState([])
  const [err, setErr] = useState('')

  useEffect(() => {
    let alive = true
    fetch('/api/preset/web')
      .then((r) => r.json())
      .then((d) => {
        if (!alive) return
        const preset = d && d.preset
        if (!preset || typeof preset !== 'object') {
          setState('empty')
          return
        }
        const written = []
        try {
          for (const [k, v] of Object.entries(preset)) {
            // localStorage 的值一律按字符串存;对象/数组要序列化(与导出时一致)。
            const str = typeof v === 'string' ? v : JSON.stringify(v)
            localStorage.setItem(k, str)
            written.push(k)
          }
        } catch (e) {
          setErr(String(e))
          setState('error')
          return
        }
        setKeys(written)
        setState('done')
      })
      .catch((e) => {
        if (!alive) return
        setErr(String(e))
        setState('error')
      })
    return () => { alive = false }
  }, [])

  // 导出:把当前预设收集成 JSON 并触发下载。
  const exportPreset = () => {
    try {
      const preset = collectPreset()
      const blob = new Blob([JSON.stringify({ preset }, null, 2)], { type: 'application/json' })
      const url = URL.createObjectURL(blob)
      const a = document.createElement('a')
      a.href = url
      a.download = 'rocom-web-preset.json'
      document.body.appendChild(a)
      a.click()
      a.remove()
      URL.revokeObjectURL(url)
      setState('exported')
    } catch (e) {
      setErr(String(e))
      setState('error')
    }
  }

  // 配色走全站主题令牌(--bg-1 卡片底 / --fg 正文 / --line 描边),跟随 深/亮/图鉴 三套主题。
  // 之前写死 var(--bg-card, #1e2128):--bg-card 从未定义过,任何主题都吃到暗色回退值,
  // 表现为「本页永远一块黑」(用户反馈:深色主题和明亮主题打架)。
  const box = {
    maxWidth: 620, margin: '20px auto', padding: 24, borderRadius: 14,
    background: 'var(--bg-1)', color: 'var(--fg)',
    border: '1px solid var(--line)', lineHeight: 1.7,
  }
  const btn = {
    marginTop: 16, padding: '8px 16px', borderRadius: 10, cursor: 'pointer',
    border: '1px solid var(--line)', background: 'var(--bg-2)',
    color: 'inherit',
  }
  return (
    <div style={box}>
      <h3 style={{ margin: '0 0 12px' }}>web 预设导入 / 导出</h3>
      {state === 'loading' && <p>正在读取预设…</p>}
      {(state === 'empty' || state === 'done' || state === 'exported') && (
        <p className="muted">
          {state === 'exported'
            ? '已导出当前设置。把 JSON 文件拖到目标机器的 exe 窗口即可迁移。'
            : state === 'done'
              ? `已导入 ${keys.length} 项设置,刷新地图页即可生效。`
              : '没有待导入的预设。把导出的 JSON 文件拖到 exe 窗口上(不是拖到浏览器)。'}
        </p>
      )}
      {state === 'done' && (
        <p className="muted" style={{ fontSize: 12, wordBreak: 'break-all' }}>
          {keys.join('、')}
        </p>
      )}
      {state === 'error' && <p style={{ color: 'var(--red, #ff5252)' }}>操作失败:{err}</p>}
      <div style={{ marginTop: 16, display: 'flex', gap: 10, flexWrap: 'wrap' }}>
        <button style={btn} onClick={exportPreset}>导出当前预设(下载 JSON)</button>
        <button style={btn} onClick={() => navigate('/map')}>前往实时地图</button>
      </div>
    </div>
  )
}

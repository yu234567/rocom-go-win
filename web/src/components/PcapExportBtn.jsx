import React, { useEffect, useState } from 'react'

// 顶栏「导出抓包」按钮:运行期把抓到的原始 TCP 8195 包另存为 .pcap(libpcap 格式),
// 存在 exe 同目录 pcap/,停止后可一键下载;也可以再点开始继续录制。
// 状态由后端 /api/pcap/status 给出(是否录制中/已写包数/文件路径)。
export default function PcapExportBtn() {
  const [st, setSt] = useState({ enabled: false, active: false, count: 0, path: '', dir: '' })
  const [busy, setBusy] = useState(false)
  const [tip, setTip] = useState('')

  const load = () => fetch('/api/pcap/status')
    .then((r) => (r.ok ? r.json() : null))
    .then((d) => { if (d) setSt(d) })
    .catch(() => {})

  useEffect(() => {
    load()
    const t = setInterval(load, 2000)
    return () => clearInterval(t)
  }, [])

  const toggle = async () => {
    if (busy || !st.enabled) return
    setBusy(true)
    try {
      const r = await fetch('/api/pcap/toggle', { method: 'POST' })
      const d = await r.json()
      if (!r.ok) throw new Error(d || '操作失败')
      setSt((s) => ({ ...s, active: !!d.active, count: d.count || 0, path: d.path || '' }))
      setTip(d.message || '')
      setTimeout(() => setTip(''), 4000)
    } catch (e) {
      setTip('导出操作失败: ' + (e.message || e))
      setTimeout(() => setTip(''), 4000)
    } finally {
      setBusy(false)
    }
  }

  if (!st.enabled) return null // 离线回放模式没有抓包引擎,不显示入口

  const label = st.active ? `抓包中 ${st.count}` : '开始抓包'
  const HINT = '要能解密回放：点完导出后接着点一下「重连游戏」—— 重连的 0x1002 ACK 带新会话密钥，才会被录进 pcap（否则里面只有 0x4013 密文，解不开）'
  const title = st.active
    ? '正在录制原始抓包(.pcap),点击停止。' + HINT
    : (tip || (st.path && st.count ? `已抓包 ${st.count} 个 → ${st.path}；点此开始新一段录制。` + HINT : '开始录制原始抓包到 exe 同目录 pcap/。' + HINT))

  return (
    <span className="pcap-export-wrap">
      <button type="button" className={'topbar-fs pcap-export-btn' + (st.active ? ' on' : '')}
        disabled={busy} onClick={toggle} title={title}>
        <span className="topbar-fs-text">{label}</span>
      </button>
      {!st.active && st.count > 0 && (
        <a className="pcap-download" href="/api/pcap/download" title={`下载 ${st.path}`}>↓</a>
      )}
    </span>
  )
}

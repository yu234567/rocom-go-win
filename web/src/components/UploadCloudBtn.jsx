import React, { useEffect, useRef, useState } from 'react'

// 顶栏「上传云端」按钮:把本地 pcap 转成官方网页「文件上传」接受的 Hodor 消息文本,
// 并直接上传到蛋神助手官方入口(无需任何凭据,随机 key 只是会话标识)。
//   POST /api/upload/hodor {"fileName":"rocom-xxx.pcap"}  一键:切帧 → 上传 → 轮询结果
//   GET  /api/upload/status                              进度(含转换/上传状态)
//   POST /api/upload/import                              导入本地 PCAP/PCAPNG
export default function UploadCloudBtn() {
  const [files, setFiles] = useState([])
  const [jobs, setJobs] = useState([])
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const [tip, setTip] = useState('')
  const fileRef = useRef(null)
  const wrapRef = useRef(null)

  const load = () => Promise.all([
    fetch('/api/upload/files').then((r) => (r.ok ? r.json() : null)).catch(() => null),
    fetch('/api/upload/status').then((r) => (r.ok ? r.json() : null)).catch(() => null),
  ]).then(([f, s]) => {
    if (f) setFiles(f.files || [])
    if (s) setJobs(s.jobs || [])
  })

  useEffect(() => {
    load()
    const t = setInterval(load, 2500)
    return () => clearInterval(t)
  }, [])

  useEffect(() => {
    if (!open) return
    const onDown = (e) => { if (wrapRef.current && !wrapRef.current.contains(e.target)) setOpen(false) }
    document.addEventListener('mousedown', onDown)
    return () => document.removeEventListener('mousedown', onDown)
  }, [open])

  const upload = async (name) => {
    if (busy) return
    setBusy(true)
    try {
      const r = await fetch('/api/upload/hodor', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ fileName: name }),
      })
      const d = await r.json().catch(() => ({}))
      if (!r.ok) throw new Error(d || '开始上传失败')
      setTip('已开始: ' + name + '（转换后直接上传）')
      load()
    } catch (e) {
      setTip('上传失败: ' + (e.message || e))
    } finally { setBusy(false) }
  }

  const importFile = async (e) => {
    const f = e.target.files && e.target.files[0]
    e.target.value = ''
    if (!f) return
    setBusy(true)
    try {
      const fd = new FormData()
      fd.append('file', f)
      const r = await fetch('/api/upload/import', { method: 'POST', body: fd })
      const d = await r.json().catch(() => ({}))
      if (!r.ok) throw new Error(d || '导入失败')
      setTip('已导入: ' + d.fileName + '，点对应「上传」即可')
      load()
    } catch (err) {
      setTip('导入失败: ' + (err.message || err))
    } finally { setBusy(false) }
  }

  const jobByName = Object.fromEntries(jobs.map((j) => [j.fileName, j]))
  const active = jobs.some((j) => ['converting', 'uploading', 'processing', 'pending'].includes(j.state))
  const stateLabel = {
    converting: '切片中', uploading: '上传中', processing: '云端识别中',
    persisted: '已上传', stale: '已上传', pending: '等待云端', failed: '未完成',
  }
  const done = (j) => j && ['persisted', 'stale'].includes(j.state)

  return (
    <span className="pcap-export-wrap" ref={wrapRef}>
      <button type="button" className={'topbar-fs pcap-export-btn' + (active ? ' on' : '')}
        onClick={() => setOpen((v) => !v)} title="把本地抓包转成官方网页接受的 Hodor 消息文本并直接上传（无需凭据）">
        <span className="topbar-fs-text">上传云端</span>
      </button>
      {open && (
        <div className="upload-cloud-panel" style={{
          position: 'absolute', top: '100%', right: 0, zIndex: 999,
          minWidth: 300, maxWidth: 430, maxHeight: 380, overflow: 'auto',
          background: 'var(--bg-1)', color: 'var(--fg)', border: '1px solid var(--line)',
          borderRadius: 10, padding: 12, boxShadow: '0 8px 28px rgba(0,0,0,.25)',
          fontSize: 12, lineHeight: 1.5,
        }}>
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 8 }}>
            <strong>上传云端</strong>
            <button type="button" className="topbar-fs" onClick={() => setOpen(false)}>✕</button>
          </div>
          <div style={{ marginBottom: 8, display: 'flex', gap: 8, alignItems: 'center' }}>
            <button type="button" className="topbar-fs pcap-export-btn" disabled={busy}
              onClick={() => fileRef.current?.click()}>导入本地 PCAP</button>
            <input ref={fileRef} type="file" accept=".pcap,.pcapng" hidden onChange={importFile} />
            <span style={{ color: 'var(--fg-2, #888)' }}>或选下方已导出的文件</span>
          </div>
          {tip && <div style={{ marginBottom: 8, color: 'var(--accent, #3a7)' }}>{tip}</div>}
          {files.length === 0 && <div style={{ color: 'var(--fg-2, #888)' }}>暂无抓包文件</div>}
          {files.map((f) => {
            const j = jobByName[f.name]
            const st = j && stateLabel[j.state]
            const canUpload = !j || ['failed', 'pending'].includes(j.state)
            return (
              <div key={f.name} style={{
                display: 'flex', justifyContent: 'space-between', alignItems: 'center',
                gap: 8, padding: '6px 0', borderTop: '1px solid var(--line)',
              }}>
                <div style={{ minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }} title={f.name}>
                  <div>{f.name}</div>
                  <div style={{ color: 'var(--fg-2, #888)' }}>
                    {(f.size / 1024 / 1024).toFixed(2)} MB{st ? ' · ' + st : ''}
                  </div>
                  {j && j.message && <div style={{ color: 'var(--fg-2, #888)', fontSize: 11 }}>{j.message}</div>}
                </div>
                <button type="button" className="topbar-fs pcap-export-btn" disabled={busy || !canUpload}
                  onClick={() => upload(f.name)}>
                  {!j ? '上传' : done(j) ? '已上传' : j.state === 'failed' ? '重试' : j.state === 'pending' ? '继续' : st}
                </button>
              </div>
            )
          })}
        </div>
      )}
    </span>
  )
}

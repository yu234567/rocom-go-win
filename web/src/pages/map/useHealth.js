// useHealth 轮询 /api/health,返回抓包管线自检结果。
//
// 动机:密钥失效(游戏换过连接而工具没抓到新密钥)是老问题,以前只能
// 「地图上什么都没有 → 用户猜为什么 → 翻日志 → 查数据库」。
// 现在直接把结论显示在地图页上,并给出唯一的下一步动作。
import { useCallback, useEffect, useState } from 'react'
import { useAsyncData } from '../../hooks/useAsyncData'

const POLL_MS = 4000

async function fetchHealth() {
  try {
    const r = await fetch('/api/health', { cache: 'no-store' })
    if (!r.ok) return null
    return await r.json()
  } catch {
    return null
  }
}

export function useHealth(account) {
  // ⚠️ fetcher 必须用 useCallback 固定引用:useAsyncData 的 effect 依赖它,
  // 每次渲染新建箭头函数会让「拉一次」变成「每渲染一次拉一次」,而 setH 又触发渲染 ——
  // 实测能打出每秒几百次 /api/health。
  const { data } = useAsyncData(useCallback(fetchHealth, []), {
    fallback: null,
    reloadKey: account,
  })
  const [h, setH] = useState(null)
  useEffect(() => { if (data) setH(data) }, [data])

  // 有问题时每 4 秒复查一次(用户一断网重连,红条就该立刻消失)。
  // 依赖**只写 bad**:setH 每次产生新对象,若依赖 h 会自己触发自己。
  const bad = !!(h && !h.ok)
  useEffect(() => {
    if (!bad) return
    const id = setInterval(async () => {
      const next = await fetchHealth()
      if (next) setH(next)
    }, POLL_MS)
    return () => clearInterval(id)
  }, [bad])

  return h
}

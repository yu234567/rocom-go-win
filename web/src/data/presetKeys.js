// web 预设的键名清单(导出/导入共用)。
//
// 为什么导出时要按这份清单挑键,而不是把 localStorage 全倒出来:localStorage 里还有
// 账号(account)、管理员令牌(adminToken)、判定等**与用户身份/安全相关**的键,
// 导出给别的机器用既不该带、也不安全。这里只列「地图页与各页的展示/设置项」——
// 这些才是预设要迁移的东西。
//
// 新增设置项时,若它属于「换机器想一起带过去」的设置,记得加进来。

export const PRESET_KEYS = [
  // 地图
  'map.gatherLayer',
  'map.gatherIconPx',
  'map.hdBase',
  'map.poiGatherPx',
  'map.collectedOpacity',
  'map.poiLayers',
  'map.collectLayers',
  'map.pipZoom.v1',
  'map.wildLayers.v7',
  'map.wildNotify.v1',
  'map.wildNotifyDualOnly.v1',
  'map.rareIconPx',
  'map.routeLayers',
  'map.routeFollow',
  'map.routeProgress',
  'map.routeNearM',
  'map.routeColors',
  'map.zonePanelOpen',
  // 各页设置
  'rangeRules.v1',
  'petListFilter',
  'showcaseCards',
  'eggGuessCache.v1',
]

// collectPreset 按清单收集当前 localStorage 里的值,返回 { key: value }。
// 值按与导入一致的口径处理:存的就是字符串,非字符串原样(导入时按此序列化)。
export function collectPreset() {
  const out = {}
  for (const k of PRESET_KEYS) {
    try {
      const v = localStorage.getItem(k)
      if (v != null) out[k] = v
    } catch {
      // 隐私模式等读不到,跳过该键
    }
  }
  return out
}

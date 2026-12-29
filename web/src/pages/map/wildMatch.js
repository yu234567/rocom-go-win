import { WILD_LAYERS } from './wildConfig'
import { matchRangeRule, rangeRuleLabel } from '../../utils/rules'

// 野生宠物的判定口径:标签翻译、规则命中、是否显示、是否双牌、描边样式。
// 这几个函数是**同一口径**的不同投影(能提醒的必然画得出环,画得出环的必然在 marks 里),
// 改动其中一个务必同步其余,否则会出现「图上描了圈却被过滤掉」这类不一致。

// ruleHits 返回一只宠命中的区间规则(只算启用的)。
//
// 判定用**原始数值**而非后端 kinds 标签:后端按固定奖牌边界打 big/small/high/low,
// 用户自定义的区间可能比它宽(如体重 40~60),那种区间在后端根本没有对应标签。
export const ruleHits = (p, rangeRules = []) =>
  rangeRules.filter((r) => matchRangeRule(p, r))

// wildTags 把一只宠命中的类别翻成悬浮提示上的标签(比图层名更细:图层把异色/炫彩合成
// 一个开关,提示里仍分开说)。异色 + 炫彩兼具时游戏自己有个合称「异色炫彩」
// (见 gen_gamedata.py 的 STATIC_ICONS),用它比并列两个词自然。
//
// 区间规则命中项用规则自己的名字:自定义区间(如「体重 40~60」)后端没有标签,
// 只有前端补得出,否则悬停提示上看不出它为什么被圈出来。
export function wildTags(p, rangeRules = []) {
  const kinds = p?.kinds || []
  const has = (k) => kinds.includes(k)
  const out = []
  if (has('shiny') && has('colorful')) out.push('异色炫彩')
  else if (has('shiny')) out.push('异色')
  else if (has('colorful')) out.push('炫彩')
  if (has('pollution')) out.push('污染')
  for (const r of ruleHits(p, rangeRules)) out.push(rangeRuleLabel(r))
  return out
}

// wildTagText 悬浮面板上那一行标签(空则「普通」)。
//
// **必须走这个函数,不要在调用点自己拼 wildTags(...)**。曾出过这个故障:
// 悬浮面板(.twt)写了一行 `wildTags(p.kinds)`,而 wildTags 的第一个参数是
// **宠物对象**(内部读 p.kinds)、第二个是 rangeRules —— 传 kinds 数组进去,
// p.kinds 取到 undefined,规则又因漏传 rangeRules 全不命中,于是恒返回空,
// 表现就是「图上描着大块头的环,点开却显示普通」。
//
// 画环(wildRing/wildShown)与文案是同一口径的两个投影,故这里与下面 wildShown
// 共用同一份入参约定;verify-rules.mjs 有一条断言专门守「能画环的宠文案非空」。
export const wildTagText = (p, rangeRules = []) =>
  wildTags(p, rangeRules).join(' ') || '普通'

// wildShown 判定一只宠当前能否在地图上「带环显示」——marks 过滤与稀有宠提醒共用的同一
// 口径:开关图层(kinds 标签命中且该图层开关开)或区间规则命中(≥1 条;双牌开则 ≥2 条)
// 任一命中即算。与 wildRing 的描边条件完全一致:能提醒的宠必然画得出环,画不出环的必不提醒。
//
// dual 是双牌开关(布尔):由用户选定的「命中 ≥2 条规则」——规则是他自己配的,
// 故「双牌」= 命中其中任意两条,不再限定「体重族+嗓音族各一」。
export function wildShown(p, on, rangeRules, dual) {
  const kinds = p.kinds || []
  // 异色/炫彩与 ±100 满声属**最高优先级**:不受图层开关与区间规则约束,一定会画出来。
  // 理由:这几类最稀有,用户不会想「先配好规则才能看见」——满声个体本来就没几个,
  // 再让它们依赖规则开关,实际表现就是「满音没提示音/图上没标记」。
  if (isPrecious(p)) return true
  const minHits = dual ? 2 : 1
  return (
    WILD_LAYERS.some((l) => on.has(l.k) && l.kinds.some((k) => kinds.includes(k))) ||
    ruleHits(p, rangeRules).length >= minHits
  )
}

// isPrecious 判定一只宠是否是「值得追踪」的稀有:异色/炫彩,或命中 +100/-100 满分嗓音。
// 这些宠离开视野后仍要能被找回 —— 满声/负满声是满值个体(繁育价值高),异色炫彩更稀有,
// 玩家散场后常常想再回去找它,故灰点过滤(hideStale)对它们网开一面(见 useWildPets 的 keep)。
//
// 声音用原始 voice 值精确判 ±100(与搜索框 +100/-100、后端 wildVoiceHigh/Low=±96 的
// 奖牌区间不同:这里是「满声」这个极值,不是区间规则)。
export function isPrecious(p) {
  if (!p) return false
  const ks = p.kinds || []
  if (ks.includes('shiny') || ks.includes('colorful')) return true
  return p.voice === 100 || p.voice === -100
}

// isDualMedal 判定一只宠是否「双牌」:命中的启用规则 ≥2 条。与 wildShown 双牌开启时
// 的判定同口径,供「仅双牌时提醒」用 —— 不会图上不画双牌环却还提醒。
export const isDualMedal = (p, rangeRules) => ruleHits(p, rangeRules).length >= 2

// 小窗与主地图共用的圈色(用户指定 2026-12-22):
//   污染紫、大块头金、小不点白、婉转声青、粗嗓门棕;炫彩/异色走 rainbow 多彩。
// 主地图的 boxShadow/borderColor 与小窗 canvas 都从这里取,保证两边一致。
export const RING_COLOR_BY_RULE = {
  big: '#F4CF55',   // 大块头
  small: '#ECECEC', // 小不点
  high: '#B0FBFA',  // 婉转声
  low: '#837867',   // 粗嗓门
}
export const RING_COLOR_POLLUTION = '#A855F7' // 污染
export const RING_COLOR_GLASS = ['#FF5F6D', '#FFC371', '#47E5BC', '#5AC8FA', '#C792EA']

// 一条命中类别 → 圈色(单色字符串或 {rainbow: 色板})。
function ringColorOf(layer) {
  if (layer.k === 'pollution') return RING_COLOR_POLLUTION
  if (layer.k === 'mutation') return { rainbow: RING_COLOR_GLASS }
  if (layer.k in RING_COLOR_BY_RULE) return RING_COLOR_BY_RULE[layer.k]
  return layer.color || '#fff'
}

// hex 色加透明度 → rgba(...)。非 hex 原样返回。
function withAlpha(color, alpha) {
  if (typeof color !== 'string' || !/^#[0-9a-fA-F]{6}$/.test(color)) return color
  const n = parseInt(color.slice(1), 16)
  return `rgba(${(n >> 16) & 255},${(n >> 8) & 255},${n & 255},${alpha.toFixed(2)})`
}

// 按体重百分位算圈不透明度:越轻越淡,最低 0.2(20%),最重 1.0。
// 无 weightPct 时不衰减(1.0)。
export function ringOpacityByWeight(p) {
  if (p?.weightPct == null) return 1
  const w = Math.max(0, Math.min(100, Number(p.weightPct) || 0))
  return 0.2 + 0.8 * (w / 100)
}

// wildRing 把一只宠物当前「开着且命中」的类别翻成描边样式,与 marks 过滤**同一口径**:
//   - 开关图层(异色/炫彩、污染):看 kinds 标签,且该图层开关开着才描(关了图层就不该标);
//   - 区间规则:看数值区间 matchRangeRule,描边色取规则自带的颜色(与事件页高亮同色,
//     同一条规则在两个页面认得出是同一条)。
// 最稀有的类别上主描边,其余依次向外叠外环。一只可同时命中多类(如炫彩 + 大块头 + 婉转声),
// 靠 CSS 类组合会指数爆炸,故按数据算。返回空对象 = 无圈。
// 可见度:命中规则(原奖牌类)或异色/炫彩(全场最稀有,白色圆环)时描边加粗到 3px
// (普通图层仍走 CSS 默认 2px),并在最外圈补一圈主色柔光(0 0 8px 1px),
// 让它们在深色底图上更跳眼;外环起点也随加粗整体外移一格,各环间距不变。
export function wildRing(p, on, rangeRules) {
  const kinds = p.kinds || []
  const layerHits = WILD_LAYERS.filter((l) => on.has(l.k) && l.kinds.some((k) => kinds.includes(k)))
  // 画**所有**命中的规则,与双牌无关:双牌只决定这只宠显不显示(minHits,见 wildShown);
  // 一旦决定显示,它命中了几条就该叠几个环 —— 只画一条的话,看不出它为什么算双牌。
  const ruleLayers = ruleHits(p, rangeRules).map((r) => ({
    k: r.id, n: rangeRuleLabel(r), color: ringColorOf({ k: r.id, color: r.color }),
  }))
  const layers = [...layerHits.map((l) => ({ ...l, color: ringColorOf(l) })), ...ruleLayers]
  if (layers.length === 0) return {}
  const medal = ruleLayers.length > 0
  // 异色/炫彩在 WILD_LAYERS 里先于奖牌拼入 layers,命中时必是主描边层。
  const shiny = layers[0].k === 'mutation'
  const alpha = ringOpacityByWeight(p)
  const ca = (c) => withAlpha(c, alpha)
  const style = { ringAlpha: alpha }
  // ⚠️ CSS box-shadow 的 `0 0 0 Npx color` 是从元素边缘到 Npx 的**实心环**,
  // 后列出的会把先列出的盖住 —— 所以多环叠加时最外层红圈会把内部类别圈全染红。
  // 已离开视野(stale)时按要求「只有外面那个圈是红的」:内部保留类别主色 border,
  // box-shadow 只放唯一一层红圈(紧贴 border 外侧),不再叠其他类别外环。
  if (p.stale) {
    const inner = layers[0].color
    const innerColor = typeof inner === 'string' ? ca(inner) : ca(RING_COLOR_GLASS[0])
    style.borderColor = innerColor
    style.borderWidth = '5px' // 内圈加粗,让类别色在小尺寸下更醒目
    style.boxShadow = '0 0 0 3px rgba(255,59,48,.7)' // 外层红圈 70% 不透明度
    style.staleOuterRing = 3
    // 炫彩的类别主色仍保留多彩信息给小窗(画在最内层一圈)
    if (typeof inner === 'object' && inner.rainbow) style.rainbowRing = inner.rainbow
    return style
  }
  // 炫彩/异色:多彩圈——主地图用同心 box-shadow 逐色外扩近似 conic 多彩环;
  // 小窗 canvas 走 p.style.rainbowRing 画分段多彩圈(见 pipDraw.drawWilds)。
  if (shiny && !medal) {
    const cols = RING_COLOR_GLASS
    const rings = cols.slice(1).map((c, i) => `0 0 0 ${5 + i * 3}px ${ca(c)}`)
    style.borderColor = ca(cols[0])
    style.borderWidth = '5px'
    style.boxShadow = rings.join(', ')
    style.rainbowRing = cols
    return style
  }
  if (!shiny) {
    style.borderColor = ca(layers[0].color)
  }
  const rings = []
  let spread = medal || shiny ? 5 : 4 // 内圈加粗到 5px,外环起点随之外移
  for (const l of layers.slice(1)) {
    rings.push(`0 0 0 ${spread}px ${ca(l.color)}`)
    spread += 3
  }
  if (medal) {
    style.borderWidth = '5px'
    rings.push(`0 0 8px 1px ${ca(typeof layers[0].color === 'string' ? layers[0].color : RING_COLOR_GLASS[0])}`)
  } else if (shiny) {
    style.borderWidth = '0'
  }
  if (rings.length) style.boxShadow = rings.join(', ')
  return style
}

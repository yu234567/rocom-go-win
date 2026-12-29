import React, { useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react'
import { getPets, getFilterOptions, getNameOptions, getMedals, getPetBook } from '../../api'
import { AccountContext, IconsContext } from '../../context'
import { imgURL, StatIcon, InlineIcon } from '../../components/icons'
import { useAsyncData } from '../../hooks/useAsyncData'
import { useStoredJSON } from '../../hooks/useStoredState'
import {
  FILTER_KEY, DEFAULT_FILTER, sanitizeFilter, withCatch,
} from '../pet-list/filters'
import FilterPanel from '../pet-list/FilterPanel'
import PetGallery from '../pet-list/PetGallery'
import NatureMatrix from '../pet-list/NatureMatrix'
import { ALL_EGG_GROUPS, ALL_TYPES, EGG_GROUP_UNKNOWN } from '../../constants'
import { PetDetailModal } from '../../components/PetDetailModal'
import SortPicker from '../../components/SortPicker'
import { IconPaw, IconClose } from '../../components/svg'

// 自定义展示页:从左侧筛选出精灵 → 右侧拼展示卡。
//
// 布局:
//   左  筛选面板(复用 PetList 的 FilterPanel,系别/性格/奖牌/蛋组/体型声音…)
//   右  展示区(筛选结果网格 + 已添加的展示卡)
//
// 与上一版的区别:**去掉了中间那列**——
//   以前:左筛选 / 中结果列表 / 右展示卡(三栏)
//   现在:左筛选 / 右展示区(两栏);筛选结果直接列在展示区上方。
//
// 卡片排版按用户给的设计稿:
//   1) 顶部:精灵大图 + 右下角属性图标(系别)
//   2) 「添加奖牌」入口 → 展开选奖牌(同维度互斥:大块头/小不点 / 婉转声/粗嗓门)
//   3) 性格那一行:**按加成维度分成 6 组**(生命/物攻/魔攻/物防/魔防/速度),
//      每组 5 个名字横排;该精灵实际性格那组/那个高亮(其它组暗着);
//      点某个性格名 → 直接筛出拥有该性格的精灵(跳转结果区)。

// 四个预设分区:大婉/大粗/小婉/小粗(按体重+嗓音奖牌组合),不分性格、不分公母。
// 每个分区展示全部一阶形态(按图鉴号),收集了(拥有该组合奖牌的个体)就亮、否则黑。
const PRESET_ZONES = [
  { key: 'bigHigh', label: '大婉', medals: [1001, 1026] },
  { key: 'bigLow', label: '大粗', medals: [1001, 1025] },
  { key: 'smallHigh', label: '小婉', medals: [1002, 1026] },
  { key: 'smallLow', label: '小粗', medals: [1002, 1025] },
]

// 分区奖牌 id → 中文名(锁定卡片的奖牌盒显示用)
const MEDAL_NAME_BY_ID = { 1001: '大块头', 1002: '小不点', 1026: '婉转声', 1025: '粗嗓门' }

const NO_PETS = { total: 0, pets: [] }
const NO_OPTIONS = {}
const NO_NAME_OPTIONS = { nature: Array.from({ length: 6 }, () => new Array(6).fill('')) }

// STAT_KEYS:六维在方阵里的行序(1生命 2物攻 3魔攻 4物防 5魔防 6速度)。
const STAT_KEYS = ['hp', 'attack', 'spAttack', 'defense', 'spDefense', 'speed']
const STAT_NAMES = { hp: '生命', attack: '物攻', spAttack: '魔攻', defense: '物防', spDefense: '魔防', speed: '速度' }

// SIZE_RULES:四枚体型/嗓音奖牌。k 是**维度**(weight/voice),不是唯一 id ——
// 同维度互斥(大块头/小不点只选一个;婉转声/粗嗓门只选一个)。
const SIZE_RULES = [
  { k: 'weight', n: '大块头' }, { k: 'weight', n: '小不点' },
  { k: 'voice', n: '婉转声' }, { k: 'voice', n: '粗嗓门' },
]

// 卡片持久化:离开页面(点性格筛选/返回)后不能丢(用户:返回后卡片被重置了)。
// 存 sessionStorage —— 与筛选条件同一生命周期,关掉标签页即清。
const CARDS_KEY = 'showcaseCards'
const sanitizeCards = (v, fallback) => (Array.isArray(v) ? v : fallback)

// natureStat 从方阵反推某性格的「加成维度」key;找不到返回 ''。
function natureStat(matrix, name) {
  for (let i = 0; i < 6; i++) {
    for (let j = 0; j < 6; j++) {
      if (matrix && matrix[i] && matrix[i][j] === name) return STAT_KEYS[i]
    }
  }
  return ''
}

// 图鉴选择器可用的排序字段:**只留「图鉴号」**(用户:不用这么多字段,编号就行)。
const BOOK_SORTS = [
  { key: 'book', label: '图鉴号' },
]

// 顶部「已添加的卡片」列表的排序(添加时间 / 图鉴号 / 名称)。
// 默认按添加时间(newest first);拖拽调序后切回「手动顺序」(cardSorts=[])。
const CARD_SORTS = [
  { key: 'addedAt', label: '添加时间' },
  { key: 'book', label: '图鉴号' },
  { key: 'name', label: '名称' },
]

// sortBookPets 按多选排序(本地排序,图鉴没有后端 sort 参数)对 bookPets 排。
function sortBookPets(list, sorts) {
  if (!sorts || sorts.length === 0) return list
  const cmp = (a, b) => {
    for (const s of sorts) {
      const va = a[s.sort] ?? 0
      const vb = b[s.sort] ?? 0
      let d = 0
      if (typeof va === 'string' || typeof vb === 'string') {
        d = String(va).localeCompare(String(vb), 'zh')
      } else {
        d = va - vb
      }
      if (d !== 0) return s.order === 'desc' ? -d : d
    }
    return 0
  }
  return [...list].sort(cmp)
}

// sortCards 对「已添加的卡片」列表排序:addedAt 在卡片顶层,book/name 在 card.pet 里。
function sortCards(list, sorts) {
  if (!sorts || sorts.length === 0) return list
  const valOf = (c, key) => key === 'addedAt' ? (c.addedAt ?? 0) : ((c.pet || {})[key] ?? 0)
  const cmp = (a, b) => {
    for (const s of sorts) {
      const pa = valOf(a, s.sort)
      const pb = valOf(b, s.sort)
      const d = (typeof pa === 'string' || typeof pb === 'string')
        ? String(pa).localeCompare(String(pb), 'zh')
        : pa - pb
      if (d !== 0) return s.order === 'desc' ? -d : d
    }
    return 0
  }
  return [...list].sort(cmp)
}

// useCardDrag 实现「长按卡片 120ms 后拖拽换位」:
//   - 短按不激活,点性格/奖牌/立绘照常;长按 120ms 进入拖拽
//   - 拖动时**高亮**光标所在的对方卡片,松手 = 两张卡交换位置(其余卡不动)
function useCardDrag(onSwap) {
  const [dragFrom, setDragFrom] = useState('')
  const [dragOver, setDragOver] = useState('') // 悬停的目标卡 key(高亮它)
  const st = useRef(null)

  const end = useCallback(() => {
    const s = st.current
    if (!s) return
    clearTimeout(s.timer)
    s.unblock?.()
    if (s.active && s.over && s.key && s.over !== s.key) onSwap(s.key, s.over)
    st.current = null
    setDragFrom('')
    setDragOver('')
  }, [onSwap])

  const onMove = useCallback((e) => {
    const s = st.current
    if (!s) return
    if (!s.active) {
      if (Math.hypot(e.clientX - s.x, e.clientY - s.y) > 15) {
        clearTimeout(s.timer)
        st.current = null
      }
      return
    }
    e.preventDefault()
    const el = document.elementFromPoint(e.clientX, e.clientY)
    const cardEl = el && el.closest('.cs-card[data-key]')
    const key = cardEl ? cardEl.getAttribute('data-key') : ''
    // 拖在自己身上不算换位目标(不高亮自己)
    const target = key === s.key ? '' : key
    if (target !== s.over) {
      s.over = target
      setDragOver(target)
    }
  }, [])

  useEffect(() => {
    window.addEventListener('pointermove', onMove)
    window.addEventListener('pointerup', end)
    window.addEventListener('pointercancel', end)
    return () => {
      window.removeEventListener('pointermove', onMove)
      window.removeEventListener('pointerup', end)
      window.removeEventListener('pointercancel', end)
    }
  }, [onMove, end])

  const onPointerDown = useCallback((e) => {
    // 忽略关闭按钮/输入/下拉里的按下;其它位置(含立绘)长按 120ms 都能拖
    if (e.target.closest('button.cs-card-x, input, .cs-drop-menu')) return
    if (e.button != null && e.button !== 0) return
    const cardEl = e.target.closest && e.target.closest('.cs-card[data-key]')
    const key = cardEl && cardEl.getAttribute('data-key')
    if (!key) return
    clearTimeout(st.current?.timer)
    st.current?.unblock?.()
    const timer = setTimeout(() => {
      if (st.current && st.current.key === key) {
        st.current.active = true
        setDragFrom(key)
        const blockClick = (ev) => { ev.stopPropagation(); ev.preventDefault() }
        window.addEventListener('click', blockClick, true)
        st.current.unblock = () => window.removeEventListener('click', blockClick, true)
      }
    }, 120)
    st.current = { key, x: e.clientX, y: e.clientY, timer, active: false, over: '' }
  }, [])

  return { dragFrom, dragOver, onPointerDown }
}

// toBookPet 把「图鉴形态」条目(pet-book 的 pets[])转成展示卡可用的 pet 形状。
//   图鉴条目:{base,name,book,stage,evo,head,portraitSmall,collected} → 卡片需要的 image / species。
//   没有 types/nature/medals(图鉴只有形态静态信息)—— 卡片里对应字段自然空缺。
function toBookPet(e) {
  return {
    gid: 'book-' + e.base,
    base: e.base,
    name: e.name,
    species: e.name,
    book: e.book,
    stage: e.stage || 0,
    evo: e.evo || 0,
    // form = 地区/特殊形态名(「海神球形态」「蓬松的样子」「急急急鸭」),普通形态为空。
    // 「+ 添加自定义规则卡片」靠它区分「真形态」与「异色/复制条目」(后者没有 form)。
    form: e.form || '',
    // 后端 pet-book 的判定(见 api_handbook.go):
    //   infertile = 蛋组「未发现」,不能孵化/配种;boss = 野外首领形态(非普通形态)。
    // 「+ 添加自定义规则卡片」的图鉴选择器要把这两类排掉(用户 2026-12-21)。
    infertile: !!e.infertile,
    boss: !!e.boss,
    // 后端 pet-book 下发**普通形态**的头像与立绘(portraitSmall, shiny=false)。
    // 卡片要显示的是「这个形态本身」的普通立绘,不能被仓库里某只异色个体的图带偏
    // (用户 2026-12-21:「自定义的卡只有有精灵是异色,那就是异色,为什么」)。
    // 系别优先用后端 pet-book 下发的(自 pets+events 历史个体取,已收集但当前无个体的
    // 形态也有；用户 2026-12-25 反馈个别卡没属性);旧接口没给时 bookPets 再从已拥有宠物补。
    image: e.head || e.portraitSmall
      ? { head: e.head, bigHead: e.head, portraitSmall: e.portraitSmall || e.head }
      : null,
    // 该形态的异色图(后端 shinyHead / shinyPortraitSmall;无专属异色图时为空串)。
    // 「+ 添加自定义规则卡片」的异色分区用它(用户 2026-12-25)。
    shinyImage: e.shinyHead || e.shinyPortraitSmall
      ? { head: e.shinyHead || e.shinyPortraitSmall, bigHead: e.shinyHead || e.shinyPortraitSmall,
          portraitSmall: e.shinyPortraitSmall || e.shinyHead }
      : null,
    hasShiny: !!(e.shinyHead || e.shinyPortraitSmall),
    types: e.types || [],
    typeIcons: e.typeIcons || [],
    eggGroups: e.eggGroups || [],
    level: 0,
  }
}

// cardMatch: 「点亮」判定 —— 按**当前已选的全部条件(含奖牌)** 来算(用户 2026-12-20)。
//   - 精灵大图亮 = 仓库里有这个形态(base) 的精灵 (只看形态,选了别的条件不影响它)
//   - 奖牌 m 亮 = 该形态 + **已选的其他条件(性格 / 别的已选奖牌)** 都满足,并且有这枚奖牌
//   - 性格 n 亮 = 该形态 + 已选奖牌 都满足,并且有这个性格
//   例:喵喵 已选 大块头 → 沉默(喵喵+沉默 的那只没 大块头)不亮(组合命中才算)。
function cardMatch(card, ownedAll, sizeMedals) {
  const p = card.pet || {}
  const base = p.base
  if (!base) return { pets: [], medals: new Set(), natures: new Set(), active: false }
  const own = (ownedAll || []).filter((o) => o.baseConfId === base)
  const wantMedals = card.medals || []
  const wantNature = card.nature || ''
  const idOf = (name) => (sizeMedals || []).find((m) => m.id && m.name === name)?.id
  const hasMedal = (o, name) => {
    const id = idOf(name)
    return !!id && (o.medalIds || []).includes(id)
  }

  const medals = new Set()
  const natures = new Set()
  for (const m of sizeMedals || []) {
    // 该奖牌命中 = 有「该形态 + 已选其他条件」的精灵并且有这枚奖牌
    const hit = own.some((o) => {
      if (wantNature && o.nature !== wantNature) return false
      for (const other of wantMedals) {
        if (other !== m.name && !hasMedal(o, other)) return false
      }
      return hasMedal(o, m.name)
    })
    if (hit) medals.add(m.name)
  }
  for (const nm of new Set(own.map((o) => o.nature).filter(Boolean))) {
    const hit = own.some((o) => {
      if (o.nature !== nm) return false
      for (const mm of wantMedals) if (!hasMedal(o, mm)) return false
      return true
    })
    if (hit) natures.add(nm)
  }
  return { pets: own, medals, natures, active: true }
}

export default function CustomShowcase() {
  const account = useContext(AccountContext)
  const icons = useContext(IconsContext) // 05 系别 chip 的系别图标(icons.type)
  // 预设分区:'' = 自定义添加的分区(默认);点某个分区高亮并展示该分区的图鉴看板,
  // 再点同一个分区返回自定义分区。
  const [activeZone, setActiveZone] = useState('')
  // 「点性格 → 在本页看结果」的状态。showResult=true 时整页切到 PetCard 结果视图;
  // 返回时恢复上去的滚动位置(savedScroll)。
  const [showResult, setShowResult] = useState(false)
  const [resultParams, setResultParams] = useState(null) // { search, nature, medalBig... }
  const [savedScroll, setSavedScroll] = useState(0)
  const [filter, setFilter] = useStoredJSON(sessionStorage, FILTER_KEY, DEFAULT_FILTER, sanitizeFilter)
  const [collapsed, setCollapsed] = useState(false)
  // 挑选面板开合(点「+ 添加精灵」那张空卡才展开,平时不占版面)
  const [pickerOpen, setPickerOpen] = useState(false)
  // 图鉴选择器(用户「+ 添加自定义规则卡片」→ 必须是**全图鉴**形态,不是已获得的宠物)
  const [bookOpen, setBookOpen] = useState(false)
  const [bookSearch, setBookSearch] = useState('')
  // 图鉴选择器的多选排序(本地排序:图鉴没有后端接口的 sort 参数)。
  const [bookSorts, setBookSorts] = useState([{ sort: 'book', order: 'asc' }])
  // 图鉴选择器的「分区」:普通形态 / 异色(用户 2026-12-25:「+ 添加自定义规则卡片 弄个异色分区,
  // 我要添加异色精灵」)。异色分区只列有专属异色图的形态,点它加入的是「异色卡」。
  const [bookTab, setBookTab] = useState('normal')
  // 05 一键添加多组别精灵卡牌(用户 2026-12-25:从左侧筛选栏拎出来,放右侧红框处;
  // 属性/蛋组/性格 三组**多选** + 一个「一键添加」按钮,点选项不立即加)。
  // 多维筛选:同维度 OR、跨维度 AND(用户选)。性格维度 → 加完卡设该性格组。
  const [batchSel, setBatchSel] = useState({ types: [], eggs: [], natures: [], medals: [] })
  // 05 折叠(用户 2026-12-25:「这个功能要添加折叠,要不然太占地方了」) —— 默认收起。
  const [batchCollapsed, setBatchCollapsed] = useState(true)
  // 顶部「已添加的卡片」列表的排序:默认按添加时间(最新在前)
  const [cardSorts, setCardSorts] = useState([{ sort: 'addedAt', order: 'desc' }])
  // 结果视图(点性格进来那个)的排序 —— 用「我的精灵」同款 SORTS(等级/体重…)
  const [resultSorts, setResultSorts] = useState([])
  // 顶部搜索:用户「搜索昵称/种类应该搜到的是【+ 添加自定义规则卡片】」= 搜全图鉴
  // 顶层搜索:搜**已添加的展示卡**(用户:这个是搜已添加的卡片,不是什么图鉴)。
  const [cardSearch, setCardSearch] = useState('')
  // 挑选器自己的搜索词(不复用顶层搜索 —— 浮层里搜的只是「要加的这一只」)
  const [pickSearch, setPickSearch] = useState('')
  // 挑选器当前的性格筛选(从卡片性格点进来时用)与排序
  const [pickNature, setPickNature] = useState('')
  // 多选排序(与「我的精灵」页同一套 SortPicker):默认按获得时间最新
  const [pickSorts, setPickSorts] = useState([{ sort: 'catchTime', order: 'desc' }])
  // Esc 关掉挑选气泡
  useEffect(() => {
    if (!pickerOpen) return undefined
    const onKey = (e) => {
      if (e.key === 'Escape') { setPickerOpen(false); setPickSearch(''); setPickNature('') }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [pickerOpen])
  // 图鉴选择器也支持 Esc
  useEffect(() => {
    if (!bookOpen) return undefined
    const onKey = (e) => { if (e.key === 'Escape') setBookOpen(false) }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [bookOpen])
  // 挑选器数据:只在浮层打开时按自身搜索词拉(与顶层筛选无关,不受左栏条件限制)。
  const [pickData, setPickData] = useState({ total: 0, pets: [] })
  const [pickLoading, setPickLoading] = useState(false)
  useEffect(() => {
    if (!pickerOpen) return undefined
    let alive = true
    setPickLoading(true)
    const t = setTimeout(() => {
      const sf = {} // sorts 走 withCatch 的数组→字符串换算
      const params = { search: pickSearch, nature: pickNature, page: 1, pageSize: 200 }
      if (pickSorts && pickSorts.length) {
        params.sorts = pickSorts
      }
      getPets(withCatch(params))
        .then((d) => { if (alive) setPickData(d || { total: 0, pets: [] }) })
        .finally(() => { if (alive) setPickLoading(false) })
    }, 200)
    return () => { alive = false; clearTimeout(t); }
  }, [pickerOpen, pickSearch, pickNature, pickSorts])
  const closePicker = () => { setPickerOpen(false); setPickSearch(''); setPickNature('') }
  // 打开挑选浮层:传 nature 则只列该性格的精灵(卡片上点性格时用);不传=全部。
  const openPicker = (nature) => {
    setPickNature(nature || '')
    setPickSearch('')
    setPickerOpen(true)
  }

  // 左栏筛选:决定「结果区」列哪些精灵。默认不带任何条件(全部 450 只用)。
  const { data, loading } = useAsyncData(
    useCallback(() => getPets(withCatch(filter)), [filter]),
    { fallback: NO_PETS, reloadKey: account },
  )
  const { data: options } = useAsyncData(useCallback(() => getFilterOptions(), []),
    { fallback: NO_OPTIONS, reloadKey: account })
  const { data: nameOpts } = useAsyncData(useCallback(() => getNameOptions(), []),
    { fallback: NO_NAME_OPTIONS })
  const { data: medals } = useAsyncData(useCallback(() => getMedals(), []), { fallback: [] })
  // 全图鉴(名称表里全部形态 + 是否已收集)。「+ 添加自定义规则卡片」用它,不是已获得宠物。
  const { data: bookData } = useAsyncData(useCallback(() => getPetBook(), []),
    { fallback: { pets: [], total: 0 }, reloadKey: account })
  // 全量已拥有宠物(分页拉全:pageSize 上限 200)。用于「卡片点亮」:
  //   卡片规则 = 形态(card.pet.base) + 已选奖牌 + 已选性格
  //   有宠物库里满足规则的 → 精灵图标亮:命中奖牌亮 / 命中性格亮。
  const [ownedAll, setOwnedAll] = useState([])
  useEffect(() => {
    let alive = true
    ;(async () => {
      try {
        const out = []
        for (let page = 1; page <= 20; page++) {
          const d = await getPets({ page, pageSize: 200 })
          const ps = (d && d.pets) || []
          out.push(...ps)
          if (ps.length < 200 || out.length >= ((d && d.total) || 0)) break
        }
        if (alive) setOwnedAll(out)
      } catch { /* ignore */ }
    })()
    return () => { alive = false }
  }, [account])

  // 图鉴形态 → 补上「系别(types/typeIcons)」(pet-book 接口没给,只有头像/立绘)。
  // ⚠️ 立绘**不在这里补**:后端已下发普通形态的 portraitSmall;若再从已拥有宠物按 base
  // 找同形态的那只补图,仓库里是异色个体时卡片就会显示成异色(用户 2026-12-21 反馈)。
  // 系别是形态固定的(同一 base 的精灵系别一致),补它没问题。
  const bookPets = useMemo(() => {
    const byBase = new Map()
    for (const o of ownedAll) {
      if (!byBase.has(o.baseConfId)) byBase.set(o.baseConfId, o)
    }
    return (bookData.pets || []).map((e) => {
      const bp = toBookPet(e)
      const own = byBase.get(e.base)
      if (own) {
        bp.types = own.types || []
        bp.typeIcons = own.typeIcons || []
      }
      return bp
    })
  }, [bookData, ownedAll])

  // 「+ 添加自定义规则卡片」的图鉴选择器只列**能养的一阶普通精灵**:
  //   ① 一阶 = stage === 1;**例外**:`stage === 0` 且该 book 号下没有任何 stage>=1 的形态 ——
  //      视为「单形态精灵/漏标 stage 的新精灵」保留。真正的异色/复制副本(喵呜 3892、
  //      魔力猫 3893…)因同 book 号有 stage>=1 的真形态,会被排除。
  //      (2026-12-21 那批新精灵漏标 stage,已直接在 names.json 的 petbase 补上 stage,
  //       走正常 stage===1 判定;此例外仅作兜底。)
  //   ② 排除 infertile(蛋组「未发现」,孵不出蛋 —— 迪莫/绒绒/凡雀那批)
  //   ③ 排除 boss(野外首领形态 —— 女王蜂/霜翼领主/烈火战神那批,用户:一些没出过的精灵)
  //   ④ **去重:同名的保留「有 form 的(地区形态/特殊形态)」,无 form 的只留 base 最小的一个**。
  //      同一只精灵会挂多个 petbase:异色/复制条目(如 3891、32000001)没有 form,要排掉;
  //      而地区形态(蹦蹦种子:海神球形态/彩玉球形态/短毛球形态/象牙球形态)有 form,要保留。
  //      用户:「刚刚就是蹦蹦种子那些有地区形态的,这个不算,只是异色算」。
  //   ⑤ 排除名字带「被污染」(特殊形态)或「测试用」(内部测试条目)的 ——
  //      用户 2026-12-21:「被污染的不是啊,还有变形测试用也是」。
  //      实测 231 里正好混进这 4 条:被污染的星星眼/被污染的未完虫/
  //      可立鸡-变形测试用/果冻-变形测试用,都不是能养的一阶普通精灵。
  const bookFirsts = useMemo(() => {
    // 先按 book 号统计每个号是否有 stage>=1 的形态(stage=0 是不是「新精灵」)
    const hasStaged = new Set()
    for (const p of bookPets) {
      if ((p.stage || 0) >= 1) hasStaged.add(p.book || p.base)
    }
    const kept = []
    const noFormByName = new Map() // name -> 无 form 的候选(留 base 最小者)
    for (const p of bookPets) {
      if (p.infertile || p.boss) continue
      if (/被污染|测试用/.test(p.name || '')) continue
      // 首领形态(含「草系徽章-首领形态」这类)不进分区卡 —— 它们不是能养的普通一阶精灵。
      // 有些首领形态的 boss 标记没覆盖到(IsBossPetBase 只认野外首领 NPC 那批),故按 form 名兜底。
      if (/首领/.test(p.form || '')) continue
      // 「陪伴阿布的样子」等联动/活动形态不进分区卡(用户 2026-12-25:「喵喵(陪伴阿布的样子)
      // 这些还是去除吧」) —— 它们不是普通一阶精灵(同 book 的 3891~3899 三个同形态)。
      if (/陪伴阿布/.test(p.form || '')) continue
      const st = p.stage || 0
      const isFirst = st === 1 || (st === 0 && !hasStaged.has(p.book || p.base))
      if (!isFirst) continue
      if (p.form) {
        kept.push(p) // 地区/特殊形态:保留
        continue
      }
      const cur = noFormByName.get(p.name)
      if (!cur || p.base < cur.base) noFormByName.set(p.name, p)
    }
    const withForm = new Set(kept.map((p) => p.name))
    for (const [, p] of noFormByName) {
      if (!withForm.has(p.name)) kept.push(p) // 这个名字已经有 form 形态了,无 form 的就不要了
    }
    // 去掉「没有独立立绘」的形态:多个形态共用同一张 portraitSmall(游戏侧美术未做全,
    // 如 12-23 新赛季「幻鸩园」那批全指向布灵布灵的图)时,同组只留 base 最小的一个代表,
    // 其余不进分区卡(用户 2026-12-25:8 张卡共用一张图,分不清)。
    const byPortrait = new Map() // portraitSmall -> 已保留的候选(留 base 最小)
    const final = []
    for (const p of kept) {
      const img = p.image && (p.image.portraitSmall || p.image.head)
      if (!img) { final.push(p); continue } // 无图也留着(至少能看名字/属性)
      const cur = byPortrait.get(img)
      if (!cur) { byPortrait.set(img, p); final.push(p); continue }
      // 已有同图代表:若当前 base 更小,替换掉旧代表
      if (p.base < cur.base) {
        const i = final.indexOf(cur)
        if (i >= 0) final[i] = p
        byPortrait.set(img, p)
      }
    }
    return final
  }, [bookPets])

  const sizeMedals = useMemo(
    () => (medals || []).filter((m) => ['大块头', '小不点', '婉转声', '粗嗓门'].includes(m.name)),
    [medals],
  )

  // 预设分区看板:全部一阶形态按图鉴号升序遍历,每个分区的「已收集」=
  // 拥有同时带该组合两枚奖牌的个体(baseConfId 匹配、不分性格/公母)。
  const zoneBook = useMemo(
    () => [...bookFirsts].sort((a, b) => (a.book || 0) - (b.book || 0)),
    [bookFirsts],
  )
  // 左侧「系别/蛋组」筛选对分区卡生效(用户 2026-12-25:点了属性/蛋组筛选没反应)。
  //   filter.types:选了多个 = 拥有其中任一个系别即命中(与我的精灵页同口径);
  //   filter.eggGroups:同 OR;filter.eggGroupsExact:要求蛋组集合完全相同。
  // 只看这两个维度 —— 分区卡是「形态」不是个体,其它(性格/等级/…只能按个体筛)不参与。
  // 蛋组名兼容两种形状:bookPets 的 eggGroups 是 string[](pet-book), ownedAll 的
  // eggGroups 是 {id,name,desc}[](getPets) —— 统一取名字。
  const eggNamesOf = (p) => (p.eggGroups || []).map((g) => (typeof g === 'string' ? g : g.name))
  const matchTypeEggFilter = (p) => {
    const ts = filter.types || []
    const es = filter.eggGroups || []
    const ex = filter.eggGroupsExact || []
    if (ts.length && !ts.some((t) => (p.types || []).includes(t))) return false
    if (ex.length) {
      const gs = eggNamesOf(p)
      if (gs.length !== ex.length || !ex.every((g) => gs.includes(g))) return false
    } else if (es.length && !es.some((g) => eggNamesOf(p).includes(g))) return false
    return true
  }
  const zoneBookFiltered = useMemo(
    () => zoneBook.filter((p) => {
      if (!matchTypeEggFilter(p)) return false
      // 分区视图也要吃「搜索已添加的卡片」的搜索词(用户 2026-12-25:「搜索已添加的卡片进入
      // 一个分区后比如大婉为什么不能搜索卡片」) —— 与卡片视图同一套:name/species 包含即可。
      const q = cardSearch.trim()
      if (q && !(p.name || '').includes(q) && !(p.species || '').includes(q)) return false
      return true
    }),
    [zoneBook, filter.types, filter.eggGroups, filter.eggGroupsExact, cardSearch],
  )
  // 自定义卡的「规则条件」筛选(用户 2026-12-25:按卡片规则条件筛)。
  // 卡片规则 = card.medals(奖牌) + card.nature(性格)/card.natureGroup(性格类别)。
  //   filter.medal     → card.medals 含该奖牌
  //   filter.medalBig/Small/High/Low → card.medals 含 大块头/小不点/婉转声/粗嗓门
  //   filter.nature    → card.nature === 该性格
  //   filter.natureIn  → card.nature 在该列表里
  // 变异(异色/炫彩)/性别/天分/特长/宠物盒/捕捉时间:卡片是「形态」,没有这些个体属性 → 忽略,
  // 不筛掉任何卡(所以 UI 上留着也不会有'点了没效果'的困惑 —— 它们只对个体有效)。
  const matchCardRuleFilter = (card) => {
    const ms = card.medals || []
    if (filter.medal && !ms.includes(filter.medal)) return false
    // 「变异：异色」筛选(用户 2026-12-25:左边筛选的异色也要生效) —— 只看**异色卡**的卡
    // (从「+ 添加自定义规则卡片 → 异色分区」加的卡 pet.shiny=true)。
    if (filter.shiny === '1' && !(card.pet && card.pet.shiny)) return false
    const medMap = { medalBig: '大块头', medalSmall: '小不点', medalHigh: '婉转声', medalLow: '粗嗓门' }
    for (const k of Object.keys(medMap)) {
      if (filter[k] === '1' && !ms.includes(medMap[k])) return false
    }
    if (filter.nature && card.nature !== filter.nature) return false
    // ⚠️ filter.natureIn 可能是**逗号分隔字符串**(NatureMatrix 点击快捷维度写的),也可能是数组。
    // 统一成数组再比(否则 `字符串.includes('')` 恒 true,选了性格筛选卡也全留 —— 用户 2026-12-25:
    // 「高亮选中生命性格了为什么还是显示全部」)。
    const nis = Array.isArray(filter.natureIn)
      ? filter.natureIn
      : String(filter.natureIn || '').split(',').map((s) => s.trim()).filter(Boolean)
    if (nis.length) {
      // 卡片的性格可能是「具体性格」(card.nature) 也可能只选了「性格类别」(card.natureGroup,
      // 比如 hp=生命组 → 沉默/平和/忧郁/粗心/踏实)。点了生命↑ 快捷筛选时两者都该命中 ——
      // 否则只选类别的卡全被滤掉 → 「点击直接全部消失」(用户 2026-12-25)。
      const grp = natureGroups.find((g) => g.key === card.natureGroup)
      const cardNatures = new Set([card.nature, ...(grp ? grp.names : [])].filter(Boolean))
      if (![...cardNatures].some((n) => nis.includes(n))) return false
    }
    return true
  }
  // zoneMatchedPets:每个分区 × 每个形态的「符合该组合的已拥有个体」。
  // 按钮计数(已收集形态数)和卡片点亮都取自这里,保证数字 = 亮卡数。
  const zoneMatchedPets = useMemo(() => {
    const bases = new Set(zoneBook.map((p) => p.base))
    const out = {}
    for (const z of PRESET_ZONES) {
      const map = new Map()
      for (const o of ownedAll) {
        if (!bases.has(o.baseConfId)) continue
        const m = o.medalIds || []
        if (!z.medals.every((id) => m.includes(id))) continue
        const arr = map.get(o.baseConfId)
        if (arr) arr.push(o)
        else map.set(o.baseConfId, [o])
      }
      out[z.key] = map
    }
    return out
  }, [ownedAll, zoneBook])
  const curZone = PRESET_ZONES.find((z) => z.key === activeZone) || null
  const curMatched = curZone ? (zoneMatchedPets[curZone.key] || new Map()) : new Map()
  const curCollected = new Set(curMatched.keys())

  // 已添加的展示卡:[{ key, pet, nature, medals: [name...] }] —— 持久化,离开页面不丢。
  const [cards, setCards] = useStoredJSON(sessionStorage, CARDS_KEY, [], sanitizeCards)
  // 长按拖拽换位:把 fromKey 和 targetKey 在当前**显示顺序**里交换位置
  // (只交换这两张,其余卡位置不变),并清空 cardSorts 切到「手动顺序」。
  // 用显示顺序而不是存储顺序:默认按添加时间↓排时两者相反,按存储下标换会串位。
  const swapCards = useCallback((fromKey, targetKey) => {
    if (!fromKey || !targetKey || fromKey === targetKey) return
    setCards((cur) => {
      const list = cardSorts.length ? sortCards(cur, cardSorts) : cur
      const a = list.findIndex((c) => c.key === fromKey)
      const b = list.findIndex((c) => c.key === targetKey)
      if (a < 0 || b < 0) return cur
      const out = [...list]
      ;[out[a], out[b]] = [out[b], out[a]]
      return out
    })
    setCardSorts([]) // 手动顺序生效
  }, [cardSorts])

  // 长按拖拽换位:120ms 激活,松手交换两张卡
  const { dragFrom, dragOver, onPointerDown: onCardPointerDown } = useCardDrag(swapCards)

  const set = (patch) => setFilter((f) => ({ ...f, ...patch, page: patch.page || 1 }))
  const toggleType = (t) => setFilter((f) => {
    const s = new Set(f.types || [])
    s.has(t) ? s.delete(t) : s.add(t)
    return { ...f, types: [...s], page: 1 }
  })
  const toggleEggGroup = (g) => setFilter((f) => {
    const s = new Set(f.eggGroups || [])
    s.has(g) ? s.delete(g) : s.add(g)
    return { ...f, eggGroups: [...s], eggGroupsExact: [], page: 1 }
  })
  const reset = () => setFilter((f) => ({ page: 1, pageSize: f.pageSize, sort: f.sort, order: f.order }))

  // 卡片上选了「类别」(生命/物攻/…):记下类别 → 卡片底部显示该类别的 5 个性格行(图2)。
  const setCardNatureGroup = (key, groupKey) => setCards((cur) => cur.map((c) => (
    c.key === key ? { ...c, natureGroup: groupKey } : c
  )))

  // 进入「结果视图」。同时入浏览器历史栈,这样浏览器后退(鼠标侧键返回)能回到原界面,
  // 不必非得点「返回自定义展示」按钮(用户 2026-12-25 反馈)。
  const enterResult = (f) => {
    setSavedScroll(window.scrollY)
    setResultParams(f)
    setShowResult(true)
    window.scrollTo(0, 0)
    if (typeof history !== 'undefined' && history.pushState) {
      history.pushState({ csResult: true }, '')
    }
  }
  // 卡片上点某个具体性格:① 高亮它 ② **跳到「我的精灵」列表页**,并带上该卡片规则的筛选:
  //   ⚠️ 用户:不跳转(跳转不好返回)。**在本页**切换到 PetCard 结果视图,带「返回」。
  const pickNatureForCard = (key, name) => {
    setCards((cur) => cur.map((c) => {
      if (c.key !== key) return c
      const gk = natureGroups.find((g) => g.names.includes(name))?.key || c.natureGroup || ''
      return { ...c, nature: name, natureGroup: gk }
    }))
    const card = cards.find((c) => c.key === key)
    if (!card) return
    const p = card.pet || {}
    const f = { search: p.name || '', nature: name }
    for (const m of card.medals || []) {
      if (m === '大块头') f.medalBig = '1'
      else if (m === '小不点') f.medalSmall = '1'
      else if (m === '婉转声') f.medalHigh = '1'
      else if (m === '粗嗓门') f.medalLow = '1'
    }
    enterResult(f)
  }
  // 点卡片立绘 → 看「该卡规则的全部精灵」(形态 + 已选奖牌,不带性格,
  // 这样不用点单个性格只看单个性格的精灵)。
  const openCardRule = (card) => {
    const p = card.pet || {}
    // 按**具体形态**(base)过滤,而不是只按名字:同名不同形态(板板壳/板板壳·蜕皮时的样子)
    // 系别/体型都不同,只按名字会把别的形态的个体也列进来(用户 2026-12-25)。
    // 标题带上形态名:板板壳(蜕皮时的样子)。
    const f = { search: p.name || '', base: p.base || 0, form: p.form || '' }
    for (const m of card.medals || []) {
      if (m === '大块头') f.medalBig = '1'
      else if (m === '小不点') f.medalSmall = '1'
      else if (m === '婉转声') f.medalHigh = '1'
      else if (m === '粗嗓门') f.medalLow = '1'
    }
    enterResult(f)
  }
  // 返回:关掉结果视图,并回到刚才的滚动位置。
  // 若历史栈上是我们 pushState 进去的(csResult),就走 history.back() 让栈同步;
  // popstate 监听会统一把 showResult 关掉。没有 csResult 状态时直接关。
  const closeResult = () => {
    if (typeof history !== 'undefined' && history.state && history.state.csResult) {
      history.back()
      return
    }
    setShowResult(false)
    setResultParams(null)
    setTimeout(() => window.scrollTo(0, savedScroll), 0)
  }
  // 浏览器后退(鼠标侧键/Alt+←)→ 回到进入结果视图前的界面。
  useEffect(() => {
    const onPop = () => {
      const st = typeof history !== 'undefined' ? history.state : null
      if (!(st && st.csResult)) {
        setShowResult(false)
        setResultParams(null)
        setTimeout(() => window.scrollTo(0, savedScroll), 0)
      }
    }
    window.addEventListener('popstate', onPop)
    return () => window.removeEventListener('popstate', onPop)
  }, [savedScroll])

  // 点结果区一只:加入展示区(自动带上体型/嗓音奖牌,**同维度只留一个**)。
  const addCard = (p) => {
    const auto = []
    for (const m of p.sizeMedals || []) {
      if (!sizeMedals.some((x) => x.name === m.name)) continue
      const dim = SIZE_RULES.find((x) => x.n === m.name)?.k
      const clash = dim && SIZE_RULES.filter((x) => x.k === dim)
        .some((x) => x.n !== m.name && auto.includes(x.n))
      if (!clash) auto.push(m.name)
      if (auto.length >= 2) break
    }
    setCards((cur) => [...cur, {
      key: Date.now() + '-' + p.gid,
      addedAt: Date.now(), // 默认按添加时间排序用
      pet: p,
      // 性格默认**不预填** —— 按钮显示「选择性格」,等用户点开选类别(用户要求)。
      nature: '',
      natureGroup: '',
      medals: auto,
    }])
  }
  const removeCard = (key) => setCards((cur) => cur.filter((c) => c.key !== key))
  // 05 一键添加多组别精灵卡牌:把一批形态(比如某蛋组的所有形态)一次性加成卡。
  // 已存在于 cards 里的同 base 卡片跳过(不重复加)。返回实际添加了多少张。
  // 可带默认规则:选中的性格维度 → 新卡 natureGroup;选中的奖牌 → 新卡 medals。
  const addCardsBatch = (pets, { natureGroup = '', medals = [] } = {}) => {
    let added = 0
    setCards((cur) => {
      const have = new Set(cur.map((c) => (c.pet && c.pet.base)))
      const next = [...cur]
      for (const p of pets) {
        if (!p || have.has(p.base)) continue
        have.add(p.base)
        next.push({
          key: Date.now() + '-' + p.gid + '-' + added,
          addedAt: Date.now() + added,
          pet: p,
          nature: '',
          natureGroup,
          medals: [...medals],
        })
        added++
      }
      return next
    })
    return added
  }
  // 05「一键添加多组别精灵卡牌」:按 batchSel(系别 / 蛋组 / 性格维度 / 奖牌)过滤 bookFirsts,
  // 同维度 OR、跨维度 AND(用户 2026-12-25)。性格维度没有形态级数据 → 作为新卡的
  // natureGroup 预填(选了哪个维度就设哪个);奖牌同理 → 新卡 medals 预填(四枚可全选)。
  const runBatchAdd = () => {
    const ts = batchSel.types || []
    const es = batchSel.eggs || []
    const nks = batchSel.natures || []
    const ms = batchSel.medals || []
    if (!ts.length && !es.length && !nks.length && !ms.length) return
    const pets = bookFirsts.filter((p) => {
      if (ts.length && !ts.some((t) => (p.types || []).includes(t))) return false
      if (es.length && !es.some((g) => (p.eggGroups || []).includes(g))) return false
      return true
    })
    const ng = nks[0] || ''
    // 新卡直接带默认性格组/奖牌。
    addCardsBatch(pets, { natureGroup: ng, medals: ms })
    if (ng || ms.length) {
      // 给「本次筛选条件命中的」卡的 natureGroup / medals 预填(该卡还没设时)。
      // 不限于「本次新加的」—— 之前已加的同一批卡也补上(用户可能先加了卡、再选性格组/奖牌)。
      const bases = new Set(pets.map((p) => p.base))
      setCards((cur) => cur.map((c) => {
        if (!bases.has(c.pet && c.pet.base)) return c
        let next = c
        if (ng && !c.natureGroup) next = { ...next, natureGroup: ng }
        if (ms.length) {
          const merged = [...(next.medals || [])]
          for (const m of ms) if (!merged.includes(m)) merged.push(m)
          if (merged.length !== (next.medals || []).length) next = { ...next, medals: merged }
        }
        return next
      }))
    }
  }

  // 奖牌同维度互斥:大块头/小不点二选一,婉转声/粗嗓门二选一,最多 2 枚
  // (用户 2026-12-25:「奖牌不能多选四个,只能相应的两个」)。
  const toggleCardMedal = (key, name) => setCards((cur) => cur.map((c) => {
    if (c.key !== key) return c
    if (c.medals.includes(name)) {
      return { ...c, medals: c.medals.filter((x) => x !== name) }
    }
    const dim = SIZE_RULES.find((m) => m.n === name)?.k
    const sameDim = dim ? SIZE_RULES.filter((m) => m.k === dim).map((m) => m.n) : []
    const kept = c.medals.filter((x) => !sameDim.includes(x))
    return { ...c, medals: [...kept, name] }
  }))

  // 按维度分组的性格(每组 5 个,组头带维度图标)。
  const natureGroups = useMemo(() => {
    const g = {}
    for (const row of (nameOpts && nameOpts.nature) || []) {
      for (const n of row || []) {
        if (!n) continue
        const st = natureStat(nameOpts.nature, n)
        const key = st || '_other'
        if (!g[key]) g[key] = []
        if (!g[key].includes(n)) g[key].push(n)
      }
    }
    const order = ['hp', 'attack', 'spAttack', 'defense', 'spDefense', 'speed', '_other']
    return order.filter((k) => g[k] && g[k].length).map((k) => ({
      key: k,
      label: k === '_other' ? '其他' : STAT_NAMES[k],
      names: g[k],
    }))
  }, [nameOpts])

  const pets = data.pets || []

  // 「点性格 → 本页结果视图」:列出「该卡片规则 + 该性格」的已拥有精灵(PetCard)。
  //   不跳页(跳页不好返回)。顶部「← 返回」回到上去的位置(savedScroll)。
  const resultPets = useMemo(
    () => (resultParams
      ? ownedAll.filter((o) => {
        // 有 base 时按具体形态精确过滤(同名不同形态分开);没 base 时退回按名字。
        if (resultParams.base) {
          if (o.baseConfId !== resultParams.base) return false
        } else if (resultParams.search && o.species !== resultParams.search) return false
        if (resultParams.nature && o.nature !== resultParams.nature) return false
        if (resultParams.medalBig === '1' && !(o.medalIds || []).includes(1001)) return false
        if (resultParams.medalSmall === '1' && !(o.medalIds || []).includes(1002)) return false
        if (resultParams.medalHigh === '1' && !(o.medalIds || []).includes(1026)) return false
        if (resultParams.medalLow === '1' && !(o.medalIds || []).includes(1025)) return false
        return true
      })
      : []),
    [resultParams, ownedAll],
  )
  const [resultDetailGid, setResultDetailGid] = useState(null)
  // 结果视图的多选排序(与「我的精灵」同一套 SORTS):把 sort key 映射到宠物字段。
  const sortedResultPets = useMemo(() => {
    if (!resultSorts || resultSorts.length === 0) return resultPets
    const val = (p, k) => {
      if (k === 'weight') return p.weightPct ?? 0
      if (k === 'height') return p.heightPct ?? 0
      if (k === 'boxpos') return 0
      return p[k] ?? 0
    }
    const out = [...resultPets]
    out.sort((a, b) => {
      for (const s of resultSorts) {
        const d = val(a, s.sort) - val(b, s.sort)
        if (d !== 0) return s.order === 'desc' ? -d : d
      }
      return 0
    })
    return out
  }, [resultPets, resultSorts])

  if (showResult) {
    return (
      <div className="cs-result-page">
        <div className="cs-result-head">
          <button type="button" className="btn small" onClick={closeResult}>← 返回自定义展示</button>
          <h2 className="cs-result-title">
            {[resultParams?.form
              ? `${resultParams?.search}（${resultParams.form}）`
              : resultParams?.search, resultParams?.nature,
              resultParams?.medalBig === '1' ? '大块头' : '',
              resultParams?.medalSmall === '1' ? '小不点' : '',
              resultParams?.medalHigh === '1' ? '婉转声' : '',
              resultParams?.medalLow === '1' ? '粗嗓门' : ''].filter(Boolean).join(' · ')}
          </h2>
          <SortPicker className="cs-picker-sort" value={resultSorts} onChange={setResultSorts} />
          <span className="muted">共 {resultPets.length} 只</span>
        </div>
        {sortedResultPets.length === 0
          ? <div className="empty">没有符合条件的精灵</div>
          : <PetGallery pets={sortedResultPets} selected={resultDetailGid}
              itemProps={(p) => ({ onClick: () => setResultDetailGid(p.gid) })} />}
        {resultDetailGid && (
          <PetDetailModal gid={resultDetailGid} onClose={() => setResultDetailGid(null)} />
        )}
      </div>
    )
  }

  return (
    <div className="cs-showcase-root">
    <div className="cs2-layout">
      {/* 顶层搜索条:搜**已添加的展示卡**(用户:这个是搜已添加的卡片,不是什么图鉴)。
          只筛下面的卡片列表,不改图鉴选择器。 */}
      <div className="cs2-topbar">
        <input className="input cs2-search" placeholder="搜索已添加的卡片"
          value={cardSearch}
          onChange={(e) => setCardSearch(e.target.value)} />
        <SortPicker className="cs-picker-sort" value={cardSorts} onChange={setCardSorts}
          options={CARD_SORTS} />
        <span className="muted">已添加 {cards.length} 张</span>
        {/* 「添加自定义规则卡片」:点它 = 打开**全图鉴**形态选择器。 */}
        <button type="button" className="btn cs2-add-rule" onClick={() => setBookOpen(true)}>
          + 添加自定义规则卡片
        </button>
      </div>
      <FilterPanel
        filter={filter} options={{ ...options, natureMatrix: nameOpts.nature }} total={data.total}
        collapsed={collapsed} onClose={() => setCollapsed(true)}
        set={set} toggleType={toggleType} toggleEggGroup={toggleEggGroup} reset={reset}
        onlyTypeEgg={!!curZone}
        compactCustom={!curZone}
      >
        {/* 位置示意图(BoxMap)已移除(用户 2026-12-25:图1红框这个模块去除)。
            自定义展示页侧栏不再放大世界队伍/盒子示意图。 */}
      </FilterPanel>

      {/* 右:结果区 + 展示卡 */}
      <section className="cs2-cards">
        <div className="cs2-cards-head">
          <h2 className="cs2-title"><IconPaw size={18} /> 自定义展示</h2>
          <span className="muted">已添加 {cards.length} 张</span>
        </div>

        {/* 功能区:占第一格,四个预设分区(大婉/大粗/小婉/小粗) + 收集进度。
            默认不点 = 自定义分区;点某个分区显示该分区的图鉴收集看板,再点返回。 */}
        <div className="cs-zone-bar">
          <div className="cs-zone-btns">
            {PRESET_ZONES.map((z) => {
              const got = (zoneMatchedPets[z.key] || new Map()).size
              // 分区文案换成对应的两枚奖牌图标(用户 2026-12-25:「大婉分区文案换成
              // 大块头+婉转声的图标」) —— 大婉 = 大块头+婉转声,大粗 = 大块头+粗嗓门,…
              // 奖牌图标从 sizeMedals(带 icon)里查;查不到回落到 name 的文字。
              const zMedals = z.medals
                .map((id) => sizeMedals.find((m) => m.id === id))
                .filter(Boolean)
              return (
                <button key={z.key} type="button"
                  className={'cs-zone-btn' + (activeZone === z.key ? ' on' : '')}
                  onClick={() => setActiveZone(activeZone === z.key ? '' : z.key)}
                  title={zMedals.map((m) => m.name).join(' + ') || z.label}>
                  <span className="cs-zone-label cs-zone-label-ic">
                    {zMedals.length
                      ? zMedals.map((m) => (
                        m.icon
                          ? <img key={m.id || m.name} src={imgURL(m.icon)} alt={m.name} className="cs-zone-medal-ic" />
                          : <span key={m.name}>{m.name}</span>
                      ))
                      : z.label}
                  </span>
                  <span className="cs-zone-num">{got}<span className="cs-zone-total">/{zoneBook.length}</span></span>
                </button>
              )
            })}
          </div>
          {curZone && (
            <div className="cs-zone-progress">
              <span>{curZone.label} 收集进度</span>
              <div className="cs-zone-track">
                <div className="cs-zone-fill" style={{ width: `${zoneBook.length ? curCollected.size / zoneBook.length * 100 : 0}%` }} />
              </div>
              <span className="muted">{curCollected.size} / {zoneBook.length}</span>
            </div>
          )}
        </div>

        {/* 05 一键添加多组别精灵卡牌 —— 用户 2026-12-25:「将05统一拎出来放到红框这边,
            里面加个属性选项,这个功能弄成多选然后加个按钮一键添加,不要点了单个选项直接全部出来」。
            三组多选:系别(属性) / 蛋组 / 性格维度;「一键添加」按钮才真正批量加。
            同维度 OR、跨维度 AND。 (只在自定义视图显示) */}
        {!curZone && (
          <div className={'cs-batch-add' + (batchCollapsed ? ' collapsed' : '')}>
            <div className="cs-batch-head">
              <b>一键添加多组别精灵卡牌</b>
              <span className="muted">同维度任一 · 跨维度同时满足</span>
              <span className="cs-batch-right">
                {/* 「清空」(原在「自定义展示」标题旁)挪到这里(用户 2026-12-25)。
                    始终渲染(无卡时 disabled)—— 不因 cards.length 变化而消失/挪位
                    (用户:「清空点击了按钮直接消失了」「清空按钮也不要变化位置」)。 */}
                <button type="button" className="btn small cs-batch-clear"
                  disabled={cards.length === 0}
                  onClick={() => setCards([])}>清空</button>
                {/* 「一键添加」始终渲染(折叠时也在) —— 否则展开/收起时右侧组宽度变化,
                    折叠按钮会左右跳(用户:「展开和收起点击后像素有偏移」)。 */}
                <button type="button" className="btn primary small cs-batch-go"
                  disabled={!batchSel.types.length && !batchSel.eggs.length && !batchSel.natures.length && !batchSel.medals.length}
                  onClick={runBatchAdd}>一键添加</button>
                <button type="button" className="btn small cs-batch-fold"
                  onClick={() => setBatchCollapsed((v) => !v)}>
                  {batchCollapsed ? '展开 ▾' : '收起 ▴'}
                </button>
              </span>
            </div>
            {!batchCollapsed && (<>
            <div className="cs-batch-row">
              <span className="cs-batch-lb">系别</span>
              <div className="chips">
                {ALL_TYPES.map((t) => (
                  <span key={t}
                    className={'chip' + ((batchSel.types || []).includes(t) ? ' on' : '')}
                    onClick={() => setBatchSel((s) => {
                      const has = (s.types || []).includes(t)
                      return { ...s, types: has ? s.types.filter((x) => x !== t) : [...(s.types || []), t] }
                    })}>
                    <InlineIcon src={icons.type && icons.type[t]} className="chip-ic" alt="" />{t}
                  </span>
                ))}
              </div>
            </div>
            <div className="cs-batch-row">
              <span className="cs-batch-lb">蛋组</span>
              <div className="chips">
                {/* 去掉「无蛋组」(用户 2026-12-25:「多了一个无蛋组,这个去除」) ——
                    ALL_EGG_GROUPS 末尾带「未发现」(显示名「无蛋组」),它不是可孵蛋组。 */}
                {ALL_EGG_GROUPS.filter(({ value }) => value !== EGG_GROUP_UNKNOWN).map(({ value, label }) => (
                  <span key={value}
                    className={'chip chip-egg' + ((batchSel.eggs || []).includes(value) ? ' on' : '')}
                    onClick={() => setBatchSel((s) => {
                      const has = (s.eggs || []).includes(value)
                      return { ...s, eggs: has ? s.eggs.filter((x) => x !== value) : [...(s.eggs || []), value] }
                    })}>
                    {label}
                  </span>
                ))}
              </div>
            </div>
            <div className="cs-batch-row">
              <span className="cs-batch-lb">奖牌</span>
              <div className="chips">
                {/* 奖牌:同维度互斥(大块头/小不点二选一、婉转声/粗嗓门二选一,最多 2 枚)——
                    用户 2026-12-25:「奖牌不能多选四个,只能相应的两个」。 */}
                {sizeMedals.map((m) => (
                  <span key={m.id || m.name}
                    className={'chip' + ((batchSel.medals || []).includes(m.name) ? ' on' : '')}
                    onClick={() => setBatchSel((s) => {
                      const cur = s.medals || []
                      if (cur.includes(m.name)) return { ...s, medals: cur.filter((x) => x !== m.name) }
                      const dim = SIZE_RULES.find((x) => x.n === m.name)?.k
                      const sameDim = dim ? SIZE_RULES.filter((x) => x.k === dim).map((x) => x.n) : []
                      return { ...s, medals: [...cur.filter((x) => !sameDim.includes(x)), m.name] }
                    })}>
                    {m.icon && <img src={imgURL(m.icon)} alt="" className="chip-ic" />}{m.name}
                  </span>
                ))}
              </div>
            </div>
            <div className="cs-batch-row">
              <span className="cs-batch-lb">性格</span>
              <div className="chips">
                {/* 性格单选(用户 2026-12-25:「性格只能选一个」) —— 点一个替换,再点同一个取消。 */}
                {natureGroups.map((g) => (
                  <span key={g.key}
                    className={'chip' + ((batchSel.natures || []).includes(g.key) ? ' on' : '')}
                    onClick={() => setBatchSel((s) => {
                      const has = (s.natures || []).includes(g.key)
                      return { ...s, natures: has ? [] : [g.key] }
                    })}>
                    <StatIcon statKey={g.key} className="chip-ic" />{g.label}
                  </span>
                ))}
              </div>
            </div>
            </>)}
          </div>
        )}

        {curZone ? (
          <div className="cs2-card-list">
            {zoneBookFiltered.map((p) => {
              const matched = curMatched.get(p.base) || []
              const medalNames = curZone.medals
                .map((id) => sizeMedals.find((m) => m.id === id)?.name || MEDAL_NAME_BY_ID[id])
                .filter(Boolean)
              const zcard = {
                key: 'zone-' + curZone.key + '-' + p.base,
                pet: p,
                medals: medalNames,
                nature: '',
                natureGroup: '',
              }
              return (
                <ShowCard
                  key={zcard.key}
                  card={zcard}
                  locked
                  sizeMedals={sizeMedals}
                  natureGroups={natureGroups}
                  match={matched.length
                    ? { pets: matched, medals: new Set(medalNames), natures: new Set(), active: true }
                    : null}
                  enrich={ownedAll.find((o) => o.baseConfId === p.base) || null}
                  bookPets={bookPets}
                  onOpenRule={openCardRule}
                />
              )
            })}
          </div>
        ) : (
        <div className="cs2-card-list" onPointerDown={onCardPointerDown}>
          {(cardSorts.length ? sortCards(cards, cardSorts) : cards)
            .filter((c) => {
              // 左侧「系别/蛋组」筛选对自定义卡也生效(用户 2026-12-25:自定义卡时左边筛选要起作用)
              if (!matchTypeEggFilter(c.pet || {})) return false
              if (!matchCardRuleFilter(c)) return false
              const q = cardSearch.trim()
              if (!q) return true
              const p = c.pet || {}
              return (p.name || '').includes(q) || (p.species || '').includes(q)
            })
            .map((c) => (
            <ShowCard
              key={c.key}
              card={c}
              dragging={dragFrom === c.key}
              sizeMedals={sizeMedals}
              natureGroups={natureGroups}
              match={cardMatch(c, ownedAll, sizeMedals)}
              enrich={ownedAll.find((o) => o.baseConfId === (c.pet && c.pet.base)) || null}
              bookPets={bookPets}
              onPickMedal={(name) => toggleCardMedal(c.key, name)}
              onPickGroup={(gk) => setCardNatureGroup(c.key, gk)}
              onPickNature={(name) => pickNatureForCard(c.key, name)}
              onRemove={() => removeCard(c.key)}
              onPick={() => openPicker('')}
              onOpenRule={openCardRule}
              dragOver={dragOver === c.key}
            />
            ))}
          {cards.length > 0 && cardSearch.trim() &&
            cards.filter((c) => {
              const p = c.pet || {}
              const q = cardSearch.trim()
              return (p.name || '').includes(q) || (p.species || '').includes(q)
            }).length === 0 && <div className="muted">没有匹配的卡片</div>}
        </div>
        )}
        {/* 精灵挑选**下拉气泡**(浮层):挂在圆环加号下方,不把卡片区往下顶。
            点遮罩 / 选完 / Esc 都关掉(用户:卡片多了不能一直往下翻)。 */}
        {pickerOpen && (
          <div className="cs-picker-mask" onClick={closePicker}>
            <div className="cs-picker-pop" onClick={(e) => e.stopPropagation()}>
              <div className="cs-picker-head">
                <input className="input cs-picker-search" placeholder="搜索昵称 / 种类"
                  autoFocus value={pickSearch}
                  onChange={(e) => setPickSearch(e.target.value)} />
                <SortPicker className="cs-picker-sort" value={pickSorts} onChange={setPickSorts} />
                {pickNature && (
                  <span className="cs-picker-nature">
                    性格: {pickNature}
                    <button type="button" onClick={() => setPickNature('')} title="清除性格筛选">×</button>
                  </span>
                )}
                <span className="muted">共 {pickData.total || 0} 只 · 点一下加入</span>
                <button type="button" className="btn small" onClick={closePicker}>收起</button>
              </div>
              <div className="cs2-grid">
                {(pickData.pets || []).map((p) => {
                  const img = p.image && (p.image.head || p.image.bigHead)
                  return (
                    <button key={p.gid} type="button" className="cs2-pick"
                      onClick={() => { addCard(p); closePicker() }}
                      title={`${p.name || p.species} Lv.${p.level}`}>
                      <span className="cs2-pick-img">
                        {img ? <img src={imgURL(img)} alt="" loading="lazy" /> : <span>?</span>}
                      </span>
                      <span className="cs2-pick-name">{p.name || p.species}</span>
                      <span className="cs2-pick-sub">Lv.{p.level}{p.nature ? ' · ' + p.nature : ''}</span>
                    </button>
                  )
                })}
                {(pickData.pets || []).length === 0 && !pickLoading && <div className="muted">没有匹配的宠物</div>}
              </div>
            </div>
          </div>
        )}
        {/* 全图鉴选择器(「+ 添加自定义规则卡片」打开):列**全图鉴**的形态,
            不是已获得的宠物。点一个 → 加一张展示卡。 */}
        {bookOpen && (
          <div className="cs-picker-mask" onClick={() => setBookOpen(false)}>
            <div className="cs-picker-pop" onClick={(e) => e.stopPropagation()}>
              <div className="cs-picker-head">
                <input className="input cs-picker-search" placeholder="搜索图鉴形态名"
                  autoFocus value={bookSearch}
                  onChange={(e) => setBookSearch(e.target.value)} />
                <SortPicker className="cs-picker-sort" value={bookSorts} onChange={setBookSorts}
                  options={BOOK_SORTS} />
                {/* 分区:普通形态 / 异色 —— 异色只列有专属异色图的形态(用户 2026-12-25)。 */}
                <div className="cs-book-tabs" role="tablist">
                  <button type="button" role="tab" aria-selected={bookTab !== 'shiny'}
                    className={'cs-book-tab' + (bookTab !== 'shiny' ? ' on' : '')}
                    onClick={() => setBookTab('normal')}>普通形态</button>
                  <button type="button" role="tab" aria-selected={bookTab === 'shiny'}
                    className={'cs-book-tab' + (bookTab === 'shiny' ? ' on' : '')}
                    onClick={() => setBookTab('shiny')}>异色</button>
                </div>
                <span className="muted">共 {
                  bookTab === 'shiny' ? bookFirsts.filter((p) => p.hasShiny).length : bookFirsts.length
                } 形态 · 点一下加入</span>
                <button type="button" className="btn small" onClick={() => setBookOpen(false)}>收起</button>
              </div>
              <div className="cs2-grid">
                {sortBookPets(bookFirsts
                  .filter((p) => (bookTab === 'shiny' ? p.hasShiny : true))
                  .filter((p) => !bookSearch || (p.name || '').includes(bookSearch)), bookSorts)
                  .map((p) => {
                    const img = bookTab === 'shiny'
                      ? (p.shinyImage && p.shinyImage.head)
                      : (p.image && p.image.head)
                    // 异色分区:加入的卡片 pet 要带 shiny=true、图换成异色图
                    const petForCard = bookTab === 'shiny'
                      ? { ...p, shiny: true, image: p.shinyImage || p.image }
                      : p
                    return (
                      <button key={p.gid + (bookTab === 'shiny' ? '-s' : '')} type="button" className="cs2-pick"
                        onClick={() => { addCard(petForCard); setBookOpen(false) }}
                        title={`${p.name}${p.book ? ' · #' + p.book : ''}${bookTab === 'shiny' ? ' · 异色' : ''}`}>
                        <span className="cs2-pick-img">
                          {img ? <img src={imgURL(img)} alt="" loading="lazy" /> : <span>?</span>}
                        </span>
                        <span className="cs2-pick-name">{p.name}{bookTab === 'shiny' ? ' · 异色' : ''}</span>
                        <span className="cs2-pick-sub">{p.book ? '#' + p.book : ''}</span>
                      </button>
                    )
                  })}
              </div>
            </div>
          </div>
        )}
      </section>
    </div>
    </div>
  )
}


// ShowCard:一张展示卡(按用户设计稿布局)。
//
//   顶部  精灵大图 + 系别
//   中部  奖牌:未选 → 「添加奖牌」下拉;已选 → 奖牌盒(hover 出现 +)
//   底部  性格下拉(按加成维度分组,该精灵性格那组高亮)
//
// 奖牌 / 性格的选择都是**下拉框**(挂在触发按钮下方,像筛选面板那种),
// 不再是居中弹层 —— 用户:别让我把鼠标移到屏幕中间去选。
function ShowCard({ card, sizeMedals, natureGroups, match, enrich, bookPets,
  onPickMedal, onPickGroup, onPickNature, onRemove, onPick, onOpenRule,
  dragging, dragOver, locked = false }) {
  const [medalOpen, setMedalOpen] = useState(false)
  const [natureOpen, setNatureOpen] = useState(false)
  const rootRef = useRef(null)
  // Esc / 点外部 关闭下拉
  useEffect(() => {
    if (!medalOpen && !natureOpen) return undefined
    const onKey = (e) => {
      if (e.key === 'Escape') { setMedalOpen(false); setNatureOpen(false) }
    }
    const onDown = (e) => {
      if (rootRef.current && !rootRef.current.contains(e.target)) {
        setMedalOpen(false); setNatureOpen(false)
      }
    }
    window.addEventListener('keydown', onKey)
    document.addEventListener('mousedown', onDown)
    return () => {
      window.removeEventListener('keydown', onKey)
      document.removeEventListener('mousedown', onDown)
    }
  }, [medalOpen, natureOpen])
  // 空卡(还没选精灵):同一套结构,只是没有精灵图 / 属性 / 奖牌 / 性格。
  const p = card.pet || {}
  // 卡片立绘:**优先后端下发的普通形态立绘**(pet-book 的 portraitSmall,shiny=false)。
  // ⚠️ 不要用 enrich(仓库里同形态的那只)补立绘 —— 它若是异色个体,卡片就显示成异色
  //    (用户 2026-12-21:「自定义的卡只有有精灵是异色,那就是异色」)。
  //    系别(types)仍可从 enrich 补(形态固定,与个体配色无关)。
  //    旧卡(sessionStorage)可能没后端立绘,此时从 bookPets 找同 base 的普通立绘兜底。
  const bookPeer = bookPets.find((x) => x.base === p.base)
  const img = (p.image && p.image.portraitSmall) ? p.image
    : (bookPeer && bookPeer.image) || (p.image && p.image.head ? { head: p.image.head, portraitSmall: p.image.head } : null)
  const portrait = img && (img.portraitSmall || img.bigHead || img.head)
  const types = (p.types && p.types.length) ? p.types : ((enrich && enrich.types) || [])
  const typeIcons = (p.typeIcons && p.typeIcons.length) ? p.typeIcons : ((enrich && enrich.typeIcons) || [])
  const chosen = card.medals.map((n) => sizeMedals.find((m) => m.name === n)).filter(Boolean)
  const petNature = p.nature || ''
  const petStat = natureGroups.find((g) => g.names.includes(petNature))?.key || ''
  // 卡片当前选中的性格类别(选完类别才在卡上显示该类别的 5 个性格 —— 图2)。
  const groupKey = card.natureGroup || ''
  const curGroup = natureGroups.find((g) => g.key === groupKey) || null
  // 「点亮」:按「已拥有宠物里匹配卡片规则的」来亮(用户:卡片默认是灰的,
  //   检测到已有精灵 → 精灵图标亮;有命中奖牌 → 那枚奖牌亮;有命中性格 → 那个性格亮)。
  const hit = match || { pets: [], medals: new Set(), natures: new Set(), active: false }
  const lit = hit.pets.length > 0          // 精灵图标(大图)亮

  const medalChips = (
    <div className="cs-medal-pop">
      {sizeMedals.map((m) => (
        <button key={m.id} type="button"
          className={'cs-chip' + (card.medals.includes(m.name) ? ' on' : '')}
          onClick={() => onPickMedal(m.name)}>
          {m.icon && <img src={imgURL(m.icon)} alt="" />}{m.name}
        </button>
      ))}
    </div>
  )

  return (
    <div className={'cs-card' + (dragging ? ' cs-dragging' : '')
      + (dragOver && !dragging ? ' cs-drag-over' : '') + (locked ? ' cs-card-locked' : '')}
      data-key={card.key} ref={rootRef} title={locked ? undefined : '长按卡片可调换位置'}>
      {!locked && (
        <button className="cs-card-x" onClick={onRemove} aria-label="移除"><IconClose size={14} /></button>
      )}

      {/* 顶部:系别(左上角)在上,精灵大图居中在下 —— 按图2 的顺序。空卡没有这一段。 */}
      {card.pet && <div className="cs-mod1">
        <div className="cs-types">
          {types.slice(0, 2).map((t, i) => (
            <span key={i} className={'cs-type ' + (i === 0 ? 'cs-type-main' : 'cs-type-sub') + ' ' + (lit ? 'cs-lit' : 'cs-dim')}>
              {typeIcons[i] && <img src={imgURL(typeIcons[i])} alt="" />}{t}
            </span>
          ))}
        </div>
        <div className="cs-portrait">
          {portrait
            ? <button type="button" className="cs-portrait-btn" onClick={() => onOpenRule && onOpenRule(card)}
                title="点击看这张卡规则的全部精灵">
                <img src={imgURL(portrait)} alt={p.species} draggable={false}
                  className={lit ? 'cs-lit' : 'cs-dim'} />
              </button>
            : <span className="cs-portrait-ph">无图</span>}
        </div>
      </div>}

      {/* 模块二:干预设置区。 */}
      <div className="cs-mod2">
        {/* ① 圆环 + 大加号 = 添加精灵(只在空卡上)。 */}
        {!card.pet && (
          <button type="button" className="cs-ring-btn" onClick={() => onPick && onPick()}
            title="添加精灵:点击选择精灵">
            <span className="cs-ring">
              <svg viewBox="0 0 24 24" width="56" height="56" fill="none" stroke="currentColor"
                strokeWidth="1.2" strokeLinecap="round" aria-hidden="true">
                <path d="M12 4v16M4 12h16" />
              </svg>
            </span>
          </button>
        )}

        {/* ② 奖牌:未选 → 「添加奖牌」下拉;已选 → 奖牌盒(hover 才出小 +)。
            选了奖牌之后大按钮**不再显示**(悬停 + 就能再加,不用两个入口)。 */}
        <div className="cs-drop">
          {locked ? (
            <div className="cs-medal-box">
              {chosen.map((m) => (
                <span key={m.id}
                  className={'cs-medal' + (hit.medals.has(m.name) ? ' cs-lit' : ' cs-dim')}>
                  {m.icon ? <img src={imgURL(m.icon)} alt={m.name} /> : <span>{m.name}</span>}
                </span>
              ))}
            </div>
          ) : chosen.length === 0 ? (
            <button type="button" className={'cs-drop-btn cs-big-btn' + (medalOpen ? ' open' : '')}
              disabled={!card.pet}
              onClick={() => { if (card.pet) setMedalOpen((v) => !v) }}>
              <span className="cs-big-btn-txt">添加奖牌</span>
            </button>
          ) : (
            <div className="cs-medal-box">
              {chosen.map((m) => (
                <span key={m.id}
                  className={'cs-medal cs-medal-clickable' + (hit.medals.has(m.name) ? ' cs-lit' : ' cs-dim')}
                  title={`取消「${m.name}」`}
                  onClick={() => onPickMedal(m.name)}>
                  {m.icon ? <img src={imgURL(m.icon)} alt={m.name} /> : <span>{m.name}</span>}
                </span>
              ))}
              <button type="button" className="cs-medal-add" onClick={() => setMedalOpen((v) => !v)}
                title="添加奖牌">
                <svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor"
                  strokeWidth="2" strokeLinecap="round" aria-hidden="true">
                  <path d="M12 5v14M5 12h14" />
                </svg>
              </button>
            </div>
          )}
          {!locked && medalOpen && <div className="cs-drop-menu">{medalChips}</div>}
        </div>

        {/* ③ 性格:默认按钮「选择性格」;点开先选**类别**,选了类别后卡上直接显示
            该类别的 5 个性格一行(图2,行首的维度图标可点开重选类别)。 */}
        {!locked && <div className="cs-drop">
          {!curGroup && (
            <button type="button" className={'cs-drop-btn cs-big-btn cs-big-btn-sm' + (natureOpen ? ' open' : '')}
              disabled={!card.pet}
              onClick={() => { if (card.pet) setNatureOpen((v) => !v) }}>
              <span className="cs-big-btn-txt">{card.nature || '选择性格'}</span>
            </button>
          )}
          {natureOpen && (
            <div className="cs-drop-menu cs-drop-menu-nature">
              {/* 先选类别(六个维度) */}
              <div className="cs-nat-cats">
                {natureGroups.map((g) => (
                  <button key={g.key} type="button"
                    className={'cs-nat-cat' + (g.key === groupKey ? ' on' : '')}
                    onClick={() => {
                      if (onPickGroup) onPickGroup(g.key)
                      setNatureOpen(false)
                    }}>
                    <span className="cs-nat-group-ic">
                      {g.key !== '_other' && <StatIcon statKey={g.key} />}
                    </span>
                    <span>{g.label}</span>
                  </button>
                ))}
              </div>
            </div>
          )}
          {/* 选了类别后:卡上直接显示该类别的 5 个性格一行(图2)。
              行首维度图标 = 重选类别入口。 */}
          {curGroup && !natureOpen && (
            <div className="cs-nat-line">
              {/* 图标 + 5 个名字**包成一个组**再整体居中(用户:包起来再居中不就对齐了)。 */}
              <div className="cs-nat-line-in">
                <button type="button" className="cs-nat-line-ic" onClick={() => setNatureOpen(true)}
                  title="换一类性格">
                  {curGroup.key !== '_other' && <StatIcon statKey={curGroup.key} />}
                </button>
                {curGroup.names.map((n) => (
                  <button key={n} type="button"
                    className={'cs-nat-name' + (n === card.nature ? ' on' : '')
                      + (hit.natures.has(n) ? ' cs-lit' : ' cs-dim')}
                    onClick={() => { if (onPickNature) onPickNature(n) }}
                    title={`查看「${n}」性格的精灵`}>{n}</button>
                ))}
              </div>
            </div>
          )}
        </div>}
      </div>
    </div>
  )
}

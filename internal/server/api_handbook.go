package server

import (
	"net/http"
	"sort"

	"github.com/zxsos/rocom-go/internal/gamedata"
)

// glassBookItem 是炫彩图鉴页按品种聚合的一条记录:该品种抓到过的全部炫彩变体
// (普通/隐藏各一个列表,value 已去重并保序)。
type glassBookItem struct {
	Base   uint32  `json:"base"`   // 品种 pet_base_id
	Name   string  `json:"name"`   // 品种名(petbase,未知时为空)
	Book   uint32  `json:"book"`   // 图鉴编号(排序用)
	Head   string  `json:"head"`   // 小头像 /img/<此路径>(未知时为空)
	Stage  uint32  `json:"stage"`  // 进化阶段(分享图「只取最高形态」判定用)
	Evo    uint32  `json:"evo"`    // 进化链分组 id(0=单形态无链;同链共享,见 gamedata.PetBaseInfo)
	Common []int32 `json:"common"` // 普通炫彩 glass_value 列表(空=无)
	Hidden []int32 `json:"hidden"` // 隐藏炫彩 glass_value 列表(空=无)
}

// handleHandbookGlasses 返回本账号图鉴炫彩收集(按品种聚合,图鉴号升序)。
// 数据来自登录包 PlayerPetInfo.pet_handbook(见 pet.ParseHandbookGlasses)。
func (s *Server) handleHandbookGlasses(w http.ResponseWriter, r *http.Request) {
	records, err := s.store.For(s.acct(r)).ListHandbookGlasses()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	items := map[uint32]*glassBookItem{}
	for _, rec := range records {
		it := items[rec.PetBaseID]
		if it == nil {
			it = &glassBookItem{Base: rec.PetBaseID, Common: []int32{}, Hidden: []int32{}}
			if b, ok := s.db.PetBase(rec.PetBaseID); ok {
				it.Name = b.Name
				it.Book = b.Book
				it.Stage = b.Stage
				it.Evo = b.Evo
			}
			it.Head = s.db.PetImageByBase(rec.PetBaseID, false).Head
			items[rec.PetBaseID] = it
		}
		switch rec.GlassType {
		case gamedata.GlassCommon:
			it.Common = append(it.Common, rec.GlassValue)
		case gamedata.GlassHidden:
			it.Hidden = append(it.Hidden, rec.GlassValue)
		}
	}
	out := make([]*glassBookItem, 0, len(items))
	for _, it := range items {
		it.Common = uniqInt32(it.Common)
		it.Hidden = uniqInt32(it.Hidden)
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Book < out[j].Book })
	writeJSON(w, map[string]any{"glasses": out})
}

// uniqInt32 去重保序(登录包同一品种的相同炫彩变体可能跨 record 重复出现)。
// petBookEntry 是精灵图鉴页的一格:一个形态 + 是否已收集。
//
// Collected 的口径(见 handlePetBook):
//   - 图鉴捕捉次数 > 0(登录包 catch_info,覆盖全部已捕捉品种),或
//   - 图鉴炫彩记录命中该形态(handbook_glass,覆盖有炫彩变体的那 169 个),或
//   - 本账号当前拥有的宠物里出现了该形态(进化的当前形态也计入)。
//
// 三者取并集:光靠炫彩记录会让「没有炫彩变体的品种」永远不亮,光靠当前宠物会
// 漏掉「抓到过但已经放生/合成掉」的品种。
type petBookEntry struct {
	Base      uint32 `json:"base"`            // 形态 pet_base_id
	Name      string `json:"name"`            // 形态名
	Book      uint32 `json:"book"`            // 图鉴编号(pictorial_book_id)
	Stage     uint32 `json:"stage"`           // 进化阶段
	Evo       uint32 `json:"evo"`             // 进化链 id(0=单形态)
	// Form 地区/特殊形态名(「海神球形态」「蓬松的样子」「急急急鸭」);普通形态为空。
	// 图鉴选择器按它区分「真形态」与「异色/复制条目」(后者没有 form)。
	Form string `json:"form,omitempty"`
	Head      string `json:"head,omitempty"`  // 头像 /img/<此路径>(普通形态)
	// PortraitSmall 普通形态的全身立绘 /img/<此路径>。
	// 图鉴选择器/展示卡要显示**形态本身**的普通立绘,而不是仓库里哪只异色个体的图 ——
	// 否则用户仓库里的喵喵是异色(绿),卡片就显示成绿的(用户 2026-12-21 反馈)。
	// shiny=false 保证取普通图,与仓库里有没有异色个体无关。
	PortraitSmall string `json:"portraitSmall,omitempty"`
	// ShinyHead / ShinyPortraitSmall 该形态的**异色**头像与立绘(无专属异色图时为空串)。
	// 「+ 添加自定义规则卡片」的图鉴选择器要能选「异色精灵」(用户 2026-12-25) →
	// 用 gamedata.PetImageByBase(id, true) 取(其内部已校验 webp 是否 embed,缺图回退普通图)。
	ShinyHead          string `json:"shinyHead,omitempty"`
	ShinyPortraitSmall string `json:"shinyPortraitSmall,omitempty"`
	Collected bool   `json:"collected"`       // 是否已收集(点亮)
	Catches   uint32 `json:"catches,omitempty"` // 图鉴成功捕捉次数
	Glasses   int    `json:"glasses,omitempty"` // 该形态已收集的炫彩变体数
	// Infertile 蛋组为「未发现」(见 gamedata.IsInfertile) → 不能孵化/配种。
	// 给前端「+ 添加自定义规则卡片」的图鉴选择器过滤掉这批(用户 2026-12-21)。
	Infertile bool `json:"infertile,omitempty"`
	// Boss 这个形态是野外首领形态(女王蜂/霜翼领主/烈火战神…,见 gamedata.IsBossPetBase)。
	// 「+ 添加自定义规则卡片」的图鉴选择器要排掉它们(用户:一些没出过的精灵)。
	Boss bool `json:"boss,omitempty"`
	// Owned 是该形态在本账号宠物库里的个体(gid + 昵称),点开图鉴格时展示
	// 「我收集到的那些」—— 只有已收集的形态才非空。
	Owned []petBookOwned `json:"owned,omitempty"`
	// Types/TypeIcons 该形态的系别与图标(自 PetData 的 skill_dam_type 推出,
	// 配置表里没有)。取自 pets + events 历史个体 —— 已收集但当前无个体的形态也能有
	// (用户 2026-12-25:图鉴/展示卡个别精灵没属性)。
	Types     []string `json:"types,omitempty"`
	TypeIcons []string `json:"typeIcons,omitempty"`
	// EggGroups 该形态的蛋组名(取自 PETBASE_CONF.egg_group,经 gamedata.PetEggGroups 映射成名)。
	// 「自定义展示」的分区卡要用它做蛋组筛选(用户 2026-12-25:左边蛋组筛选不生效)。
	EggGroups []string `json:"eggGroups,omitempty"`
}

// petBookOwned 是一只已收集个体的精简信息(图鉴格点开时列出)。
type petBookOwned struct {
	Gid      uint32 `json:"gid"`
	Name     string `json:"name"`     // 昵称(空则用形态名)
	Level    int32  `json:"level"`
	Nature   string `json:"nature,omitempty"`
	Voice    int32  `json:"voice"`
	WeightKg float64 `json:"weightKg,omitempty"`
	HeightM  float64 `json:"heightM,omitempty"`
}

// handlePetBook 返回精灵图鉴:全部形态 + 每只是否已收集。
//
// 前端按图鉴号网格排开,收集过的点亮、没收集的置灰(见 pages/handbook/PetBook.jsx)。
func (s *Server) handlePetBook(w http.ResponseWriter, r *http.Request) {
	sc := s.store.For(s.acct(r))
	catches, err := sc.ListHandbookCatches()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	records, err := sc.ListHandbookGlasses()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// 拥有过的形态:当前宠物里出现的 base_conf_id 全部算已收集。
	owned := map[uint32]bool{}
	for _, b := range sc.PetBaseIDs() {
		owned[b] = true
	}
	glassCount := map[uint32]int{}
	for _, rec := range records {
		glassCount[rec.PetBaseID]++
	}
	// 捕捉数:图鉴登录包(catch_info)优先,事件表实时统计兜底,取较大值 ——
	// 刚抓完还没重新登录时 catch_info 是旧的,事件表才是最新的。
	eventCatches, _ := sc.CatchCountByBase()
	// 已收集个体:按 base_conf_id 归组(同一形态可能有多只)。
	ownedByBase := map[uint32][]petBookOwned{}
	for _, p := range sc.ListPetsForBook() {
		ownedByBase[p.Base] = append(ownedByBase[p.Base], petBookOwned{
			Gid: p.Gid, Name: p.Name, Level: p.Level, Nature: p.Nature,
			Voice: p.Voice, WeightKg: p.WeightKg, HeightM: p.HeightM,
		})
	}
	// 形态系别:自 pets + events 历史个体取(PetData.skill_dam_type,配置表里没有)。
	typesByBase, _ := sc.PetTypesByBase()

	ids := s.db.AllPetBaseIDs()
	out := make([]petBookEntry, 0, len(ids))
	for _, id := range ids {
		info, ok := s.db.PetBase(id)
		if !ok || info.Book == 0 {
			continue // 没有图鉴号的形态(临时/活动变体)不进图鉴网格
		}
		n := catches[id]
		if e := eventCatches[id]; e > n {
			n = e
		}
		g := glassCount[id]
		// 系别:优先个体/事件历史数据(petTypes),没有则回退到形态配置(PETBASE_CONF.unit_type,
		// 即 skill_dam_type 枚举值,与个体系别 357/357 一致)。这样「未获得、无个体记录」的
		// 形态也有系别(用户 2026-12-25 反馈:图鉴/展示卡个别精灵没属性)。
		types, typeIcons := typesByBase[id].Types, typesByBase[id].TypeIcons
		if len(types) == 0 {
			for _, ut := range info.UnitType {
				types = append(types, s.db.SkillDamType(int32(ut)))
				typeIcons = append(typeIcons, s.db.SkillDamTypeIcon(int32(ut)))
			}
		}
		var eggGroups []string
		for _, g := range s.db.PetEggGroups(id) {
			eggGroups = append(eggGroups, g.Name)
		}
		// 异色图:只有与普通图**不同**才算「有专属异色图」(无专属时 imageOf(shiny) 会回退普通图,
		// 不比较一下的话每个形态都会以为自己有异色图)。
		shinyImg := s.db.PetImageByBase(id, true)
		normalImg := s.db.PetImageByBase(id, false)
		if shinyImg.Head == normalImg.Head {
			shinyImg.Head = ""
		}
		if shinyImg.PortraitSmall == normalImg.PortraitSmall {
			shinyImg.PortraitSmall = ""
		}
		out = append(out, petBookEntry{
			Base: id, Name: info.Name, Book: info.Book, Stage: info.Stage, Evo: info.Evo,
			Form:          info.Form,
			Head:          normalImg.Head,
			PortraitSmall: normalImg.PortraitSmall,
			ShinyHead:          shinyImg.Head,
			ShinyPortraitSmall: shinyImg.PortraitSmall,
			Collected:     n > 0 || g > 0 || owned[id],
			Catches:   n,
			Glasses:   g,
			Infertile: s.db.IsInfertile(id),
			Boss:      s.db.IsBossPetBase(id),
			Owned:     ownedByBase[id],
			Types:     types,
			TypeIcons: typeIcons,
			EggGroups: eggGroups,
		})
	}
	total, got := len(out), 0
	for _, e := range out {
		if e.Collected {
			got++
		}
	}
	writeJSON(w, map[string]any{"pets": out, "total": total, "collected": got})
}

func uniqInt32(in []int32) []int32 {
	if len(in) < 2 {
		return in
	}
	seen := make(map[int32]bool, len(in))
	out := in[:0]
	for _, v := range in {
		if seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

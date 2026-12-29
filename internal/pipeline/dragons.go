package pipeline

import (
	"log"
	"strconv"
	"time"

	"github.com/zxsos/rocom-go/internal/gamedata"
	"github.com/zxsos/rocom-go/internal/scene"
	"github.com/zxsos/rocom-go/internal/server"
)

// 龙龙骰(龙棋士奇遇)透视。
//
// 背景:S5「圣龙宝藏」的新奇遇里,场上的龙棋士是一枚带护盾的棋子,里面藏着一只
// 精灵;客户端要靠头顶表情气泡去猜它的性格。网络侧能拿到的信息是**实体本身**的
// npc_base 字段(品种/等级/身高/体重/嗓音/变异/炫彩),与普通野生宠同一套下发方式。
//
// 本文件不猜性格:npc_base.nature(13) 对全场野生宠**恒为占位常量 30(踏实)**,
// 不是真实性格(见 docs/data.md 3.5「两个坑」),所以奇遇里若也走这条字段则不可信。
// 只在性别之外的「确定能解析」字段上做透视。
//
// 识别口径:场景 AOI 实体里出现 **npc_cfg_id == 29401** 的龙棋士 → 本场奇遇开了;
// 同时把同一场景里下发的可捕捉野生宠(高度/体重/嗓音/变异齐全)一并透出来。
//
// ⚠️ 29401 是**实包确认**的(0x1316 战斗通知的 npc_id 指向的 actor 在场景里
// 就是 cfg=29401)。之前误用 9006 —— 那是 species 表里的精灵种族 id,不是
// npc_cfg_id,所以永远识别不到。

const (
	// 龙棋士 NPC 配置 id(实包确认:0x1316 的 npc_id 对应的场景实体)
	npcDragonChess = 29401
	// 奇遇精灵在会话内存里保留多久没人再看(离开 AOI 后靠它过期)。
	dragonSeenTTL = 10 * time.Minute
	// 龙棋士与「护盾内精灵」同处一个点位:两者距离只有几米(同一条事件)。以比这
	// 近距离远一点作邻域,把「它护盾里那只」挑出来 —— 不这么做就会把全图野生宠
	// 都当成奇遇精灵(用户反馈「路边野怪也显示了」)。
	dragonNeighborRadius = 800 // 8 米(世界坐标 1=厘米)
)

// dragonTracker 是单个连接在当前场景内的奇遇观测态。
type dragonTracker struct {
	res     int32
	chess   map[uint64]*scene.NpcActor // 龙棋士实体 actor_id → 实体(含坐标,用于找邻近精灵)
	chessAt map[uint64]time.Time        // 龙棋士 actor_id → 最近见到
	pets    map[uint64]*scene.NpcActor
	seenAt  map[uint64]time.Time
	// battle:最近一场战斗的单位(来自 0x131a 等)。奇遇里「进入
	// 战斗就能看到」的就是这些(见 dragons_battle.go)。battleAt 供 TTL 过期。
	battle   []dragonBattleUnit
	battleAt time.Time
	lastLen int // 上次推送的成员数,用于判断「有没有变化」
	// chessBattle:当前这场战斗是不是**龙棋士战斗**(挑战目标在龙棋士表里)。
	// 只有龙棋士战斗的敌方 PetData nature 才是真性格;普通野生战斗里的 nature
	// 是占位值(实测显示 30 踏实、捕获后 16 警惕 → 对不上) → 不显示。
	// 由 onBattleEnter(0x1316)里的 chess 查表结果设置。
	chessBattle bool
	// logged:本次奇遇是否已经打过「发现龙棋士」日志。一次奇遇里场上会有
	// 十几只龙棋士,每只都打一行会把日志刷爆(用户反馈),故整场只记一条。
	logged bool
}

func newDragonTracker(res int32) *dragonTracker {
	return &dragonTracker{
		res:    res,
		chess:  map[uint64]*scene.NpcActor{},
		chessAt: map[uint64]time.Time{},
		pets:   map[uint64]*scene.NpcActor{},
		seenAt: map[uint64]time.Time{},
	}
}

// noteDragonActors 收下一条快照/AOI 通知里的实体,更新奇遇观测态。
// 与 observeWilds 是两条独立通道:那边只取「稀有」,这里只要「能透视的」。
func (p *Pipeline) noteDragonActors(conn string, actors []scene.NpcActor, now time.Time, snapshot bool) {
	cs := p.conns[conn]
	if cs == nil {
		return
	}
	if cs.dragon == nil {
		cs.dragon = newDragonTracker(cs.res)
	}
	ts := cs.dragon
	changed := false
	for _, a := range actors {
		if a.CfgID == npcDragonChess {
			if _, ok := ts.chess[a.ActorID]; !ok {
				// 整场奇遇只记一条日志(见 dragonTracker.logged 的说明)。
				if !ts.logged {
					ts.logged = true
					log.Printf("龙棋士奇遇:发现龙棋士(cfg=%d),开始透视护盾内精灵", a.CfgID)
				}
			}
			cp := a
			ts.chess[a.ActorID] = &cp
			ts.chessAt[a.ActorID] = now
			changed = true
			continue
		}
		if !a.IsWildPet() {
			continue
		}
		// 能透视的前提是「这只精灵在这个场景里确实被下发过」:野生宠的两道闸
		// (IsWildPet + 可捕捉)与地图野生图层共用同一口径。
		if _, ok := p.db.NpcPetBase(uint32(a.CfgID)); !ok {
			continue
		}
		cp := a
		if old, ok := ts.pets[a.ActorID]; ok {
			if old.Lv != cp.Lv || old.Height != cp.Height || old.Weight != cp.Weight ||
				old.Voice != cp.Voice || old.Mutation != cp.Mutation || old.GlassValue != cp.GlassValue {
				changed = true
			}
		} else {
			changed = true
		}
		ts.pets[a.ActorID] = &cp
		ts.seenAt[a.ActorID] = now
	}
	// 龙棋士都离开视野后,过一会儿清空(避免旧奇遇一直挂着)。
	if len(ts.chess) > 0 {
		for id, at := range ts.chessAt {
			if now.Sub(at) > dragonSeenTTL {
				delete(ts.chess, id)
				delete(ts.chessAt, id)
				changed = true
			}
		}
	}
	// 精灵侧同样按 TTL 清(龙棋士走了以后不会再有新数据刷新它们)。
	for id, at := range ts.seenAt {
		if now.Sub(at) > dragonSeenTTL {
			delete(ts.seenAt, id)
			delete(ts.pets, id)
			changed = true
		}
	}
	if changed {
		p.pushDragon(conn, now)
	}
}

// dropDragon 实体离开 AOI:奇遇精灵转成「见过」,龙棋士直接移除。
func (p *Pipeline) dropDragon(conn string, ids []uint64, now time.Time) {
	cs := p.conns[conn]
	if cs == nil || cs.dragon == nil {
		return
	}
	ts := cs.dragon
	changed := false
	for _, id := range ids {
		if _, ok := ts.chess[id]; ok {
			delete(ts.chess, id)
			changed = true
		}
		if _, ok := ts.pets[id]; ok {
			delete(ts.pets, id)
			changed = true
		}
	}
	if changed {
		p.pushDragon(conn, now)
	}
}

// resetDragon 换场景/传送:整份作废(奇遇只发生在当场)。
func (p *Pipeline) resetDragon(conn string, res int32) {
	cs := p.conns[conn]
	if cs == nil {
		return
	}
	// 换场景/传送时整份作废:旧场景的龙棋士与精灵都不能留。
	// 注意这里不动 chess/pets 的**旧值**也无所谓 —— 直接把 tracker 换成新的,
	// 随后 pushDragon 推出去的视图一定是空的(见 pushDragon 的调用点)。
	cs.dragon = newDragonTracker(res)
}

// dragonView 把观测态投影成对外载荷。
func (p *Pipeline) dragonView(conn, acc string, now time.Time) *server.DragonPayload {
	cs := p.conns[conn]
	out := &server.DragonPayload{Account: acc}
	if cs == nil || cs.dragon == nil {
		return out
	}
	ts := cs.dragon
	out.SceneResID = ts.res

	// 活着的龙棋士(按 TTL)。
	liveChess := make([]*scene.NpcActor, 0, len(ts.chess))
	for id, c := range ts.chess {
		if now.Sub(ts.chessAt[id]) <= dragonSeenTTL {
			liveChess = append(liveChess, c)
		}
	}
	// 龙棋士清单(含名字 = 红龙骑士/金龙骑士)。名字来自实体 base.name。
	out.Chess = make([]server.DragonChess, 0, len(liveChess))
	for id, c := range ts.chess {
		if now.Sub(ts.chessAt[id]) > dragonSeenTTL {
			continue
		}
		ch := server.DragonChess{ID: strconv.FormatUint(id, 10), Name: c.Name, X: c.Pos.X, Y: c.Pos.Y}
		if u, v, ok := p.db.Project(uint32(ts.res), c.Pos.X, c.Pos.Y); ok {
			ch.U, ch.V = u, v
		}
		out.Chess = append(out.Chess, ch)
	}

	// **唯一**的奇遇精灵来源:最近一场战斗的**敌方**单位(来自 0x131a 等,带真实性格)。
	// 别再兜底「龙棋士邻域野生宠」——那是大世界的野生精灵,用户明确不要。
	out.Pets = make([]server.DragonPet, 0, len(ts.battle))
	if len(ts.battle) > 0 && now.Sub(ts.battleAt) <= dragonSeenTTL {
		seen := map[string]bool{}
		for _, bu := range ts.battle {
			if now.Sub(bu.seenAt) > dragonSeenTTL {
				continue
			}
			d := p.battleUnitToDragonPet(bu.unit, ts.chessBattle)
			key := d.Name + "|" + d.Nature + "|" + strconv.Itoa(int(d.Lv))
			if seen[key] {
				continue
			}
			seen[key] = true
			out.Pets = append(out.Pets, d)
		}
	}
	// 有龙棋士在场上,或正处在战斗中(已拿到敌方的战斗单位) → 都算奇遇进行中。
	out.Active = len(liveChess) > 0 || len(out.Pets) > 0
	return out
}
// wildNaturePlaceholder 是**场景 AOI 的 npc_base.nature** 占位值(30 → 「踏实」)。
// ⚠️ 只适用于场景实体,不适用于战斗 PetData —— 战斗里的 nature 是真性格,
// 30/31 都是合法性格(实测同一野生 conf 出现过 15/2/30),别拿它过滤战斗单位。
const wildNaturePlaceholder = 30

// natureEffectText 把性格的 +10%/-10% 维度转成「物攻+ 魔攻-」这样的文案。
// 六维编号:1生命 2物攻 3魔攻 4物防 5魔防 6速度(与 server 的 iconMeta.Stat 同序)。
func natureEffectText(db interface {
	NatureEffect(uint32) gamedata.NatureEffect
}, id uint32) string {
	ne := db.NatureEffect(id)
	if ne.Pos == 0 && ne.Neg == 0 {
		return ""
	}
	names := map[int32]string{1: "生命", 2: "物攻", 3: "魔攻", 4: "物防", 5: "魔防", 6: "速度"}
	s := ""
	if n, ok := names[ne.Pos]; ok {
		s += n + "+"
	}
	if n, ok := names[ne.Neg]; ok {
		if s != "" {
			s += " "
		}
		s += n + "-"
	}
	return s
}

// pushDragon 把当前奇遇视图推给 server 缓存并广播(SSE 事件类型 dragons)。
//
// 语义是「**推全量**」:调用方负责在成员变化(含清空/换场景/过期)时调用它,
// 不比对 lastLen —— 早先按成员数判断要不要推,结果清空后数量没变就不推了,
// 前端会一直停在上一份「奇遇中」(实测这条把换场景测试卡红)。
func (p *Pipeline) pushDragon(conn string, now time.Time) {
	cs := p.conns[conn]
	if cs == nil {
		return
	}
	acc := p.connAccount[conn]
	if acc == "" {
		return
	}
	view := p.dragonView(conn, acc, now)
	if cs.dragon != nil {
		cs.dragon.lastLen = len(view.Pets)
	}
	p.srv.SetLastDragons(acc, view)
	p.srv.Hub().Broadcast("dragons", acc, view)
}

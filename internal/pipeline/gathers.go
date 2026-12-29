package pipeline

import (
	"log"
	"sort"
	"strconv"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/zxsos/rocom-go-parse/wire"
	"github.com/zxsos/rocom-go/internal/scene"
	"github.com/zxsos/rocom-go/internal/server"
	"github.com/zxsos/rocom-go/internal/store"
)

// ---- 实时地图的采集物图层(花/草/菌/矿/果树)----
//
// 采集物是**服务器按刷新规则刷出来的 NPC 实体**,与眠枭之星同源同路:进场景快照(0x014a)
// 与 AOI 动作通知(0x0413/0x0414 的 actor_enter / actor_leave)。实体带 npc_content_cfg_id,
// 与 POI 表里采集物点位的 R 是同一个 id,据此查出品种名与图标(见 gamedata.GatherByRefresh)。
//
// 关键实测结论(2026-09,两份独立 pcap:57s/64 实体 与 55s/20 实体):
//   - 服务器确实只下发「此刻刷着」的那一批:**刷出率约三到四成**(玩家 87m 圈内平均
//     13~19 个候选点里只有 4~6 个有实体)。这正是本图层存在的理由 —— POI 图层画的是
//     全部候选点,七成是空的,实时层替玩家滤掉它们。
//   - 采完就消失,且**能与「走出 AOI」区分**:被采走时玩家在 6~17m 内且同秒有奖励通知
//     (0x0243),出 AOI 时玩家在 63~92m 外。两者不必区分也能做对 —— 采走与走远对
//     「此刻有没有」是同一个答案:没有。
//
// **与野生宠物图层的语义相反,不保留「最后所见」**:
//   - 野生宠标记离开 AOI 后要置灰留 4 小时(见 wildStaleTTL)—— 它刷得慢、走回去多半还在,
//     灰点是「这一带见过什么」的备忘。
//   - 采集物采完会**按刷新规则再刷**(刷新行全部带 refresh_rule),留灰点等于告诉玩家
//     「那儿还有」,他走过去却扑空。而它再刷时服务器会重新发 enter,标记自然回来。
//
// 只跟踪**条目内已知**的品种(即 names.json 的 gather 点位表里有的那些,当前 41 个品种
// / 3552 个点位):品种名与图标全靠点位表给,表外品种认出来也说不出叫什么。官方没登记
// 进点位表的品种(实测发现 npc_cfg_id 50047 就在刷,点位表一条都没有)目前认不出来,
// 那是生成脚本的缺口,该修的是表(见 scripts/gen_gamedata.py 的 GATHER_GENRES)。

// gatherTracker 是一个连接的采集物观测态。
// 与 starTracker 一样**按场景会话**跟踪:换场景/传送即整份作废(旧实体必然已不在 AOI)。
type gatherTracker struct {
	marks map[uint64]*gatherMark // actor_id -> 标记
	res   int32                  // 当前场景 res(投影要用)

	// 采摘确认:最近一次交互的采集物,等奖励通知确认「真的掉东西了」。
	// 语义与家园收蛋的 pendingEgg 同构(见 home.go),用途不同 —— 那里是为了记双亲,
	// 这里是为了**撤标记**(果树采完服务器不撤实体,见本文件顶部)。
	pendingPick  uint64    // 待确认的 actor_id;0=无
	pendingSince time.Time // 交互时刻,超时即判定落空
	// pendingQ:待确认的采集交互队列(先进先出)。
	//
	// 为什么不能只留一个:实测连点采集时 0x0137 会连着来好几条(01:22:53 里
	// 6001300/6001305 相差不到 1 秒),而 0x0243 奖励是一物一包、随后才到。
	// 单槽会被后来的交互覆盖,前面那几次就永远等不到确认 —— 表现就是
	// 「明明按了也采到了,候选点却没变灰」(用户实测连采 6 个只灰了 3 个)。
	// 队列里每项独立计时,奖励到达时按先后取最早未超时的一条。
	pendingQ []gatherPending

	// interacted:玩家交互过的 actorID(0x0137 / 0x0202 里出现的)。
	// 只用于诊断:「这个实体被采过,却从没被 observeGathers 收录」是最难查的一类问题。
	interacted map[uint64]bool

	// dropSeen:诊断用,已被过滤的「rid/cfg」组合(限流打日志)。
	dropSeen map[string]bool

	// coordSeen:被过滤掉的实体(点位表认不出品种)的 actorID → 世界坐标。
	//
	// 为什么要留:实测存在「玩家能采、但点位表和 gather_map 都没有这一行」的采集物,
	// 它们在过滤处就被丢弃了,采摘确认时自然查不到 —— 日志表现为
	// 「npc xxx 不在观测里」。但**坐标是真的**,拿它去点位表里比对能反查出 R,
	// 精度是厘米级(点位表与服务器实体用同一套世界坐标)。
	coordSeen map[uint64]scene.Position
	// diagSeen:诊断日志去重 —— 同一 actorID 的 0x0137 诊断只打一次,
	// 避免每天几百行 `[采集诊断]` 把场景切换/龙龙骰/采集记录冲到窗口上限外
	// (用户实测窗口「日志满了没新日志」)。每次 resetGathers 会重建 tracker,自然清空。
	diagSeen map[uint64]bool
	// lastEmptyLogAt:0x0243 空壳诊断日志的限流时间戳(10 秒一条)。
	lastEmptyLogAt time.Time
	// pendingRefresh:交互那一棵的刷新点 id(→ POI.R)。确认产出时 marks 里可能已经
	// 没有该实体了(普通采集物采完服务器立刻撤),故必须在这里先存一份。
	pendingRefresh int32
	// lastItemPickAt:上一次用「奖励物品 id」认出采集点的时刻。
	// 撞矿(投掷)一次会爆出一串奖励包(实测一矿 8~10 包),每包都能按物品 id 定位到
	// 「同品种最近的未采点」—— 不设冷却的话一矿会把附近好几个同类点都标成已采。
	// 故 3 秒内只认第一包(与 gatherRewardWindow 同理)。
	lastItemPickAt time.Time

	// recentLeft / leftAt:刚离开 AOI 的实体 actorID → (刷新点 id, 离开时刻)。
	//
	// 只用于 0x0137 先到、实体已离开(marks 为空)时把这次已知交互关联回刷新点;
	// 不再拿它去猜「没交互过的奖励属于哪棵采集物」——0x0243 是所有物品产出的
	// 通用通知,靠最近离开反推会把捕捉/任务奖励误标成采集。
	recentLeft map[uint64]int32
	leftAt     map[uint64]time.Time

	// seen:本场景里**见过**的实体 actorID → (refreshID, 最后见到时刻)。
	//
	// 与 marks 的区别:marks 只保留「此刻在 AOI 里」的实体,采走/走远就删;
	// 而采摘确认发生在实体**已经消失之后**,那时 marks 已空,只能靠这份更长的记忆。
	// 这是**唯一可靠的 actorID→refreshID 来源**(服务器 0x0243 里只有通用掉落物,
	// 反推不出品种,实测奖励物品恒为 7341)。按场景存,tracker 重建即清空;
	// 条目由 gatherSeenTTL 自然过期,不会无限增长。
	seen map[uint64]gatherSeen

	// lastPickAt:上一次「确认记进 picked」的时刻。
	//
	// 为什么要它:0x0243 奖励是**逐个物品**下发的 —— 采一次掉两三样东西就来两三包。
	// 每包都单独走一遍 confirmGatherPick 的兜底反推,就会把同一个采集点附近的
	// 其它候选点也一并记成「已采」,表现为「明明没采的点却变灰了」(用户实测)。
	// 同一批奖励在 gatherRewardWindow 内只认第一次,之后的主奖励包直接跳过。

}

// gatherMark 是当前视野里的一个采集物实体。
type gatherMark struct {
	actorID   uint64
	refreshID int32 // = POI.R,查品种名/图标用
	pos       scene.Position
}

// gatherSeen 是「见过这个实体」的一条记忆,见 gatherTracker.seen。
type gatherSeen struct {
	refreshID int32
	at        time.Time
	// x/y:实体最后一次出现的世界坐标(厘米)。采摘确认时,即使 refreshID 查不到,
	// 也能拿这个坐标去候选点位表里做**精确**匹配 —— 实测点位表与实体用的是同一套
	// 世界坐标(如 r=2703359 两边都是 534994/620496),距离通常在几厘米内。
	x, y int32
}

// gatherPending 是一次「已交互、等奖励确认」的采集(见 gatherTracker.pendingQ)。
type gatherPending struct {
	actorID   uint64
	refreshID int32
	at        time.Time
}

// gatherSeenTTL 是 seen 条目的保留时长。采摘交互与实体消失之间通常隔不到几秒,
// 留 3 分钟足够覆盖;再长只会让「actorID 被服务器复用」时误判。
const gatherSeenTTL = 3 * time.Minute

// gatherCoordSeenMax 限制 coordSeen 的规模:它只用于「被过滤实体的坐标兜底」,
// 每个场景几百条足够,超出后不再记新的(避免长期挂机时无界增长)。
const gatherCoordSeenMax = 512

func newGatherTracker(res int32) *gatherTracker {
	return &gatherTracker{
		marks:      map[uint64]*gatherMark{},
		recentLeft: map[uint64]int32{},
		leftAt:     map[uint64]time.Time{},
		seen:       map[uint64]gatherSeen{},
		interacted: map[uint64]bool{},
		dropSeen:   map[string]bool{},
		coordSeen:  map[uint64]scene.Position{},
		diagSeen:   map[uint64]bool{},
		res:        res,
	}
}

// observeGathers 收下一个实体快照/AOI 通知里的采集物:进入即跟踪,离开/被采走即撤掉。
// snapshot=true 表示来自进场景快照(0x014a),否则是 AOI 动作通知(0x0413/0x0414)。
//
// 与 observeWilds 同处一条调用链,但**不共用** tracker:两者的失效规则相反
// (见本文件顶部),共用一个结构迟早要在「留不留灰点」上二选一,选哪个都是错的。
func (p *Pipeline) observeGathers(conn, acc string, body []byte, now time.Time, snapshot bool) {
	cs := p.conns[conn]
	if cs == nil {
		return
	}
	// 观测态可能还没建(见 ensureGathers 的说明),这里兜底补建。
	ts := p.ensureGathers(conn)
	if ts == nil {
		return
	}
	changed := false

	actors := scene.ParseActorEnter(body)
	if snapshot {
		actors = scene.ParseSceneActors(body)
	}
	for _, a := range actors {
		// 判据是刷新点 id 命中采集物点位表,不认 npc_cfg_id:一个品种可能有多个
		// npc_cfg_id(实测黄石榴石有 50900/50901/50902 三个),而品种名与图标本来
		// 就得从点位表里取,对上了就一次拿全。详见 gamedata.GatherByRefresh。
		if _, ok := p.db.GatherByRefresh(a.RefreshID); !ok {
			// 点位表与 gather_map 都没收这一行(实测这类实体确实存在:交互日志里
			// 「npc xxx 不在观测里」就是这么来的)。虽然认不出品种,但**坐标是真的** ——
			// 记进 coordSeen,采摘确认时可用「实体坐标」去点位表里精确匹配出 R,
			// 不必再拿玩家站位去猜(那样在密集区必错)。
			if a.Pos.X != 0 || a.Pos.Y != 0 {
				if len(ts.coordSeen) < gatherCoordSeenMax {
					ts.coordSeen[a.ActorID] = scene.Position{X: a.Pos.X, Y: a.Pos.Y, Z: a.Pos.Z}
				}
			}
			continue
		}
		// 已在视野里(服务器重复下发):只更新位置,不动身份。
		// 野生宠那份还要清 stale,这里没有 stale,记位置即可。
		if old, ok := ts.marks[a.ActorID]; ok {
			if old.pos != a.Pos {
				old.pos = a.Pos
				// seen 里的坐标也要跟着更新,采完才能用「最后位置」精确匹配点位。
				if s0, ok := ts.seen[a.ActorID]; ok {
					s0.x, s0.y = a.Pos.X, a.Pos.Y
					ts.seen[a.ActorID] = s0
				}
				changed = true
			}
			continue
		}
		ts.marks[a.ActorID] = &gatherMark{actorID: a.ActorID, refreshID: a.RefreshID, pos: a.Pos}
		// 同时记进「见过」表:采摘确认发生在实体已消失之后,marks 那时已经空了,
		// 这是唯一可靠的 actorID→refreshID 来源(见 gatherTracker.seen 的说明)。
		if a.RefreshID != 0 {
			ts.seen[a.ActorID] = gatherSeen{refreshID: a.RefreshID, at: now, x: a.Pos.X, y: a.Pos.Y}
		}
		changed = true
	}

	// 离开 AOI 与被采走在此同归一处:两者都意味着「此刻没有了」,标记当场撤掉。
	//
	// 不像星星那样要按玩家距离区分「被收走」与「走远出 AOI」(见 starCollectRadius)——
	// 星星收走了是永久状态,要落库;采集物采完还会再刷,「没了」只是这一刻的事实,
	// 不需要也不该记成持久状态。
	for _, id := range scene.ParseActorLeave(body) {
		if m, ok := ts.marks[id]; ok {
			// 留一份 actorID→refreshID + 离开时刻,供 0x0137 交互请求先于实体/晚于
			// 实体时还原刷新点(见 noteGatherPick)。奖励确认不再使用它兜底。
			if m.refreshID != 0 {
				ts.recentLeft[id] = m.refreshID
				ts.leftAt[id] = now
			}
			delete(ts.marks, id)
			changed = true
		}
	}

	if changed {
		p.markGathersDirty(conn, now)
	}
}

// gatherPickTimeout 是「交互之后等产出」的超时。
//
// 取 5 秒的依据(2026-09-04 三份 pcap 实测):
//   - 非果树:交互后 60~90ms 服务器就撤实体,产出同秒到达;
//   - 果树:走投掷流程(0x0202/0x02fb),产出在交互后 1.5~2.7s 才落地;
//   - 落空:服务器**什么都不发**,或只发一条空壳奖励。
//
// 5 秒覆盖果树投掷的全程,又远小于玩家跑向下一棵树的间隔(实测 ≥3s 但也常有十几秒),
// 不至于把下一次采摘的产出错认到这一棵上。
// ⚠️ 从 5 秒放宽到 20 秒:实测玩家连点时,交互(0x0137)与奖励(0x0243)之间
// 偶有十几秒的间隔(切目标、投掷动画、网络往返),5 秒会把还在队列里的条目提前丢掉,
// 表现就是「按了也采到了却不记录」。队列本身按先后配对,放宽不会造成错位。
const gatherPickTimeout = 20 * time.Second

// gatherRewardWindow 是「同一次采集的多包奖励」合并窗口。
//
// 采一棵树掉两三样东西时,0x0243 会**一物一包**连续下发(实测同一次长按/投掷里
// 00:34:05 一秒内来了 4 包)。每包都独立反推会把附近没采的候选点也标成已采,
// 于是出现「采集物还在,却显示成已采」。窗口内只认第一包。
const gatherRewardWindow = 1500 * time.Millisecond

// noteGatherPick 记下「玩家正在采这个采集物」,等奖励通知确认后撤标记。
//
// 为什么需要它:非果树采完服务器立刻撤实体(实测 60~90ms),但**果树不撤** ——
// 它要等投掷落地,而落地后服务器只给奖励、不撤实体(实测采完站着不动就一直没有
// leave)。果树一天才刷新,采完就是没了,标记却一直挂着,玩家跑过去扑空。
//
// 覆盖而非排队:同一时刻只认一个待确认。连点时后来的覆盖前面的,前面那次因此
// 判定「落空」而**保留标记** —— 这是刻意选的失败方向:漏撤的树等玩家走开时靠
// AOI leave 兜底(结果正确),而误撤会让明明还在的树从地图上消失(结果错误且无法挽回)。
// noteThrowTargets 记下丢精灵采集命中的目标实体(0x0202 END_THROW 的 throw_target_npc_infos)。
//
// 为什么要它:丢精灵采集**不发 0x0137**,以前只能「挑最近见过的实体」硬猜 ——
// 实测采集物密集处最近两点只隔 1.0m,猜错就成了「明明采了却不变灰 / 没采的却灰了」。
// 这条包直接给出被打中的 actor_id,和 0x0137 给出的 npc_id 同源,查 seen/marks 都是精确的。
func (p *Pipeline) noteThrowTargets(conn string, body []byte, now time.Time) {
	cs := p.conns[conn]
	if cs == nil {
		return
	}
	ids := scene.ParseEndThrowTargets(body)
	if len(ids) == 0 {
		return
	}
	ts := p.ensureGathers(conn)
	if ts == nil {
		return
	}
	// 多个目标时取第一个能查到采集物身份的:一次投掷只会采到一样东西,
	// 其余目标多半是野生宠(被打到但没被采)。
	//
	// ⚠️ 矿的采集流程(用户口述):丢精灵 → 精灵撞矿 → **矿碎成多个碎片实体** →
	// 精灵去捡碎片。所以 0x0202 里的 throw_target_npc_infos 多是**碎片实体**
	// (点位表没有它们的品种 → observeGathers 过滤掉了,只进了 coordSeen),
	// 不是矿本身 → marks/seen 查不到。
	// 故加第三级:碎片在 coordSeen 里有**真实坐标** → GatherAt 反查最近的矿点。
	for _, id := range ids {
		if m, ok := ts.marks[id]; ok && m.refreshID != 0 {
			ts.noteThrowPending(id, m.refreshID, now)
			log.Printf("[采集诊断] 0x0202 投掷命中 marks: id=%d → rid=%d (共 %d 个目标, 队列 %d)", id, m.refreshID, len(ids), len(ts.pendingQ))
			return
		}
		if s0, ok := ts.seen[id]; ok && now.Sub(s0.at) < gatherSeenTTL && s0.refreshID != 0 {
			ts.noteThrowPending(id, s0.refreshID, now)
			log.Printf("[采集诊断] 0x0202 投掷命中 seen: id=%d → rid=%d (共 %d 个目标, 队列 %d)", id, s0.refreshID, len(ids), len(ts.pendingQ))
			return
		}
		if pos, ok := ts.coordSeen[id]; ok && (pos.X != 0 || pos.Y != 0) {
			if poi, d2, ok2 := p.db.GatherAt(uint32(cs.res), pos.X, pos.Y); ok2 && d2 <= 300*300 {
				ts.noteThrowPending(id, poi.R, now)
				log.Printf("[采集诊断] 0x0202 投掷命中 coordSeen(碎片坐标): id=%d %d,%d → rid=%d (d2=%d, 队列 %d)",
					id, pos.X, pos.Y, poi.R, d2, len(ts.pendingQ))
				return
			}
		}
	}
	// 诊断:把每个目标在各表里的命中情况打出来,便于确认它到底是碎片还是别的。
	hasMark, hasSeen, hasCoord := 0, 0, 0
	for _, id := range ids {
		if _, ok := ts.marks[id]; ok { hasMark++ }
		if _, ok := ts.seen[id]; ok { hasSeen++ }
		if _, ok := ts.coordSeen[id]; ok { hasCoord++ }
	}
	log.Printf("[采集诊断] 0x0202 投掷目标都没命中 marks/seen/coord (共 %d 个目标: %v; mark=%d seen=%d coord=%d)",
		len(ids), ids, hasMark, hasSeen, hasCoord)
}
// noteThrowPending 记一次投掷命中的采集物到待确认队列(按 refreshID 去重)。
//
// ⚠️ 为什么用**队列**而不是单槽:用户常**同时**丢好几只精灵去打多个矿点
// (实测一次 6 个矿点一起采)。0x0202 会连着来好几条(一条一个目标),0x0243 的
// 产出随后才到 —— 单槽会被后面的命中覆盖,只能确认最后一个,其余全漏。
// 同一块矿会先后被命中两次(矿本体 actor + 碎片的 actor),refreshID 相同 →
// 按 refreshID 去重,只留一条。
func (ts *gatherTracker) noteThrowPending(id uint64, rid int32, now time.Time) {
	ts.pendingPick, ts.pendingSince, ts.pendingRefresh = id, now, rid
	for i := range ts.pendingQ {
		if ts.pendingQ[i].refreshID == rid {
			ts.pendingQ[i].at = now // 同一刷新点只留一条(更新时间戳)
			return
		}
	}
	ts.pendingQ = append(ts.pendingQ, gatherPending{actorID: id, refreshID: rid, at: now})
	if len(ts.pendingQ) > 16 {
		ts.pendingQ = ts.pendingQ[len(ts.pendingQ)-16:] // 防御:异常情况下别无限增长
	}
}

func (p *Pipeline) noteGatherPick(conn string, body []byte, now time.Time) {
	// (见下方 noteThrowTargets —— 投掷采集走另一条路)
	cs := p.conns[conn]
	if cs == nil {
		return
	}
	npcID, _, ok := scene.ParseNpcNextAct(body)
	if !ok {
		return
	}
	ts := p.ensureGathers(conn)
	if ts == nil {
		return
	}
	// 只跟踪已知采集物:交互对象可能是任何 NPC(家园小窝、星星…)。
	// 两种到达顺序都要认:① 按 F/骑乘靠近,0x0137 先到 → marks 里有;
	// ② 服务器先撤实体 → marks 已空,查 recentLeft 兜底。
	rid := int32(0)
	if m, ok := ts.marks[npcID]; ok {
		rid = m.refreshID
	} else if r, ok := ts.recentLeft[npcID]; ok {
		rid = r
	} else if s0, ok := ts.seen[npcID]; ok && now.Sub(s0.at) < gatherSeenTTL {
		// 最可靠的来源:这个 actorID 之前确实作为采集物出现在这里过。
		rid = s0.refreshID
	} else if pos, ok := ts.coordSeen[npcID]; ok {
		// 被过滤的实体(点位表认不出品种):用它的**真实坐标**去点位表反查 R。
		// 精度是厘米级 —— 点位表与服务器实体用同一套世界坐标。
		if poi, d2, ok2 := p.db.GatherAt(uint32(cs.res), pos.X, pos.Y); ok2 && d2 <= 300*300 {
			rid = poi.R
		}
	}
	// 同场景传送后服务器不发周边实体快照(0x014a 缺失),marks/seen 可能都是空的;
	// 但 0x0137 自己带 npc_pt(5),坐标与点位表同一套世界坐标,可以厘米级反查刷新点。
	// 这一级同时起到**过滤**作用:家园小窝、星星、宝箱等非采集物交互的坐标不在采集
	// 点位表里,直接不记待确认 —— 否则它们后续的 0x0243 奖励会被误算成采集。
	if rid == 0 {
		if x, y, _, ok := scene.ParseNpcNextActPt(body); ok {
			if poi, d2, ok2 := p.db.GatherAt(uint32(cs.res), x, y); ok2 && d2 <= 100*100 {
				rid = poi.R
			}
		}
	}
	if rid == 0 {
		// [采集诊断] 0x0137 交互了、却没认成采集物 —— 打一行定位断点(坐标/res/marks)。
		// 同一 actorID 只打一次:用户每按一次交互会连发 2~4 条 0x0137(实测一天几百行),
		// 无脑刷屏会把场景切换/龙龙骰/采集记录这些关键日志冲到窗口上限外(用户反馈
		// 「日志满了没新日志」)。去重后同一实体只留一条诊断。
		if !ts.diagSeen[npcID] {
			ts.diagSeen[npcID] = true
			x, y, _, hasPt := scene.ParseNpcNextActPt(body)
			_, hasMark := ts.marks[npcID]
			s0, hasSeen := ts.seen[npcID]
			_, hasRL := ts.recentLeft[npcID]
			_, hasCoord := ts.coordSeen[npcID]
			log.Printf("[采集诊断] 0x0137 npcID=%d res=%d pt=(%d,%d) hasPt=%v fields=%v | mark=%v seen=%v(rid=%d) rl=%v coord=%v | marks=%d seen=%d → 未认成采集物",
				npcID, cs.res, x, y, hasPt, scene.NpcNextActFieldNums(body),
				hasMark, hasSeen, s0.refreshID, hasRL, hasCoord, len(ts.marks), len(ts.seen))
		}
		return // 这次 0x0137 交互不是采集物,不占用待确认队列
	}
	if !ts.diagSeen[npcID] {
		ts.diagSeen[npcID] = true
		log.Printf("[采集诊断] 0x0137 交互 npcID=%d res=%d → rid=%d", npcID, cs.res, rid)
	}
	ts.pendingPick, ts.pendingSince = npcID, now
	ts.pendingRefresh = rid
	ts.interacted[npcID] = true
	// 同一个实体连点(采矿石常见:按一次没反应就再按)只保留一条队列条目。
	//
	// 不判重的话,3 次连点会塞 3 条,而服务器通常只给 1 次产出 ——
	// 剩下的旧条目会把**后续别的采集**(花/另一块矿)的奖励错配给这条旧实体,
	// 表现就是「矿采了却没记录」(用户反馈矿比花漏得多)。
	dup := false
	for i := range ts.pendingQ {
		if ts.pendingQ[i].actorID == npcID {
			ts.pendingQ[i].at = now // 已在队列里:更新时间戳即可
			dup = true
			break
		}
	}
	if dup {
		return
	}
	// 同时入队:连点采集时 0x0137 会连着来好几条,而 0x0243 一物一包随后才到。
	// 只留单槽会被后来的覆盖,前面几次永远等不到确认(实测连采 6 个只灰 3 个)。
	ts.pendingQ = append(ts.pendingQ, gatherPending{actorID: npcID, refreshID: rid, at: now})
	if len(ts.pendingQ) > 16 {
		ts.pendingQ = ts.pendingQ[len(ts.pendingQ)-16:] // 防御:异常情况下别无限增长
	}
}

// confirmGatherPick 收到奖励通知时调用:带产出即撤掉待确认那棵的标记。
//
// 判据是**有没有产出**,不是「有没有奖励包」:落空时服务器照样发 0x0243,只是个空壳
// (实测 len=22,ret_info 里没有 goods_change_info);真掉东西时包里带 changes。
// 若只看「来了 0x0243」就撤,投掷落空的树会被误撤 —— 那比不撤更糟。
func (p *Pipeline) confirmGatherPick(conn, acc string, reward []byte, now time.Time) {
	cs := p.conns[conn]
	if cs == nil {
		return
	}
	// 观测态可能还没建(见 ensureGathers 的说明),这里兜底补建。
	ts := p.ensureGathers(conn)
	if ts == nil {
		return
	}
	if !gatherRewardHasGoods(reward) {
		if len(ts.pendingQ) > 0 || ts.pendingPick != 0 {
			// 限流:空壳包很常见(一矿爆 8~10 包),只在待确认非空时打,
			// 且 10 秒内最多一条(避免刷屏把关键日志冲掉)。
			if ts.lastEmptyLogAt.IsZero() || now.Sub(ts.lastEmptyLogAt) >= 10*time.Second {
				ts.lastEmptyLogAt = now
				log.Printf("[采集诊断] 0x0243 空壳(无产出) — 待确认队列 %d 条不动", len(ts.pendingQ))
			}
		}
		return // 空壳:什么都没采到,标记保留
	}
	// ⚠️ 这里**不再**按时间窗合并奖励包。
	// 曾经加过 1.5 秒窗口(怕一次采集掉好几样东西、来好几包 0x0243),但实测它会
	// 把「快速连采两棵」的第二棵一起吞掉(用户连采 3 朵只记 1 朵)。现在有 pendingQ
	// 按先后配对,每包奖励自然对应一次交互,不需要再去重。
	// 队列非空时只认队列(v1 的单槽 pendingPick 可能属于已超时的旧交互);
	// 队列为空时(投掷采集只写单槽)才退回单槽,并补上超时判断。
	var id uint64
	var rid int32
	src := "0x0137"
	// 优先从待确认队列取最早的一条:连采时每包奖励对应一次交互,逐一配对。
	// 队列里超时的(那次交互落空了)直接丢掉。
	// ⚠️ 队列空/全超时**不 return**:仍要往下走「奖励物品 id 定位」那一级 ——
	// 实测撞矿(0x0202 投掷)的目标 id 不在 marks/seen 里(被打中的是碎片实体,
	// 不是矿本身),pendingPick 记不上 → 以前直接 return 丢弃,表现就是「矿漏了」。
	if len(ts.pendingQ) > 0 {
		found := false
		for len(ts.pendingQ) > 0 {
			front := ts.pendingQ[0]
			ts.pendingQ = ts.pendingQ[1:]
			if now.Sub(front.at) > gatherPickTimeout {
				continue // 落空的那次,跳过
			}
			id, rid = front.actorID, front.refreshID
			found = true
			break
		}
		if !found {
			log.Printf("[采集诊断] 0x0243 有产出,但 pendingQ 里的交互全超时 → 走物品id兜底")
		}
	} else {
		if ts.pendingPick == 0 || now.Sub(ts.pendingSince) > gatherPickTimeout {
			if ts.pendingPick != 0 {
				log.Printf("[采集诊断] 0x0243 有产出但单槽 pendingPick=%d 超时 → 走物品id兜底", ts.pendingPick)
			} else {
				log.Printf("[采集诊断] 0x0243 有产出但无待确认 → 走物品id兜底")
			}
		} else {
			id, rid = ts.pendingPick, ts.pendingRefresh
		}
	}
	// ⚠️ 这里不再用 pendingSince 判超时:队列取出来的那条已经按自己的 at 筛过了,
	// 而 pendingSince 是**最后一条**交互的时刻,拿它判会把队列里的旧条目全部误杀。
	// pendingPick 有值但 pendingRefresh 为 0:noteGatherPick 当时没查到。
	// 用「见过」表再查一次 —— 这是精确匹配(actorID 是服务器给的唯一 id),
	// 比下面按坐标猜可靠得多。
	if id != 0 && rid == 0 {
		if s0, ok := ts.seen[id]; ok && now.Sub(s0.at) < gatherSeenTTL {
			rid = s0.refreshID
			src = "seen"
		}
	}
	// 用**实体自己的真实坐标**去点位表里精确匹配。
	//
	// 这是最关键的一步:seen 里存着实体最后一次出现的世界坐标,而点位表用的是同一套
	// 坐标(实测同一个点两边都是 534994/620496),命中时距离只有几厘米 ——
	// 密集区最近两点只隔 1 米也不会认错,因为比的是「点的坐标」不是「玩家站位」。
	if rid == 0 && id != 0 {
		if s0, ok := ts.seen[id]; ok && (s0.x != 0 || s0.y != 0) {
			if poi, d2, ok := p.db.GatherAt(uint32(cs.res), s0.x, s0.y); ok && d2 <= 300*300 {
				rid = poi.R
				src = "实体坐标"
			}
		}
		// 同上,但针对**被过滤掉的实体**(点位表认不出品种,只留了坐标)。
		// 这类实体在 marks/seen 里都查不到,以前只能退到「玩家站位按距离猜」而必错;
		// 有它的真实坐标就能厘米级定位(实测点位表与实体用同一套世界坐标)。
		if rid == 0 {
			if pos, ok := ts.coordSeen[id]; ok && (pos.X != 0 || pos.Y != 0) {
				if poi, d2, ok := p.db.GatherAt(uint32(cs.res), pos.X, pos.Y); ok && d2 <= 300*300 {
					rid = poi.R
					src = "实体坐标"
				}
			}
		}
	}
	// ⑥ 用**奖励包里的物品 id**定位:0x0243 里带着采到的物品(实测 100624 = 喷气菇),
	// 而 POI.I 正是同一件物品,据此把候选收窄到「同品种的那几个点」再取最近的。
	// 这是信息量最大的一级 —— 密集区最近两点只隔 1 米,光看距离必错,有了品种就不会。
	//
	// ⚠️ 3 秒冷却:撞矿一次会爆出一串奖励包(实测一矿 8~10 包),每包都能按物品 id
	// 定位到「同品种最近的未采点」→ 不设冷却一矿会把附近好几个同类点都标成已采。
	// 故同一窗口里只认第一包(与 gatherRewardWindow 同理)。
	if rid == 0 && cs.pos.X != 0 && (ts.lastItemPickAt.IsZero() || now.Sub(ts.lastItemPickAt) >= 3*time.Second) {
		if items := gatherRewardItemIDs(reward); len(items) > 0 {
			if idx := p.db.GatherByItem(uint32(cs.res)); idx != nil {
				var bestR int32
				var bestD int64 = -1
				picked := p.acct(acc).gatherPicked
				for _, it := range items {
					for _, poi := range idx[strconv.FormatInt(int64(it), 10)] {
						if picked[poi.R] {
							continue // 同一次跑图里同一个点只会采一次
						}
						dx := int64(poi.X - cs.pos.X)
						dy := int64(poi.Y - cs.pos.Y)
						d := dx*dx + dy*dy
						if bestD < 0 || d < bestD {
							bestD, bestR = d, poi.R
						}
					}
				}
				// 30m:玩家站到采点的实际距离常在 20~30m(角色有体积、投掷有抛物距离)
				if bestR != 0 && bestD <= 3000*3000 {
					rid = bestR
					src = "物品id"
					ts.lastItemPickAt = now // 冷却窗口起点(见上)
				}
			}
		}
	}
	// ⚠️ 不再做「recentLeft / 离玩家最近的采集物」兜底。
	// 0x0243 是所有物品产出的通用奖励通知,捕捉精灵、任务、活动都可能发;
	// 以前只要最近有采集物离开 AOI 或附近有采集物,任何一次奖励都会把它标成已采
	// (实测用户没有采集,日志却连续写「来源 recentLeft / marks距离」)。
	// 现在只认:本次 0x0137/0x0202 交互过的实体,或奖励物品 id 对得上的采集物。
	// ④ 到此仍认不出就**不记录**。
	//
	// 曾经还有一级「按玩家坐标取最近未采点」的兜底,实测基本必错:同场景传送后
	// 服务器不下发周边实体,marks/seen 只剩零星几条,此时按坐标选中的往往根本不在
	// 实时层里(日志实例:「记录 rid=2704554;实时层见过 2 个 [2703344 2704559]」)。
	// 错标比漏标更糟 —— 用户看到「没采过的点变灰了」,还以为自己采过,而且这些错误
	// 会落库长期存在(实测攒了 170 条,把候选点图层的可信度彻底毁掉)。
	// 宁可漏:要精确就重连一次,让服务器补全周边实体,那时 0x0137 能精确命中。
	if rid == 0 {
		// 认不出时**不记录**(宁可漏,也不要标错):错标会让候选点图层的「已采」
		// 彻底失去可信度,而且会落库长期存在。要精确就重连一次,让服务器补全周边实体。
		log.Printf("采集提示:这一棵没能定位到地图上的点(多为 exe 启动前就采过/服务器没下发该实体),本次不标记")
		return
	}
	ts.pendingPick, ts.pendingRefresh = 0, 0
	// 记下「这个刷新点采到过」:前端据此把对应候选点淡化。
	// ⚠️ 按**世界**落库(见 store/gather.go 的 gather_picked 表):在别人世界采的点
	// 记到那个世界名下,不污染自己的进度 —— 否则自己世界里同 id 的刷新点会莫名变灰。
	// 存库里而不是只放 tracker:tracker 每次换场景/传送都会重建。
	as := p.acct(acc)
	if as.gatherPicked == nil {
		as.gatherPicked = map[int32]bool{}
	}
	as.gatherPicked[rid] = true
	if err := p.st.SetGatherPicked(acc, cs.worldOwner, rid, now.Unix()); err != nil {
		log.Printf("记录采集点 %d 失败: %v", rid, err)
	}
	_ = store.StarGathered // 采集点改存 gather_picked(按世界),见上面
	// 保留一条可读的采集记录:用户看日志时最关心的就是「这棵采到了没有、记到哪儿了」。
	// 只按成功采集打印,频率低,不会刷屏。
	log.Printf("采集记录:%d(本世界累计 %d 个,来源 %s)", rid, len(as.gatherPicked), src)
	delete(ts.marks, id)
	delete(ts.recentLeft, id) // 兜底缓存用完即清,免得住太久(actorID 可能被复用)
	delete(ts.leftAt, id)
	p.markGathersDirty(conn, now)
}

// gatherRewardHasGoods 判断奖励通知里有没有真的掉出东西。
// 结构:ret_info(1) → goods_change_info(4) → changes(1),有 changes 才算有产出。
func gatherRewardHasGoods(body []byte) bool {
	ret := wire.SubMsg(body, 1) // ret_info
	if ret == nil {
		return false
	}
	chg := wire.SubMsg(ret, 4) // goods_change_info
	if chg == nil {
		return false
	}
	return len(wire.Subs(chg, 1)) > 0 // changes
}

// gatherRewardItemIDs 取奖励包里掉出的**背包物品 id**(goods_change_info → changes →
// bag_item.id 的 field 4)。
//
// 为什么要它:采集物点位的 POI.I 就是「采这棵会掉的那件物品」的 id(names.json 里
// 无花果树 i=100669、可可果树 i=100211)。拿到掉落的物品 id 就能把候选点从「附近所有」…
// 收敛到「同品种的那几个」,在密集区域(实测最近两点只隔 1.0m)里这是唯一可靠的锚点。
func gatherRewardItemIDs(body []byte) []int32 {
	ret := wire.SubMsg(body, 1)
	if ret == nil {
		return nil
	}
	var out []int32
	seen := map[int32]bool{}
	add := func(v uint64) {
		if v == 0 || v > 1<<20 { // 物品 id 实测是 6 位(100624),上个数量级不可能
			return
		}
		id := int32(v)
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	// 实测的真实结构(0x0243 完整 dump):
	//
	//	ret_info(1) {
	//	  3: { 1: { 2: 100624, ... } }     ← 这里带**物品配置 id**
	//	  4: { 1: { 5: 100624, ... } }     ← 同一件物品的另一种表示
	//	}
	//	2: 22
	//
	// 早先按「ret_info(4).changes(1).bag_item(4).id(1)」取,拿到的是 7341 ——
	// 那是通用奖励流水号,不在 BAG_ITEM_CONF 里,反推不出品种(已证伪)。
	// 真正的物品 id 与 POI.I 同源(实测 100624 = 喷气菇,点位表里 69 个点全是它)。
	for _, blk := range []protowire.Number{3, 4} {
		m := wire.SubMsg(ret, blk)
		if m == nil {
			continue
		}
		for _, one := range wire.Subs(m, 1) {
			// 两种包装的字段号不同:3 号块里物品在 #2,4 号块里在 #5
			for _, num := range []protowire.Number{2, 5} {
				wire.ScanFields(one, func(n protowire.Number, typ protowire.Type, _ []byte, v uint64) {
					if n == num && typ == protowire.VarintType {
						add(v)
					}
				})
			}
		}
	}
	return out
}

// resetGathers 换场景/传送时整份作废(并推空列表,前端立刻清屏)。
//
// 与 resetWilds 同一处置:实测传送时服务器不为旧实体补发 leave,故这一步只能由我们代劳
// (见该函数注释)。采集物尤其不能留 —— 它是「此刻有」的实时态,留着会让人白跑一趟
// (采完会按刷新规则再刷,「那儿还有」是假的)。
func (p *Pipeline) resetGathers(conn, acc string, res int32, now time.Time) {
	cs := p.conns[conn]
	if cs == nil {
		return
	}
	cs.gatherResetAt = now
	cs.gathers = newGatherTracker(res)
	cs.gathersDirtyAt = time.Time{}
	p.pushGathers(conn, acc, now)
}

// ensureGathers 确保该连接有采集物观测态,返回它(没有连接时返回 nil)。
//
// 为什么需要它:resetGathers 只在 EnterSceneRsp(0x0152) 到达时调用,而**抓包工具在
// 玩家已经站在场景里之后才启动**时,这条包永远不会再来 —— cs.gathers 恒为 nil,
// 之后所有 0x0413/0x0414 的实体全被丢掉,表现就是「实时图层一个采集物都没有」。
// 这里用 cs.res(进场景/传送之外也会被移动包刷新)兜底补建,不影响实体收录逻辑。
func (p *Pipeline) ensureGathers(conn string) *gatherTracker {
	cs := p.conns[conn]
	if cs == nil {
		return nil
	}
	if cs.gathers == nil {
		cs.gathers = newGatherTracker(cs.res)
	}
	return cs.gathers
}

// warmGatherPicked 把库里「已采到过」的刷新点灌进内存状态。
//
// 进程重启后 as.gatherPicked 是空的,若不预热,「同一次跑图里不重复记同一个点」的
// 判断(见 confirmGatherPick 里对 gatherPicked 的使用)会失效,还可能导致
// 推送里的 picked 一度变空(已在 pushGathers 里兜住,这里是第二道)。
func (p *Pipeline) warmGatherPicked(acc, worldOwner string) {
	if acc == "" {
		return
	}
	as := p.acct(acc)
	// 内存里的集合属于**某个世界**;切换世界时必须重新装载,否则别人世界的进度
	// 会继续显示在自己世界的地图上(反之亦然)。
	if len(as.gatherPicked) > 0 && as.gatherPickedWorld == worldOwner {
		return // 已按当前世界预热过
	}
	at := p.st.GatherPickedAt(acc, worldOwner)
	m := make(map[int32]bool, len(at))
	for rid := range at {
		m[rid] = true
	}
	as.gatherPicked = m
	as.gatherPickedWorld = worldOwner
}

// gathersDebounce 是采集物图层广播的合并窗口,取 wildsDebounce(150ms)同一量级。
//
// 采集物进出同样突发:实测一份 57s pcap 里采集物 enter 53 条、leave 30 条,
// 常在几秒内成片出现(玩家跑进一片采集区)。窗口沿用野生宠那套已经验证过的取值,
// 不再单独实测一遍 —— 两者共用同一条 0x0414 通道,行为一致。
const gathersDebounce = wildsDebounce

// markGathersDirty 记下「该连接的采集物有变更,待广播」。语义同 markWildsDirty:
// 保留**最早**那个变更时刻,否则持续突发会不断把窗口推后、永远发不出去(饿死)。
func (p *Pipeline) markGathersDirty(conn string, now time.Time) {
	cs := p.conn(conn)
	if cs == nil {
		return
	}
	if cs.gathersDirtyAt.IsZero() {
		cs.gathersDirtyAt = now
	}
}

// flushDirtyGathers 广播所有「窗口已到」的待发变更。由 handle 在每条消息后调用,
// 与 flushDirtyWilds 同处一条路径(两者共用同一批 0x0414 消息,故一并推进)。
func (p *Pipeline) flushDirtyGathers(now time.Time) {
	for conn, cs := range p.conns {
		if cs.gathersDirtyAt.IsZero() || now.Sub(cs.gathersDirtyAt) < gathersDebounce {
			continue
		}
		cs.gathersDirtyAt = time.Time{}
		acc := p.connAccount[conn]
		if acc == "" {
			continue
		}
		p.pushGathers(conn, acc, now)
	}
}

// flushAllDirtyGathers 无条件补发所有待发的采集物变更(不看窗口)。
// 只在离线回放结束时用一次:此后不会再有消息推进窗口,不补发就永远丢了。
func (p *Pipeline) flushAllDirtyGathers() {
	now := p.lastMsgAt
	if now.IsZero() {
		now = time.Now()
	}
	for conn, cs := range p.conns {
		if cs.gathersDirtyAt.IsZero() {
			continue
		}
		cs.gathersDirtyAt = time.Time{}
		acc := p.connAccount[conn]
		if acc == "" {
			continue
		}
		p.pushGathers(conn, acc, now)
	}
}

// pushGathers 缓存并广播当前场景视野内的采集物。
//
// 同样不逐条广播:实体进出是突发(见 gathersDebounce),逐条发会把整份列表重发几十遍。
// 视野内的采集物个位数到二十来个(实测 87m 圈内 4~6 个),单份载荷很小,重发的代价
// 主要在前端重建标记而非带宽 —— 但仍按窗口合并,与野生宠一致。
func (p *Pipeline) pushGathers(conn, acc string, now time.Time) {
	cs := p.conns[conn]
	if cs == nil {
		return
	}
	// 预热内存里的「已采」集合(进程重启后为空,见 warmGatherPicked)。
	// 按**当前世界**取:别人世界的进度不该出现在自己世界里。
	p.warmGatherPicked(acc, cs.worldOwner)
	// 观测态可能还没建(见 ensureGathers 的说明),这里兜底补建。
	ts := p.ensureGathers(conn)
	if ts == nil {
		return
	}
	// 品种没有图标资产时的兜底(见 gamedata.GatherLayerIcon):图层图标与具体品种无关,
	// 整份载荷共用一个,故在循环外取一次。
	layerIcon := p.db.GatherLayerIcon()
	marks := make([]server.GatherMark, 0, len(ts.marks))
	for id, g := range ts.marks {
		u, v, ok := p.db.Project(uint32(ts.res), g.pos.X, g.pos.Y)
		if !ok { // 该场景无底图:投影无从谈起,标记也就无处可画
			continue
		}
		m := server.GatherMark{
			ID: strconv.FormatUint(id, 10), R: g.refreshID,
			U: u, V: v, X: g.pos.X, Y: g.pos.Y, Z: g.pos.Z,
		}
		// 品种名与图标:实体不带,靠刷新点 id 回查点位表。查不到时不跳过 ——
		// 位置是真的,只是说不出它叫什么,前端按无名标记画。
		if poi, ok := p.db.GatherByRefresh(g.refreshID); ok {
			m.N = poi.N
			m.Icon = p.gatherIcon(poi.I, layerIcon)
		}
		marks = append(marks, m)
	}
	// 顺序稳定(前端按 id 作 key,免得每次推送都重排 DOM)。
	sort.Slice(marks, func(i, j int) bool { return marks[i].ID < marks[j].ID })

	as := p.acct(acc)
	picked := make([]int32, 0, len(as.gatherPicked))
	seen := map[int32]bool{}
	for rid := range as.gatherPicked {
		picked = append(picked, rid)
		seen[rid] = true
	}
	// ⚠️ 必须并上**库里的持久记录**:as.gatherPicked 只是本次运行的内存状态,
	// 进程重启后是空的。以前只推内存那份,结果一重启/一重连,推送里 picked 就是空列表,
	// 前端整份替换后「已采」全变回未采(用户实测「重启 exe 后灰的又亮了」)。
	// handleGathers 也做同样的合并,但推送走的是 SSE 全量广播,不经过它。
	at := p.st.GatherPickedAt(acc, cs.worldOwner)
	for rid := range at {
		if !seen[rid] {
			picked = append(picked, rid)
			seen[rid] = true
		}
	}
	sort.Slice(picked, func(i, j int) bool { return picked[i] < picked[j] })
	payload := server.GatherPayload{Account: acc, SceneResID: ts.res, Gathers: marks, Picked: picked, PickedAt: at}
	// 最近一次整份作废的时刻(传送/换场景):前端据此在重置后的窗口里给「走几步加载」提示。
	if cs != nil && !cs.gatherResetAt.IsZero() {
		payload.ResetAt = cs.gatherResetAt.UnixMilli()
	}
	p.srv.SetLastGathers(acc, &payload)
	p.srv.Hub().Broadcast("gathers", acc, payload)
}

// gatherIcon 选采集物标记该用的图标:品种自己的图(点位表的 i)能拼出来就用它,拼不出就退回
// 图层标记 —— 空图标在前端只画成一个裸圆点,玩家看不出那儿是什么(见 gamedata.GatherLayerIcon)。
//
// 抽成独立函数只为可测:这条兜底原先靠数据里现成的无图品种(结晶花/机械零件)来测,2026-09-10
// 给它们接上「BAG_ITEM_CONF 同名物品回退」后,所有出点品种都有图,数据里再没有这样的点位。
func (p *Pipeline) gatherIcon(icon string, layerIcon string) string {
	if ic := p.db.POIIconOf(icon); ic != "" {
		return ic
	}
	return layerIcon
}

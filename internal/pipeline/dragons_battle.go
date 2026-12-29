package pipeline

import (
	"log"
	"math"
	"strconv"
	"time"

	"github.com/zxsos/rocom-go/internal/scene"
	"github.com/zxsos/rocom-go/internal/server"
	"github.com/zxsos/rocom-go/internal/gamedata"
)

// 龙棋士战斗单位(来自 0x131a / 0x132c / 0x1324 / 0x1316 里的完整 PetData)。
//
// 这才是「奇遇看性格」的正确来源:**场景 AOI 的野生宠没有性格**(npc_base.nature
// 恒占位 30),而战斗详情里的 PetData 带真实性格/身高/体重/嗓音。
// 参照 BearingSteel/rocom-wallheck-win 的实包标定。

// dragonBattleUnit 是一次战斗里的一只单位(带来源时长,供 TTL 过期)。
type dragonBattleUnit struct {
	unit   scene.BattleUnit
	seenAt time.Time
}

// 龙棋士的「伪装配置」:战斗里它自己也会作为一个单位出现(conf=1646 / base=9006),
// 但它是**载体**不是护盾内精灵 —— 击破后露出的那只才是(conf 变了/base 也不同)。
//
// ⚠️ 必须剔除,否则进战瞬间会先闪一下「龙棋士」这只假单位:它的 PETBASE_CONF
// 体重区间是 10~100g(而实际下发 500g+),百分位被算成 100 → 误命中「大块头」
// 标签,几秒后真精灵到达又把它换掉,看起来就是「先显示大块头然后消失」。
const (
	dragonDisguiseConf = 1646
	dragonDisguiseBase = 9006
)

// dragonLoggedConf 记录已经打过明细日志的形态 conf —— 同一形态只打一次,
// 避免每场战斗/每次换人都重复刷屏(见 applyDragonBattle 的日志降噪注释)。
// 只在单个进程生命周期内有效,重启后重新记录,足够排查用。
var dragonLoggedConf = map[uint32]bool{}

// applyDragonBattle 收到一条战斗单位消息(0x131a/0x132c/0x1324/0x1316)时调用:
// 解析 PetData 单位并存进 dragon tracker,供奇遇面板展示。
func (p *Pipeline) applyDragonBattle(conn string, body []byte, now time.Time) {
	if conn == "" || len(body) == 0 {
		return
	}
	units := scene.ParseBattleUnits(body)
	if len(units) == 0 {
		return
	}
	// 剔掉**不是精灵**的条目:
	//   1) 龙棋士的伪装单位(conf 1646 / base 9006)—— 它是载体,不是护盾内精灵;
	//      不剔会在进战瞬间先闪一下它,且它的体重区间(10~100g)会把百分位算成 100
	//      → 误命中「大块头」标签(用户反馈「刚进战斗先显示大块头然后消失」)。
	//   2) 解析产生的无效条目(conf=0、身高体重全 0,如把某个 uid 当成 nature)。
	kept := units[:0]
	for _, u := range units {
		if u.Conf == 0 || (u.HeightCM == 0 && u.WeightG == 0) {
			continue
		}
		if u.Conf == dragonDisguiseConf || u.Base == dragonDisguiseBase {
			continue
		}
		// nature 是 1~30 的小 id;明显超界的说明字段对错了,清掉免得显示乱码。
		if u.Nature > 255 {
			u.Nature = 0
		}
		kept = append(kept, u)
	}
	units = kept
	// 日志降噪(用户反馈「龙棋士日志挤占太多,关键日志被冲掉」):
	// 每场战斗/每次换人都重打一遍全部单位,一场 7 只的对战就刷 8 行 —— 实测占全天
	// 日志 42%。改为:汇总行照打,单位明细**按 conf 去重**(同一形态只打一次),
	// 既保留排查所需信息,又不会重复刷屏。
	if len(units) > 0 {
		log.Printf("龙棋士战斗单位: 解析到 %d 只", len(units))
	}
	for _, u := range units {
		if dragonLoggedConf[u.Conf] {
			continue
		}
		dragonLoggedConf[u.Conf] = true
		log.Printf("  战斗单位 conf=%d base=%d name=%q lv=%d nature=%d h=%d w=%d voice=%d shiny=%v",
			u.Conf, u.Base, u.Name, u.Level, u.Nature, u.HeightCM, u.WeightG, u.Voice, u.Shiny)
	}
	cs := p.conns[conn]
	if cs == nil {
		return
	}
	if cs.dragon == nil {
		cs.dragon = newDragonTracker(cs.res)
	}
	ts := cs.dragon
	// **只保留敌方**单位:我方(背包里带来的 6 只)不该出现在「奇遇透视」里。
	// side 判得出时只留 enemy;全都判不出时(如 0x132c 结算,无 side 标记)全留。
	hasEnemy := false
	for _, u := range units {
		if u.Side == "enemy" {
			hasEnemy = true
			break
		}
	}
	ts.battle = ts.battle[:0]
	for _, u := range units {
		if hasEnemy && u.Side != "enemy" {
			continue
		}
		ts.battle = append(ts.battle, dragonBattleUnit{unit: u, seenAt: now})
	}
	ts.battleAt = now
	p.pushDragon(conn, now)
}

// battleUnitToDragonPet 把一条战斗单位转成 DragonPet(带性格)。
//
// 战斗 PetData 的 conf 是 **conf_id**(如 3004002)而不是 npc 的 npc_cfg_id:
// 品名要靠 ConfID → 品种名。gamedata 用 Species(confID) 查名(与 0x1346 同路)。
//
// trustNature:只有**龙棋士战斗**(挑战目标在龙棋士表里)的敌方单位,战斗 PetData
// 的 nature 才是真性格;普通野生战斗里的 nature 是占位值(实测战斗里显示 30 踏实,
// 捕获后是 16 警惕 → 对不上),不可信 → 不显示(用户实测反馈)。
func (p *Pipeline) battleUnitToDragonPet(u scene.BattleUnit, trustNature bool) server.DragonPet {
	d := server.DragonPet{
		ID:     strconv.FormatUint(u.Gid, 10),
		CfgID:  int32(u.Conf),
		Lv:     int32(u.Level),
		Height: int32(u.HeightCM),
		Weight: int32(u.WeightG),
		Voice:  int32(u.Voice),
		Shiny:  u.Shiny,
	}
	if u.Name != "" {
		d.Name = u.Name
	} else if n := p.db.Species(u.Conf); n != "" {
		d.Name = n
	}
	// 图:用 base_conf_id → PetImageByBase(0x1346 里已有这套);缺则用 conf。
	if u.Base != 0 {
		d.Img = p.db.PetImageByBase(u.Base, u.Shiny).Head
	}
	if d.Img == "" {
		d.Img = p.db.PetImage(u.Conf, u.Shiny).Head
	}
	// 性格:**只在龙棋士战斗里可信**。普通野生战斗的 PetData nature 是占位值
	// (实测战斗显示 30 踏实,捕获后是 16 警惕 → 对不上),不要显示。
	if trustNature && u.Nature != 0 {
		if nm := p.db.Nature(u.Nature); nm != "" {
			d.Nature = nm
			d.NatureEffect = natureEffectText(p.db, u.Nature)
		}
	}
	// 性别:战斗 PetData 的 gender(8) 直接给出(1=雄 2=雌),与宠物列表同一套编码。
	if g := gamedata.GenderName(u.Gender); g != "" {
		d.Gender = g
	}
	// 身高/体重百分位:与宠物列表同一口径(pet.SizePercentile,保留 4 位小数)。
	// 需要该形态的身高/体重区间(base_conf_id → PETBASE_CONF);区间缺失时留空。
	if u.Base != 0 {
		if info, ok := p.db.PetBase(u.Base); ok {
			if info.HeightHigh > info.HeightLow {
				lo := float64(info.HeightLow) / 100
				hi := float64(info.HeightHigh) / 100
				cur := float64(u.HeightCM) / 100
				if hi > lo {
					v := (cur - lo) / (hi - lo) * 100
					if v < 0 {
						v = 0
					} else if v > 100 {
						v = 100
					}
					v = math.Round(v*10000) / 10000
					d.HeightPct = &v
				}
			}
			if info.WeightHigh > info.WeightLow {
				lo := float64(info.WeightLow) / 1000
				hi := float64(info.WeightHigh) / 1000
				cur := float64(u.WeightG) / 1000
				if hi > lo {
					v := (cur - lo) / (hi - lo) * 100
					if v < 0 {
						v = 0
					} else if v > 100 {
						v = 100
					}
					v = math.Round(v*10000) / 10000
					d.WeightPct = &v
				}
			}
		}
	}
	// 体型/嗓音标签(大块头/小不点/婉转声/粗嗓门):与宠物列表同一套判据 ——
	// 体重看**百分位**窗口、嗓音看原值窗口(见 pet.FillSizeMedals)。
	d.SizeTags = p.dragonSizeTags(u)
	return d
}

// dragonSizeTags 按体重百分位/嗓音值匹配 4 枚自动奖牌,返回命中的名字。
// 与 pet.FillSizeMedals 同口径:百分位保留 4 位小数后再比窗口。
func (p *Pipeline) dragonSizeTags(u scene.BattleUnit) []string {
	var out []string
	// 体重百分位:需要该形态的体重区间(base_conf_id → PETBASE_CONF)。
	var weightPct *float64
	if u.Base != 0 && u.WeightG > 0 {
		if info, ok := p.db.PetBase(u.Base); ok && info.WeightHigh > info.WeightLow {
			lo := float64(info.WeightLow) / 1000
			hi := float64(info.WeightHigh) / 1000
			cur := float64(u.WeightG) / 1000
			if hi > lo {
				v := (cur - lo) / (hi - lo) * 100
				if v < 0 {
					v = 0
				}
				if v > 100 {
					v = 100
				}
				v = math.Round(v*10000) / 10000
				weightPct = &v
			}
		}
	}
	for _, m := range p.db.SizeMedals() {
		switch m.Dim {
		case gamedata.MedalDimWeight:
			if weightPct == nil {
				continue
			}
			if *weightPct < float64(m.Low) || *weightPct > float64(m.High) {
				continue
			}
		case gamedata.MedalDimVoice:
			if u.Voice < int64(m.Low) || u.Voice > int64(m.High) {
				continue
			}
		default:
			continue
		}
		out = append(out, m.Name)
	}
	return out
}

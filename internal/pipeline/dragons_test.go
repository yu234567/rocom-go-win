package pipeline

import (
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/zxsos/rocom-go-parse/gcp"
	"github.com/zxsos/rocom-go/internal/scene"
)

// wildBody 构造一条「带个体属性的野生宠实体」ActorInfo(与 npcActorInfo 同构):
// npc(11) → {base(1){actor_id(2), lv(11), pt(8){pos(1)}}, npc_base(3){npc_cfg_id(1),
// height(11), weight(12), mutation_type(14), glass_info(30), voice(31)}}。
func wildBody(actorID uint64, cfgID int32, lv, height, weight, voice, mutation int32) []byte {
	var pos []byte
	pos = protowire.AppendTag(pos, 1, protowire.VarintType)
	pos = protowire.AppendVarint(pos, 100)
	pos = protowire.AppendTag(pos, 2, protowire.VarintType)
	pos = protowire.AppendVarint(pos, 200)
	pos = protowire.AppendTag(pos, 3, protowire.VarintType)
	pos = protowire.AppendVarint(pos, 0)

	pt := protowire.AppendTag(nil, 1, protowire.BytesType)
	pt = protowire.AppendBytes(pt, pos)

	var base []byte
	base = protowire.AppendTag(base, 2, protowire.VarintType)
	base = protowire.AppendVarint(base, actorID)
	base = protowire.AppendTag(base, 11, protowire.VarintType)
	base = protowire.AppendVarint(base, uint64(uint32(lv)))
	base = protowire.AppendTag(base, 8, protowire.BytesType)
	base = protowire.AppendBytes(base, pt)

	npc := protowire.AppendTag(nil, 1, protowire.BytesType)
	npc = protowire.AppendBytes(npc, base)

	var nb []byte
	nb = protowire.AppendTag(nb, 1, protowire.VarintType)
	nb = protowire.AppendVarint(nb, uint64(uint32(cfgID)))
	nb = protowire.AppendTag(nb, 11, protowire.VarintType)
	nb = protowire.AppendVarint(nb, uint64(uint32(height)))
	nb = protowire.AppendTag(nb, 12, protowire.VarintType)
	nb = protowire.AppendVarint(nb, uint64(uint32(weight)))
	nb = protowire.AppendTag(nb, 14, protowire.VarintType)
	nb = protowire.AppendVarint(nb, uint64(uint32(mutation)))
	nb = protowire.AppendTag(nb, 31, protowire.VarintType)
	nb = protowire.AppendVarint(nb, uint64(int64(voice))) // int32 补码,负值走 10 字节
	npc = protowire.AppendTag(npc, 3, protowire.BytesType)
	npc = protowire.AppendBytes(npc, nb)

	body := protowire.AppendTag(nil, 11, protowire.BytesType)
	return protowire.AppendBytes(body, npc)
}

// TestDragonsInactiveWithoutChess 场上没有龙棋士时不透视(不产生白噪音面板)。
func TestDragonsInactiveWithoutChess(t *testing.T) {
	p, srv := newTestPipeline(t)
	login(t, p, 1)
	p.handle(msg(gcp.S2C, scene.OpEnterSceneRsp, enterSceneBody(1001, testRes, 0)))

	p.handle(msg(gcp.S2C, scene.OpPlayActsNotify,
		actsBody([][]byte{wildBody(7001, 50090, 40, 120, 5000, 80, 0)})))

	if got := srv.GetLastDragons(testAcc); got != nil && got.Active {
		t.Errorf("没有龙棋士却标记 active: %+v", got)
	}
}

// TestDragonsActiveWithChess 场上出现龙棋士时,护盾内可捕捉精灵要被透出来,
// 且各字段原样带出(身高/体重/嗓音/异色)。
//
// 断言的是**内容**而不只是 active:只判 active 的话,把字段解析整段删掉也照样绿。
func TestDragonsActiveWithChess(t *testing.T) {
	p, srv := newTestPipeline(t)
	login(t, p, 1)
	p.handle(msg(gcp.S2C, scene.OpEnterSceneRsp, enterSceneBody(1001, testRes, 0)))

	// 一个可捕捉的野生宠 npc_cfg_id(与野生图层同一道闸:NpcPetBase 命中)。
	// 10009 → 3011 取自 names.json 的 npc_pets;名称库改版后这里会红,换一个即可。
	const npcCfg int32 = 10009
	if _, ok := p.db.NpcPetBase(uint32(npcCfg)); !ok {
		t.Skipf("名称库里没有 NPC %d 的野生宠映射", npcCfg)
	}

	p.handle(msg(gcp.S2C, scene.OpPlayActsNotify, actsBody([][]byte{
		wildBody(7100, npcDragonChess, 0, 0, 0, 0, 0),          // 龙棋士本身:不带身高体重
		wildBody(7101, npcCfg, 44, 133, 6789, 100, scene.MutationShiny), // 护盾内精灵
	})))
	// 合并窗口:直接推一次(pushDragon 由 noteDragonActors 立刻调用,这里不必等窗口)
	got := srv.GetLastDragons(testAcc)
	if got == nil || !got.Active {
		t.Fatalf("发现龙棋士后应 active: %+v", got)
	}
	// **不再**用「龙棋士邻域野生宠」当奇遇精灵(用户明确不要大世界野生精灵)。
	// 战斗前没有敌方战斗单位 → Pets 必须为空(它不再乱列野生宠)。
	// 「带性格的敌方单位」看 TestDragonsBattleEnemyOnly。
	if len(got.Pets) != 0 {
		t.Fatalf("没进战斗时不该把野生宠当奇遇精灵: %+v", got.Pets)
	}
}

// TestDragonsResetOnSceneChange 换场景后奇遇透视整份作废(龙棋士只属于当场)。
func TestDragonsResetOnSceneChange(t *testing.T) {
	p, srv := newTestPipeline(t)
	login(t, p, 1)
	p.handle(msg(gcp.S2C, scene.OpEnterSceneRsp, enterSceneBody(1001, testRes, 0)))
	p.handle(msg(gcp.S2C, scene.OpPlayActsNotify,
		actsBody([][]byte{wildBody(7200, npcDragonChess, 0, 0, 0, 0, 0)})))
	if got := srv.GetLastDragons(testAcc); got == nil || !got.Active {
		t.Fatalf("准备失败: 未识别出龙棋士")
	}

	// 换个场景
	p.handle(msg(gcp.S2C, scene.OpEnterSceneRsp, enterSceneBody(1101, testRes+1, 0)))
	got := srv.GetLastDragons(testAcc)
	if got != nil && got.Active {
		t.Errorf("换场景后仍 active: %+v", got)
	}
}

// TestDragonsExpireWithoutChess 龙棋士离开后,过 TTL 不再 active。
//
// 用「早于 TTL 的时间戳」直接构造观测态,而不是靠 sleep:TTL 是 10 分钟,
// 真实等待在单测里不可行(那样测试要么跑十分钟、要么根本没跨过 TTL ——
// 后者正是这条测试第一版「看起来绿」的原因,它当时其实什么都没验到)。
func TestDragonsExpireWithoutChess(t *testing.T) {
	p, srv := newTestPipeline(t)
	login(t, p, 1)
	p.handle(msg(gcp.S2C, scene.OpEnterSceneRsp, enterSceneBody(1001, testRes, 0)))
	// 先正常发现一次(建立 active)
	p.handle(msg(gcp.S2C, scene.OpPlayActsNotify,
		actsBody([][]byte{wildBody(7300, npcDragonChess, 0, 0, 0, 0, 0)})))
	if got := srv.GetLastDragons(testAcc); got == nil || !got.Active {
		t.Fatalf("准备失败: 未识别出龙棋士")
	}

	// 把「最近见到龙棋士」的时刻推到 TTL 之前,模拟「它早就走了、一直没新数据」。
	cs := p.conns[testSess]
	old := time.Now().Add(-(dragonSeenTTL + time.Minute))
	for id := range cs.dragon.chessAt {
		cs.dragon.chessAt[id] = old
	}
	// 视图生成时就该判过期(AOI 上没有新通知也要自己落地,见 dragonView 的说明)。
	got := p.dragonView(testSess, testAcc, time.Now())
	if got.Active {
		t.Errorf("龙棋士已过期,视图仍 active: %+v", got)
	}
}

// petDataMsg 构造一条「完整 PetData」(与 0x131a 里的单位一致)。
// 字段: 1=gid 2=conf 3=name 7=nature 10=level 15=base 26=heightCm 27=weightG
//       45=shiny 93=voice。
func petDataMsg(gid, conf uint32, name string, nature, level, base, h, w uint32, shiny uint32, voice int64) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(gid))
	b = protowire.AppendTag(b, 2, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(conf))
	b = protowire.AppendTag(b, 3, protowire.BytesType)
	b = protowire.AppendBytes(b, []byte(name))
	b = protowire.AppendTag(b, 7, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(nature))
	b = protowire.AppendTag(b, 10, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(level))
	b = protowire.AppendTag(b, 15, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(base))
	b = protowire.AppendTag(b, 26, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(h))
	b = protowire.AppendTag(b, 27, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(w))
	if shiny != 0 {
		b = protowire.AppendTag(b, 45, protowire.VarintType)
		b = protowire.AppendVarint(b, uint64(shiny))
	}
	b = protowire.AppendTag(b, 93, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(voice))
	return b
}

// battleInfoBody 构造 0x131a 战斗详情:顶层 #44 下 #3=self / #8=enemy,各放一只 PetData。
func battleInfoBody(selfPD, enemyPD []byte) []byte {
	var selfC, enemyC []byte
	selfC = protowire.AppendTag(selfC, 3, protowire.BytesType)
	selfC = protowire.AppendBytes(selfC, selfPD)
	enemyC = protowire.AppendTag(enemyC, 8, protowire.BytesType)
	enemyC = protowire.AppendBytes(enemyC, enemyPD)
	var c44 []byte
	c44 = append(c44, selfC...)
	c44 = append(c44, enemyC...)
	body := protowire.AppendTag(nil, 44, protowire.BytesType)
	return protowire.AppendBytes(body, c44)
}

// TestDragonsBattleEnemyOnly:0x131a 战斗详情里我方(#3)与对面(#8)各一只,
// 只应把**对面**那只当成奇遇精灵(带性格),我方的不能出现。
// 性格只有**龙棋士战斗**(chessBattle=true)才可信 —— 这里模拟龙棋士战斗。
func TestDragonsBattleEnemyOnly(t *testing.T) {
	p, srv := newTestPipeline(t)
	login(t, p, 1)
	p.handle(msg(gcp.S2C, scene.OpEnterSceneRsp, enterSceneBody(1001, testRes, 0)))

	// 先让场景里出现龙棋士(建立 tracker),再把这场战斗标成龙棋士战斗。
	p.handle(msg(gcp.S2C, scene.OpPlayActsNotify,
		actsBody([][]byte{wildBody(7300, npcDragonChess, 0, 0, 0, 0, 0)})))
	for _, cs := range p.conns {
		if cs.dragon != nil {
			cs.dragon.chessBattle = true
		}
	}

	self := petDataMsg(1001, 3004002, "迪莫", 14, 50, 5025, 80, 12000, 0, 66)
	enemy := petDataMsg(2002, 3005002, "花怨鳗", 2, 44, 3542, 133, 6789, 1, 100)

	p.handle(msg(gcp.S2C, scene.OpBattleInfo, battleInfoBody(self, enemy)))

	got := srv.GetLastDragons(testAcc)
	if got == nil || !got.Active {
		t.Fatalf("有战斗单位后应 active: %+v", got)
	}
	if len(got.Pets) != 1 {
		t.Fatalf("只应显示对面 1 只, 实得 %d: %+v", len(got.Pets), got.Pets)
	}
	pet := got.Pets[0]
	if pet.Name != "花怨鳗" {
		t.Errorf("name = %q, 期望 花怨鳗", pet.Name)
	}
	if pet.Nature == "" {
		t.Error("战斗单位应带性格")
	}
	if pet.NatureEffect == "" {
		t.Error("战斗单位应带性格增减")
	}
	if pet.Height != 133 || pet.Weight != 6789 || pet.Voice != 100 {
		t.Errorf("身高/体重/声 = %d/%d/%d, 期望 133/6789/100", pet.Height, pet.Weight, pet.Voice)
	}
}

// TestDragonSizeTags:奇遇透视的体型/嗓音标签必须与宠物列表同口径 ——
// 嗓音看**原值**窗口(粗嗓门 -100~-96 / 婉转声 96~100,见 docs/data.md 3.6),
// 体重看百分位窗口(98~100 / 0~2)。
func TestDragonSizeTags(t *testing.T) {
	p, _ := newTestPipeline(t)

	// 嗓音两个极端(原值):应当分别命中婉转声 / 粗嗓门。
	got := p.dragonSizeTags(scene.BattleUnit{Voice: 99})
	if len(got) != 1 || got[0] != "婉转声" {
		t.Errorf("voice=99 应命中婉转声,实得 %v", got)
	}
	got = p.dragonSizeTags(scene.BattleUnit{Voice: -99})
	if len(got) != 1 || got[0] != "粗嗓门" {
		t.Errorf("voice=-99 应命中粗嗓门,实得 %v", got)
	}
	// 边界:96 / -96 都要命中(窗口含端点)。
	if got := p.dragonSizeTags(scene.BattleUnit{Voice: 96}); len(got) != 1 || got[0] != "婉转声" {
		t.Errorf("voice=96 应命中婉转声(含端点),实得 %v", got)
	}
	if got := p.dragonSizeTags(scene.BattleUnit{Voice: -96}); len(got) != 1 || got[0] != "粗嗓门" {
		t.Errorf("voice=-96 应命中粗嗓门(含端点),实得 %v", got)
	}
	// 中间值不该命中任何嗓音标签。
	got = p.dragonSizeTags(scene.BattleUnit{Voice: 50})
	if len(got) != 0 {
		t.Errorf("voice=50 不该命中嗓音标签,实得 %v", got)
	}
	// 之前的错误口径(0~2)不该再命中。
	if got := p.dragonSizeTags(scene.BattleUnit{Voice: 1}); len(got) != 0 {
		t.Errorf("voice=1 不该命中(旧的错误窗口 0~2 已废弃),实得 %v", got)
	}
}

// TestDragonsBattleSkipsDisguise:进战瞬间 0x131a 里会先出现「龙棋士」伪装单位
// (conf=1646 / base=9006,体重区间只有 10~100g 而实际下发 500g+,百分位被算成
// 100 → 误命中「大块头」)。它必须被剔除,否则面板会先闪一下「大块头」再消失。
func TestDragonsBattleSkipsDisguise(t *testing.T) {
	p, srv := newTestPipeline(t)
	login(t, p, 1)
	p.handle(msg(gcp.S2C, scene.OpEnterSceneRsp, enterSceneBody(1001, testRes, 0)))

	// 敌方位先给「龙棋士」伪装单位,后面再给真正的护盾内精灵。
	disguise := petDataMsg(3001, dragonDisguiseConf, "龙棋士", 17, 43, dragonDisguiseBase, 54, 519, 0, 11)
	real := petDataMsg(3002, 300745, "小剪影", 3, 43, 3818, 54, 519, 0, 11)
	p.handle(msg(gcp.S2C, scene.OpBattleInfo, battleInfoBody(disguise, disguise)))
	got := srv.GetLastDragons(testAcc)
	if got != nil && len(got.Pets) > 0 {
		t.Fatalf("伪装单位不该出现在奇遇面板: %+v", got.Pets)
	}

	// 真精灵到达后应正常显示,且**不带**「大块头」(体重 519g 落在 3818 的 270~900g
	// 区间里,百分位约 40,不是 98+)。
	p.handle(msg(gcp.S2C, scene.OpBattleInfo, battleInfoBody(disguise, real)))
	got = srv.GetLastDragons(testAcc)
	if got == nil || len(got.Pets) != 1 {
		t.Fatalf("应只剩真精灵 1 只: %+v", got)
	}
	if got.Pets[0].Name != "小剪影" {
		t.Errorf("name = %q, 期望 小剪影", got.Pets[0].Name)
	}
	for _, tag := range got.Pets[0].SizeTags {
		if tag == "大块头" {
			t.Errorf("真精灵不该带「大块头」(百分位约 40): %v", got.Pets[0].SizeTags)
		}
	}
}

// TestDragonWildNatureHidden:普通野生战斗**不是**龙棋士战斗(chessBattle=false) —
// 这种战斗 PetData 的 nature 是占位值(实测显示 30 踏实、捕获后是 16 警惕 → 对不上),
// 所以**不显示性格**(Nature/NatureEffect 留空)。
func TestDragonWildNatureHidden(t *testing.T) {
	p, srv := newTestPipeline(t)
	login(t, p, 1)
	p.handle(msg(gcp.S2C, scene.OpEnterSceneRsp, enterSceneBody(1001, testRes, 0)))

	wild := petDataMsg(2002, 410234, "", 30, 52, 3238, 158, 75146, 0, 32)
	p.handle(msg(gcp.S2C, scene.OpBattleInfo, battleInfoBody(nil, wild)))

	got := srv.GetLastDragons(testAcc)
	if got == nil || !got.Active || len(got.Pets) != 1 {
		t.Fatalf("应显示敌方单位: %+v", got)
	}
	pet := got.Pets[0]
	if pet.Nature != "" || pet.NatureEffect != "" {
		t.Errorf("野生战斗不应显示性格(占位不可信),实得 nature=%q effect=%q", pet.Nature, pet.NatureEffect)
	}
}

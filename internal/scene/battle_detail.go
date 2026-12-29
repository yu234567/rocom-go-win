package scene

import (
	"sort"
	"strconv"

	"google.golang.org/protobuf/encoding/protowire"
)

// 龙棋士战斗相关 opcode(实包标定,见 BearingSteel/rocom-wallheck-win)。
const (
	OpBattleInfo   = 0x131a // 战斗详情(带双方完整 PetData,含性格)
	OpBattleSwitch = 0x1324 // 换人:对面上场单位的完整 PetData
)

// 龙龙骰奇遇(龙棋士)的「战斗详情」解析。
//
// 来源(参照 BearingSteel/rocom-wallheck-win 的实战标定):
//
//	0x131a 战斗详情 —— 带双方单位的**完整 PetData**
//	                   (conf/base/名字/等级/性格/身高/体重/嗓音/异色)
//	0x132c ZONE_BATTLE_FINISH_NOTIFY —— 战斗结束,同样带双方单位
//	0x1316 ZONE_BATTLE_ENTER_NOTIFY  —— 进战: #6 > #5 我方 / #6 > #6 对面
//	0x1324 换人 —— 对面上场单位的完整 PetData
//
// 这是「奇遇看性格」的关键:**场景 AOI 的野生宠没有性格**(npc_base.nature 恒占位 30),
// 而**战斗里的 PetData 带真实性格** —— 奇遇里能看到性格就是这个原因。

// BattleUnit 是战斗详情里的一方单位(只取奇遇透视关心的字段)。
type BattleUnit struct {
	Gid      uint64
	Name     string
	Conf     uint32 // conf_id
	Base     uint32 // base_conf_id
	Level    uint32
	Nature   uint32 // PetData.nature(7) → gamedata.Nature(id) 得名字
	Gender   uint32 // PetData.gender(8):1=雄 2=雌(0=未知)
	HeightCM uint32 // 26
	WeightG  uint32 // 27
	Voice    int64  // 93(有符号)
	Shiny    bool   // 45
	Blood    uint32 // 47
	// Side 是阵营:"self"(我方)/ "enemy"(对面)/ ""(未知)。
	// 两处来源:0x131a 的 #44 容器下 #3=self / #8=enemy;0x1316 的 #6 下 #5=self / #6=enemy。
	Side string
	// FieldNums 是该单位 PetData 里出现过的全部字段号(升序)。仅诊断用:排查
	// 「战斗里能否拿到真性格」等 —— 看有没有 attribute_new_info(75) 等字段。
	FieldNums []int32
}

// battleUnitOf 认一条「完整 PetData」:
// 判据 = 有 conf(#2) + 等级(#10) + 身高体重(#26/#27 至少一个)。
// 与 wallheck 的 petUnitOf 同口径(它在真实流量上能正确认出双方单位)。
func battleUnitOf(fields []protowireField) (BattleUnit, bool) {
	var u BattleUnit
	var hasConf, okLen bool
	for _, f := range fields {
		switch f.num {
		case 1:
			if f.typ == protowire.VarintType {
				u.Gid = f.val
			}
		case 2:
			if f.typ == protowire.VarintType {
				u.Conf, hasConf = uint32(f.val), true
			}
		case 3:
			if f.typ == protowire.BytesType {
				u.Name = string(f.bytes)
			}
		case 7:
			u.Nature = uint32(f.val)
		case 8:
			// gender(8):1=雄 2=雌(与宠物列表同一套编码,见 pet 包)。
			u.Gender = uint32(f.val)
		case 10:
			u.Level = uint32(f.val)
		case 15:
			if f.typ == protowire.VarintType {
				u.Base = uint32(f.val)
			}
		case 26:
			u.HeightCM = uint32(f.val)
		case 27:
			u.WeightG = uint32(f.val)
			okLen = true
		case 45:
			u.Shiny = f.val == 1
		case 47:
			u.Blood = uint32(f.val)
		case 93:
			u.Voice = int64(f.val)
		}
	}
	if !hasConf || u.Level == 0 || (!okLen && u.HeightCM == 0) {
		return BattleUnit{}, false
	}
	// 字段号清单(升序·去重)—— 诊断「战斗 PetData 里到底带了哪些字段」用。
	for _, f := range fields {
		u.FieldNums = append(u.FieldNums, int32(f.num))
	}
	sort.Slice(u.FieldNums, func(i, j int) bool { return u.FieldNums[i] < u.FieldNums[j] })
	return u, true
}

// protowireField 是扫出来的一条字段(只用于内部递归)。
type protowireField struct {
	num   protowire.Number
	typ   protowire.Type
	val   uint64
	bytes []byte
}

func scanRawFields(b []byte) []protowireField {
	var out []protowireField
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return out
		}
		b = b[n:]
		f := protowireField{num: num, typ: typ}
		switch typ {
		case protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return out
			}
			f.val = v
			b = b[m:]
		case protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return out
			}
			f.bytes = v
			b = b[m:]
		case protowire.Fixed32Type:
			if len(b) < 4 {
				return out
			}
			b = b[4:]
		case protowire.Fixed64Type:
			if len(b) < 8 {
				return out
			}
			b = b[8:]
		default:
			return out
		}
		out = append(out, f)
	}
	return out
}

// ParseBattleUnits 递归扫一条战斗消息(0x131a/0x132c/0x1316/0x1324 皆可),
// 捞出其中全部「完整 PetData」单位。重复(同 conf/base/level/nature/height/weight)去重。
//
// Side 判定(参照 wallheck 的实包标定):
//   - 0x131a:顶层 #44 容器下 #3=self / #8=enemy(其余子字段的 #3/#8 不是阵营)。
//   - 0x1316:#6(init_info)下 #5=self / #6=enemy。
func ParseBattleUnits(body []byte) []BattleUnit {
	var out []BattleUnit
	seen := map[string]bool{}
	var walk func(b []byte, depth int, side string, parentNum protowire.Number)
	walk = func(b []byte, depth int, side string, parentNum protowire.Number) {
		if depth > 12 {
			return
		}
		fs := scanRawFields(b)
		if u, ok := battleUnitOf(fs); ok {
			u.Side = side
			key := strconv.FormatUint(uint64(u.Conf), 10) + "/" +
				strconv.FormatUint(uint64(u.Base), 10) + "/" +
				strconv.FormatUint(uint64(u.Level), 10) + "/" +
				strconv.FormatUint(uint64(u.Nature), 10) + "/" +
				strconv.FormatUint(uint64(u.HeightCM), 10) + "/" +
				strconv.FormatUint(uint64(u.WeightG), 10)
			if k, ok2 := seen[key]; !ok2 || !k {
				out = append(out, u)
				seen[key] = true
			} else if u.Side != "" {
				// 先到的可能没 side(外层先 walk 到),补上 side。
				for i := range out {
					if out[i].Conf == u.Conf && out[i].Level == u.Level && out[i].Nature == u.Nature &&
						out[i].HeightCM == u.HeightCM && out[i].WeightG == u.WeightG && out[i].Side == "" {
						out[i].Side = u.Side
						break
					}
				}
			}
		}
		for _, f := range fs {
			if f.typ == protowire.BytesType && len(f.bytes) > 0 {
				childSide := side
				// 0x131a:#44 容器下 #3=self / #8=enemy(只看 parentNum == 44 时的直接子)
				if parentNum == 44 {
					switch f.num {
					case 3:
						childSide = "self"
					case 8:
						childSide = "enemy"
					}
				}
				// 0x1316:init_info(#6)的 #5=self / #6=enemy
				if parentNum == 6 && depth == 1 {
					switch f.num {
					case 5:
						childSide = "self"
					case 6:
						childSide = "enemy"
					}
				}
				walk(f.bytes, depth+1, childSide, f.num)
			}
		}
	}
	walk(body, 0, "", 0)
	return out
}

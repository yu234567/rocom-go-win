package gamedata

// 把 gather_map.json 里「点位表没收录、但有坐标」的采集物补进候选点图层。
//
// 背景:点位表(names.json 的 pois)只收 43 个品种 3685 个点,而游戏里实际有 67 个品种
// 4856 个刷新行 —— 缺的 30 个(小/中/大型黑晶琉璃、可可果树-秋天版、蝠蝶兰、魔菇…)
// 在「全部采集物」图层里根本不出现,连图层开关都没有。
// 它们的坐标在 AREA_CONF 里(经 NPC_REFRESH_CONTENT_CONF.refresh_param 关联),
// 由 scripts/gen_gather_map.py 一并写进 gather_map.json 的 x/y/z。

import (
	"encoding/json"
)

// extraGatherRes 标记这些补充点的来源场景。gather_map 里每条带 res 字段,
// 缺省按 10003(卡洛西亚大陆)处理 —— 实测绝大多数在外,少数在 30002。
func mergeExtraGatherPOIs(kinds []POIKind, pois map[uint32][]POI, rawJSON []byte) ([]POIKind, map[uint32][]POI) {
	var gm struct {
		Refresh map[string]struct {
			N   string `json:"n"`
			I   string `json:"i"`
			X   int32  `json:"x"`
			Y   int32  `json:"y"`
			Z   int32  `json:"z"`
			Res int32  `json:"res"`
		} `json:"refresh"`
	}
	if err := json.Unmarshal(rawJSON, &gm); err != nil || len(gm.Refresh) == 0 {
		return kinds, pois
	}

	// 已有刷新点:避免与点位表重复
	have := map[int32]bool{}
	for _, list := range pois {
		for _, p := range list {
			have[p.R] = true
		}
	}

	added := 0
	perKind := map[string]int{}
	perKindIcon := map[string]string{}
	for rid, v := range gm.Refresh {
		if v.X == 0 && v.Y == 0 {
			continue // 没坐标画不出来
		}
		id := int32(0)
		for _, ch := range rid {
			if ch < '0' || ch > '9' {
				id = 0
				break
			}
			id = id*10 + int32(ch-'0')
		}
		if id == 0 || have[id] {
			continue
		}
		res := uint32(v.Res)
		if res == 0 {
			res = 10003
		}
		k := gatherKind + ":" + v.N
		pois[res] = append(pois[res], POI{K: k, R: id, X: v.X, Y: v.Y, Z: v.Z, N: v.N, I: v.I})
		have[id] = true
		perKind[k]++
		if perKindIcon[k] == "" {
			perKindIcon[k] = v.I
		}
		added++
	}
	if added == 0 {
		return kinds, pois
	}

	// 新出现的图层键要补进 POIKinds,否则前端面板里没有开关、图例也不显示。
	known := map[string]bool{}
	for _, kd := range kinds {
		known[kd.K] = true
	}
	for k, n := range perKind {
		if known[k] {
			continue
		}
		_ = n // 数量不进 POIKind:前端按点位自己数
		kinds = append(kinds, POIKind{K: k, N: k[len(gatherKind)+1:], Icon: perKindIcon[k], Collect: true})
		known[k] = true
	}
	return kinds, pois
}

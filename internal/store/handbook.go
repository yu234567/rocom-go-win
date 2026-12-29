package store

import (
	"encoding/json"

	"github.com/zxsos/rocom-go/internal/pet"
)

// ReplaceHandbookGlasses 用登录包解析出的图鉴炫彩收集整体替换本账号全部记录
// (数据仅登录包携带,登录时快照替换,与 pet_medal 同理)。
func (sc *Scoped) ReplaceHandbookGlasses(records []pet.GlassCollect) error {
	rows := make([][]any, 0, len(records))
	for _, r := range records {
		rows = append(rows, []any{sc.account, r.PetBaseID, r.GlassType, r.GlassValue})
	}
	return sc.replaceAll("handbook_glass",
		`INSERT OR IGNORE INTO handbook_glass(account,pet_base_id,glass_type,glass_value) VALUES(?,?,?,?)`, rows)
}

// ReplaceHandbookCatches 用登录包解析出的图鉴捕捉次数整体替换本账号记录。
// 与 ReplaceHandbookGlasses 同理:数据只在登录时携带,故整体替换而非增量合并。
func (sc *Scoped) ReplaceHandbookCatches(records []pet.CatchCollect) error {
	rows := make([][]any, 0, len(records))
	for _, r := range records {
		if r.Success == 0 {
			continue // 没收集过的品种不落库,查表即「亮/不亮」
		}
		rows = append(rows, []any{sc.account, r.PetBaseID, r.Success})
	}
	return sc.replaceAll("handbook_catch",
		`INSERT OR REPLACE INTO handbook_catch(account,pet_base_id,success_count) VALUES(?,?,?)`, rows)
}

// ListHandbookCatches 返回本账号「图鉴已收集品种 → 成功捕捉次数」。
func (sc *Scoped) ListHandbookCatches() (map[uint32]uint32, error) {
	rows, err := sc.rdb.Query(
		`SELECT pet_base_id,success_count FROM handbook_catch WHERE account=?`, sc.account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uint32]uint32{}
	for rows.Next() {
		var base, n uint32
		if rows.Scan(&base, &n) == nil {
			out[base] = n
		}
	}
	return out, rows.Err()
}

// ListHandbookGlasses 返回本账号全部图鉴炫彩收集(按品种、类型、值排序)。
func (sc *Scoped) ListHandbookGlasses() ([]pet.GlassCollect, error) {
	rows, err := sc.rdb.Query(
		`SELECT pet_base_id,glass_type,glass_value FROM handbook_glass WHERE account=? ORDER BY pet_base_id,glass_type,glass_value`,
		sc.account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pet.GlassCollect
	for rows.Next() {
		var r pet.GlassCollect
		if err := rows.Scan(&r.PetBaseID, &r.GlassType, &r.GlassValue); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PetTypesByBase 返回本账号**历史上出现过**的每个形态(base_conf_id)的系别与系别图标。
//
// 为什么不止查 pets:系别(PetData.skill_dam_type)是**个体属性**,配置表里没有 ——
// 图鉴里已收集、但当前仓库里没有个体的形态(抓到过又放生/合成),光看 pets 拿不到系别,
// 前端展示卡(自定义展示/图鉴)就会出现「没属性」的卡(用户 2026-12-25 反馈)。
// 事件表存了历史获得宠物的完整 PetView(含 types/typeIcons),与 pets 一起取并集。
//
// 取值口径:每个 base 取第一条非空的 types/typeIcons(同形态系别固定,重复出现不影响)。
func (sc *Scoped) PetTypesByBase() (map[uint32]PetTypes, error) {
	out := map[uint32]PetTypes{}
	collect := func(query string) error {
		rows, err := sc.rdb.Query(query, sc.account)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var base uint32
			var data string
			if err := rows.Scan(&base, &data); err != nil {
				continue
			}
			if _, ok := out[base]; ok {
				continue
			}
			var v struct {
				Types     []string `json:"types"`
				TypeIcons []string `json:"typeIcons"`
			}
			if json.Unmarshal([]byte(data), &v) != nil || len(v.Types) == 0 {
				continue
			}
			out[base] = PetTypes{Types: v.Types, TypeIcons: v.TypeIcons}
		}
		return rows.Err()
	}
	if err := collect(`SELECT base_conf_id, data FROM pets WHERE account=?`); err != nil {
		return nil, err
	}
	if err := collect(`SELECT json_extract(data,'$.baseConfId'), data FROM events WHERE account=?`); err != nil {
		return nil, err
	}
	return out, nil
}

// PetTypes 某形态的系别(中文名)与对应图标(与 Types 一一对应,无图为空串)。
type PetTypes struct {
	Types     []string `json:"types"`
	TypeIcons []string `json:"typeIcons"`
}

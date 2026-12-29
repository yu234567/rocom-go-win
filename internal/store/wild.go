package store

// 稀有野生宠的持久记录。
//
// 之前野生宠只在连接/场景会话内存里跟踪:重启 exe 或断线重连后,地图上刚看到的
// 异色/炫彩/±100 满声/污染等稀有标记就全没了。这里把「稀有」个体按
// (account, world_owner, scene_res, actor_id) 落库,重连/换场景重建 tracker 时
// 从库里恢复成「最后所见」灰点(见 pipeline.resetWilds)。

// WildRare 一只稀有野生宠的持久字段(与 pipeline.wildPet 对应)。
type WildRare struct {
	ActorID    uint64
	CfgID      int32
	Lv         int32
	Height     int32
	Weight     int32
	Voice      int32
	Mutation   int32
	GlassType  int32
	GlassValue int32
	X, Y, Z    int32
	SeenAt     int64
}

// SaveWildRare 保存/更新一只稀有野生宠。
func (s *Store) SaveWildRare(account, worldOwner string, res int32, w WildRare) error {
	_, err := s.db.Exec(`
INSERT INTO wild_rare(account, world_owner, res, actor_id, cfg_id, lv, height, weight,
  voice, mutation, glass_type, glass_value, x, y, z, seen_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(account, world_owner, res, actor_id) DO UPDATE SET
  cfg_id=excluded.cfg_id, lv=excluded.lv, height=excluded.height, weight=excluded.weight,
  voice=excluded.voice, mutation=excluded.mutation, glass_type=excluded.glass_type,
  glass_value=excluded.glass_value, x=excluded.x, y=excluded.y, z=excluded.z,
  seen_at=excluded.seen_at`,
		account, worldKey(worldOwner), res, int64(w.ActorID), w.CfgID, w.Lv,
		w.Height, w.Weight, w.Voice, w.Mutation, w.GlassType, w.GlassValue,
		w.X, w.Y, w.Z, w.SeenAt)
	return err
}

// DeleteWildRare 删除一只被捉走/确认消失的稀有野生宠。
func (s *Store) DeleteWildRare(account, worldOwner string, res int32, actorID uint64) error {
	_, err := s.db.Exec(`DELETE FROM wild_rare WHERE account=? AND world_owner=? AND res=? AND actor_id=?`,
		account, worldKey(worldOwner), res, int64(actorID))
	return err
}

// WildRareList 返回该账号在该世界/场景下保存的稀有野生宠(调用方按 seen_at 过期判断)。
func (s *Store) WildRareList(account, worldOwner string, res int32) []WildRare {
	out := []WildRare{}
	rows, err := s.rdb.Query(`
SELECT actor_id, cfg_id, lv, height, weight, voice, mutation, glass_type, glass_value,
  x, y, z, seen_at
FROM wild_rare WHERE account=? AND world_owner=? AND res=?`, account, worldKey(worldOwner), res)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var w WildRare
		var actor int64
		if rows.Scan(&actor, &w.CfgID, &w.Lv, &w.Height, &w.Weight, &w.Voice,
			&w.Mutation, &w.GlassType, &w.GlassValue, &w.X, &w.Y, &w.Z, &w.SeenAt) == nil {
			w.ActorID = uint64(actor)
			out = append(out, w)
		}
	}
	return out
}

// ClearWildRare 删除该账号的**全部**稀有野生宠持久记录(用户点「一键清理」时调)。
// 按账号删(不按场景):清理是「把这些标记都清掉」,用户不会区分哪张图上的。
func (s *Store) ClearWildRare(account string) error {
	_, err := s.db.Exec(`DELETE FROM wild_rare WHERE account=?`, account)
	return err
}

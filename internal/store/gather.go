package store

// 采集物「采到过」的持久记录,按**世界**区分(见 store.go 里 gather_picked 表的说明)。
//
// 与 star_state 的关系:后者记的是「星星/采集物在**本账号**的进度」,采集物借它的
// StarGathered 状态标记自己采过的点。但采集物的正确归属单位是「世界」而非「账号」——
// 在别人世界采的点写进自己的行,会让**自己世界**里同 id 的刷新点莫名变灰。
// 故独立成表,键为 (account, world_owner, refresh_id)。

// worldKey 归一化「世界」标识:空串表示未知(退化成按账号隔离的旧行为)。
func worldKey(owner string) string {
	if owner == "" {
		return "-"
	}
	return owner
}

// GatherPickedAt 返回某账号在**某个世界**里「采到过的刷新点 → 采集时刻(unix 秒)」。
func (s *Store) GatherPickedAt(account, worldOwner string) map[int32]int64 {
	out := map[int32]int64{}
	rows, err := s.rdb.Query(
		`SELECT refresh_id, picked_at FROM gather_picked WHERE account=? AND world_owner=?`,
		account, worldKey(worldOwner))
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var rid int32
		var at int64
		if rows.Scan(&rid, &at) == nil {
			out[rid] = at
		}
	}
	return out
}

// SetGatherPicked 记录某个世界里某个刷新点被采过。
func (s *Store) SetGatherPicked(account, worldOwner string, refreshID int32, at int64) error {
	_, err := s.db.Exec(
		`INSERT INTO gather_picked(account, world_owner, refresh_id, picked_at) VALUES(?,?,?,?)
		 ON CONFLICT(account, world_owner, refresh_id) DO UPDATE SET picked_at=excluded.picked_at`,
		account, worldKey(worldOwner), refreshID, at)
	return err
}

// MigrateGatherPickedFromStars 把旧版记在 star_state(StarGathered)里的采集点搬到新表。
//
// 旧版不区分世界,一律算作「自己世界」的进度 —— 这是它当时唯一能表达的含义。
// 迁移后 star_state 里的 StarGathered 行**保留不动**(旧代码/旧前端仍可能读它们),
// 新记录只写 gather_picked。启动时调一次即可,重复调用无副作用。
func (s *Store) MigrateGatherPickedFromStars(selfOwner string) error {
	_, err := s.db.Exec(
		`INSERT OR IGNORE INTO gather_picked(account, world_owner, refresh_id, picked_at)
		 SELECT account, ?, refresh_id, updated_at FROM star_state WHERE state=?`,
		worldKey(selfOwner), StarGathered)
	return err
}

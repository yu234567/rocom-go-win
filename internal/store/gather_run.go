package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"
)

// 跑图记录(GatherRun):一次「开始记录 → 结束记录」的采集物收集清单。
//
// 与 gather_picked 的区别:gather_picked 是「这个世界这个点被采过」的长期去重表
// (22 小时刷新周期,前端据此把候选点淡化);这里记的是**一次跑图**里实际采到了
// 什么 —— 给玩家自己看的记录本:开始记录、采一批、结束记录,一条一条存下来,
// 能翻历史、能看每次采了多少、采了哪些品种。
//
// 表结构见 store.go 的 gather_run / gather_run_item。
type GatherRun struct {
	ID        string          `json:"id"`
	Account   string          `json:"account"`
	Label     string          `json:"label"`
	StartedAt int64           `json:"startedAt"` // unix 秒
	EndedAt   int64           `json:"endedAt"`   // 0 = 进行中
	SceneRes  int32           `json:"sceneRes"`
	Items     []GatherRunItem `json:"items"`
}

// GatherRunItem 是一条跑图记录里采到的一个刷新点。
type GatherRunItem struct {
	RID     int32  `json:"rid"`     // 刷新点 id(= gather_picked.refresh_id)
	Name    string `json:"name"`    // 品种名(向阳花/黑晶琉璃…)
	Icon    string `json:"icon"`    // 图标路径 worldmap/xxx.webp;空串=前端回退图层图标
	X       int32  `json:"x"`       // 世界坐标(厘米)
	Y       int32  `json:"y"`
	Z       int32  `json:"z"`
	Count   int64  `json:"count"`   // 本次跑图采到几次(同点重复采会累加)
	FirstAt int64  `json:"firstAt"` // 第一次采到的时刻(unix 秒)
	LastAt  int64  `json:"lastAt"`  // 最后一次采到的时刻(unix 秒)
}

// newRunID 生成跑图记录 id:时间戳 + 4 字节随机串,免引入额外依赖。
func newRunID(now time.Time) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return "run-" + now.UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b)
}

// CreateGatherRun 新建一次跑图记录(状态:进行中,ended_at 为空)。
// 返回的 id 由服务端生成;前端「开始记录」拿到它后,后面结束记录都带这个 id。
func (s *Store) CreateGatherRun(account, label string, sceneRes int32, startedAt int64) (*GatherRun, error) {
	if account == "" {
		return nil, errors.New("account 不能为空")
	}
	if startedAt == 0 {
		startedAt = time.Now().Unix()
	}
	run := &GatherRun{
		ID:        newRunID(time.Unix(startedAt, 0)),
		Account:   account,
		Label:     label,
		StartedAt: startedAt,
		SceneRes:  sceneRes,
		Items:     []GatherRunItem{},
	}
	_, err := s.db.Exec(
		`INSERT INTO gather_run(id, account, label, started_at, ended_at, scene_res) VALUES(?,?,?,?,NULL,?)`,
		run.ID, run.Account, run.Label, run.StartedAt, run.SceneRes)
	if err != nil {
		return nil, err
	}
	return run, nil
}

// AddGatherRunItem 往一次跑图记录里加一条采到的采集物。
// 同一刷新点重复采到 → count +1、last_at 更新(不新增一行)。
func (s *Store) AddGatherRunItem(runID string, it GatherRunItem) error {
	if runID == "" {
		return errors.New("runId 不能为空")
	}
	if it.FirstAt == 0 {
		it.FirstAt = time.Now().Unix()
	}
	if it.LastAt == 0 {
		it.LastAt = it.FirstAt
	}
	_, err := s.db.Exec(
		`INSERT INTO gather_run_item(run_id, rid, name, icon, x, y, z, count, first_at, last_at)
		 VALUES(?,?,?,?,?,?,?,1,?,?)
		 ON CONFLICT(run_id, rid) DO UPDATE SET
		   name=CASE WHEN excluded.name<>'' THEN excluded.name ELSE name END,
		   icon=CASE WHEN excluded.icon<>'' THEN excluded.icon ELSE icon END,
		   x=CASE WHEN excluded.x<>0 OR excluded.y<>0 THEN excluded.x ELSE x END,
		   y=CASE WHEN excluded.x<>0 OR excluded.y<>0 THEN excluded.y ELSE y END,
		   z=CASE WHEN excluded.x<>0 OR excluded.y<>0 THEN excluded.z ELSE z END,
		   count=count+1, last_at=excluded.last_at`,
		runID, it.RID, it.Name, it.Icon, it.X, it.Y, it.Z, it.FirstAt, it.LastAt)
	return err
}

// EndGatherRun 结束一次跑图记录(写入结束时刻;重复调用以第一次为准)。
func (s *Store) EndGatherRun(runID string, endedAt int64) error {
	if runID == "" {
		return errors.New("runId 不能为空")
	}
	if endedAt == 0 {
		endedAt = time.Now().Unix()
	}
	_, err := s.db.Exec(
		`UPDATE gather_run SET ended_at=? WHERE id=? AND ended_at IS NULL`, endedAt, runID)
	return err
}

// DeleteGatherRun 删除一次跑图记录(含它的明细)。
func (s *Store) DeleteGatherRun(runID string) error {
	if runID == "" {
		return errors.New("runId 不能为空")
	}
	if _, err := s.db.Exec(`DELETE FROM gather_run_item WHERE run_id=?`, runID); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM gather_run WHERE id=?`, runID)
	return err
}

// ListGatherRuns 返回某账号的跑图记录(新的在前),每条带明细。
// limit<=0 时默认 50 条。
func (s *Store) ListGatherRuns(account string, limit int) ([]GatherRun, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.rdb.Query(
		`SELECT id, account, label, started_at, COALESCE(ended_at,0), scene_res
		 FROM gather_run WHERE account=? ORDER BY started_at DESC, id DESC LIMIT ?`, account, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GatherRun{}
	ids := []string{}
	for rows.Next() {
		var r GatherRun
		if err := rows.Scan(&r.ID, &r.Account, &r.Label, &r.StartedAt, &r.EndedAt, &r.SceneRes); err != nil {
			continue
		}
		r.Items = []GatherRunItem{}
		out = append(out, r)
		ids = append(ids, r.ID)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	for i := range out {
		items, err := s.gatherRunItems(out[i].ID)
		if err != nil {
			return out, err
		}
		out[i].Items = items
	}
	return out, nil
}

// GetGatherRun 返回一条跑图记录(含明细);不存在时返回 nil, nil。
func (s *Store) GetGatherRun(runID string) (*GatherRun, error) {
	var r GatherRun
	err := s.rdb.QueryRow(
		`SELECT id, account, label, started_at, COALESCE(ended_at,0), scene_res
		 FROM gather_run WHERE id=?`, runID).
		Scan(&r.ID, &r.Account, &r.Label, &r.StartedAt, &r.EndedAt, &r.SceneRes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	items, err := s.gatherRunItems(runID)
	if err != nil {
		return nil, err
	}
	r.Items = items
	return &r, nil
}

// gatherRunItems 读一次跑图记录的全部明细(按首次采到时刻、rid 排序)。
func (s *Store) gatherRunItems(runID string) ([]GatherRunItem, error) {
	rows, err := s.rdb.Query(
		`SELECT rid, name, icon, x, y, z, count, first_at, last_at
		 FROM gather_run_item WHERE run_id=? ORDER BY first_at, rid`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GatherRunItem{}
	for rows.Next() {
		var it GatherRunItem
		if err := rows.Scan(&it.RID, &it.Name, &it.Icon, &it.X, &it.Y, &it.Z,
			&it.Count, &it.FirstAt, &it.LastAt); err != nil {
			continue
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

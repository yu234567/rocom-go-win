package server

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/zxsos/rocom-go/internal/store"
)

// 跑图记录 API:一次「开始记录 → 结束记录」的采集物收集清单。
//
// 与 GET /api/gathers(当前视野里的实时采集物)和 gather_picked(这个世界此点是否
// 采过)都不同:这里记的是**玩家自己的一次跑图**:开始记录后,采到的每一样东西
// 按刷新点累加;结束记录后,这一趟的清单就存进库里,可翻历史、可看统计。
//
// 端点:
//   - GET    /api/gather-runs                列出本账号的跑图记录(带明细)
//   - POST   /api/gather-runs                开始记录:新建一条记录 → 返回它的 id
//   - POST   /api/gather-runs/{id}/end       结束记录:写入结束时刻
//   - POST   /api/gather-runs/{id}/items     往记录里加一条采到的采集物(同点累加)
//   - DELETE /api/gather-runs/{id}           删除一条跑图记录

// gatherRunItemReq 是「往记录里加一条采集物」的请求体。
// 名称/图标/坐标都由前端从 gather payload(实时采集物)或 POI 点位表里带过来 ——
// 后端不查表也能存,但带了就存下来,列表展示不依赖点位表是否收录。
type gatherRunItemReq struct {
	RID   int32  `json:"rid"`   // 刷新点 id(必填)
	Name  string `json:"name"`  // 品种名
	Icon  string `json:"icon"`  // 图标路径 worldmap/xxx.webp
	X     int32  `json:"x"`     // 世界坐标(厘米)
	Y     int32  `json:"y"`
	Z     int32  `json:"z"`
	Count int64  `json:"count"` // 本次添加的数量(缺省 1;通常传 1,按次累加)
	At    int64  `json:"at"`    // 采集时刻(unix 秒;缺省=服务端当前时间)
}

// handleGatherRuns 返回本账号的跑图记录列表(新的在前,每条带明细)。
func (s *Server) handleGatherRuns(w http.ResponseWriter, r *http.Request) {
	acc := s.acct(r)
	if acc == "" {
		writeJSON(w, map[string]any{"runs": []store.GatherRun{}})
		return
	}
	runs, err := s.store.ListGatherRuns(acc, 50)
	if err != nil {
		log.Printf("列出跑图记录失败: %v", err)
		writeJSON(w, map[string]any{"runs": []store.GatherRun{}, "error": "读取失败"})
		return
	}
	for i := range runs {
		s.fillGatherRunNames(&runs[i])
	}
	writeJSON(w, map[string]any{"runs": runs})
}

// fillGatherRunNames 按刷新点 id 从点位表补全品种名/图标。
//
// 为什么要兜底:采集物采完服务器会立刻撤实体,前端「发现已采」时该刷新点多半
// 已不在实时层里,写进记录的 name/icon 往往是空的。点位表(gamedata.GatherByRefresh)
// 里有 rid → 品种名/图标,读记录时补一次,老记录也能显示出来。
func (s *Server) fillGatherRunNames(run *store.GatherRun) {
	for i := range run.Items {
		it := &run.Items[i]
		if it.Name != "" && it.Icon != "" {
			continue
		}
		if poi, ok := s.db.GatherByRefresh(it.RID); ok {
			if it.Name == "" {
				it.Name = poi.N
			}
			if it.Icon == "" && poi.I != "" {
				it.Icon = s.db.POIIconOf(poi.I)
			}
		}
	}
}

// handleGatherRunStart 开始记录:新建一条跑图记录。
// 请求体:{"label":"","sceneRes":0} —— 都可省略。返回 {"run":{...}}。
func (s *Server) handleGatherRunStart(w http.ResponseWriter, r *http.Request) {
	acc := s.acct(r)
	if acc == "" {
		http.Error(w, "没有当前账号", http.StatusBadRequest)
		return
	}
	var body struct {
		Label    string `json:"label"`
		SceneRes int32  `json:"sceneRes"`
		StartedAt int64 `json:"startedAt"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body) // 允许空请求体
	if body.StartedAt == 0 {
		body.StartedAt = time.Now().Unix()
	}
	run, err := s.store.CreateGatherRun(acc, strings.TrimSpace(body.Label), body.SceneRes, body.StartedAt)
	if err != nil {
		log.Printf("开始跑图记录失败: %v", err)
		http.Error(w, "开始记录失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.fillGatherRunNames(run)
	writeJSON(w, map[string]any{"run": run})
}

// handleGatherRunEnd 结束记录:把结束时刻写进库里。重复调用以第一次为准。
func (s *Server) handleGatherRunEnd(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("id")
	if runID == "" {
		http.Error(w, "runId 不能为空", http.StatusBadRequest)
		return
	}
	var body struct {
		EndedAt int64 `json:"endedAt"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	// 校验归属:同一账号才能结束
	if run, err := s.store.GetGatherRun(runID); err != nil {
		http.Error(w, "读取失败", http.StatusInternalServerError)
		return
	} else if run == nil {
		http.Error(w, "记录不存在", http.StatusNotFound)
		return
	} else if acc := s.acct(r); acc != "" && run.Account != acc {
		http.Error(w, "无权操作该记录", http.StatusForbidden)
		return
	}
	if err := s.store.EndGatherRun(runID, body.EndedAt); err != nil {
		log.Printf("结束跑图记录失败: %v", err)
		http.Error(w, "结束记录失败", http.StatusInternalServerError)
		return
	}
	run, err := s.store.GetGatherRun(runID)
	if err != nil || run == nil {
		http.Error(w, "读取失败", http.StatusInternalServerError)
		return
	}
	s.fillGatherRunNames(run)
	writeJSON(w, map[string]any{"run": run})
}

// handleGatherRunAddItem 往一次跑图记录里加一条采到的采集物(同刷新点累加 count)。
func (s *Server) handleGatherRunAddItem(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("id")
	if runID == "" {
		http.Error(w, "runId 不能为空", http.StatusBadRequest)
		return
	}
	var body gatherRunItemReq
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "请求体不是合法的采集物: "+err.Error(), http.StatusBadRequest)
		return
	}
	if body.RID == 0 {
		http.Error(w, "rid 不能为空", http.StatusBadRequest)
		return
	}
	run, err := s.store.GetGatherRun(runID)
	if err != nil {
		http.Error(w, "读取失败", http.StatusInternalServerError)
		return
	}
	if run == nil {
		http.Error(w, "记录不存在", http.StatusNotFound)
		return
	}
	if acc := s.acct(r); acc != "" && run.Account != acc {
		http.Error(w, "无权操作该记录", http.StatusForbidden)
		return
	}
	at := body.At
	if at == 0 {
		at = time.Now().Unix()
	}
	n := body.Count
	if n <= 0 {
		n = 1
	}
	item := store.GatherRunItem{
		RID: body.RID, Name: body.Name, Icon: body.Icon,
		X: body.X, Y: body.Y, Z: body.Z,
		FirstAt: at, LastAt: at,
	}
	// AddGatherRunItem 固定 +1;n>1 时按次数补足(同点累加语义保持一致)。
	for i := int64(0); i < n; i++ {
		if err := s.store.AddGatherRunItem(runID, item); err != nil {
			log.Printf("添加跑图采集物失败: %v", err)
			http.Error(w, "添加失败", http.StatusInternalServerError)
			return
		}
	}
	updated, err := s.store.GetGatherRun(runID)
	if err != nil || updated == nil {
		writeJSON(w, map[string]any{"ok": true})
		return
	}
	s.fillGatherRunNames(updated)
	writeJSON(w, map[string]any{"ok": true, "run": updated})
}

// handleGatherRunDelete 删除一条跑图记录(含明细)。
func (s *Server) handleGatherRunDelete(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("id")
	if runID == "" {
		http.Error(w, "runId 不能为空", http.StatusBadRequest)
		return
	}
	run, err := s.store.GetGatherRun(runID)
	if err != nil {
		http.Error(w, "读取失败", http.StatusInternalServerError)
		return
	}
	if run == nil {
		http.Error(w, "记录不存在", http.StatusNotFound)
		return
	}
	if acc := s.acct(r); acc != "" && run.Account != acc {
		http.Error(w, "无权操作该记录", http.StatusForbidden)
		return
	}
	if err := s.store.DeleteGatherRun(runID); err != nil {
		log.Printf("删除跑图记录失败: %v", err)
		http.Error(w, "删除失败", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

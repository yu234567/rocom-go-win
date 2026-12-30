package store

import (
	"testing"
)

// TestGatherRunLifecycle 校验跑图记录的基本生命周期:
// 开始(建记录) → 加采集物(同点累加) → 结束(写结束时刻) → 列表能读到。
func TestGatherRunLifecycle(t *testing.T) {
	st := newTestStore(t)
	const acc = "UID:1"

	run, err := st.CreateGatherRun(acc, "测试跑图", 101, 1000)
	if err != nil {
		t.Fatalf("开始记录失败: %v", err)
	}
	if run.ID == "" {
		t.Fatal("run.ID 为空")
	}
	if run.StartedAt != 1000 || run.EndedAt != 0 {
		t.Fatalf("时间段不对: started=%d ended=%d", run.StartedAt, run.EndedAt)
	}

	// 加两件不同采集物,其中一件同刷新点加两次 → count 累加
	// 第二次同点不带 name/icon/坐标(前端实体已撤时的常态),不能把已有值清空
	for _, it := range []GatherRunItem{
		{RID: 11, Name: "向阳花", Icon: "worldmap/a.webp", X: 1, Y: 2, Z: 3, FirstAt: 1010, LastAt: 1010},
		{RID: 22, Name: "黑晶琉璃", Icon: "worldmap/b.webp", X: 4, Y: 5, Z: 6, FirstAt: 1011, LastAt: 1011},
		{RID: 11, Name: "", Icon: "", FirstAt: 1020, LastAt: 1020},
	} {
		if err := st.AddGatherRunItem(run.ID, it); err != nil {
			t.Fatalf("添加采集物失败: %v", err)
		}
	}

	if err := st.EndGatherRun(run.ID, 1100); err != nil {
		t.Fatalf("结束记录失败: %v", err)
	}

	runs, err := st.ListGatherRuns(acc, 10)
	if err != nil {
		t.Fatalf("列出记录失败: %v", err)
	}
	if len(runs) != 1 {
		t.Fatalf("记录数 = %d, 期望 1", len(runs))
	}
	got := runs[0]
	if got.Label != "测试跑图" || got.EndedAt != 1100 || got.SceneRes != 101 {
		t.Fatalf("记录字段不对: %+v", got)
	}
	if len(got.Items) != 2 {
		t.Fatalf("采集物条目 = %d, 期望 2 (同点去重)", len(got.Items))
	}
	if got.Items[0].RID != 11 || got.Items[0].Count != 2 {
		t.Fatalf("同点累加不对: %+v", got.Items[0])
	}
	// 第二次空值不能覆盖第一次的 name/icon/坐标
	if got.Items[0].Name != "向阳花" || got.Items[0].Icon != "worldmap/a.webp" || got.Items[0].X != 1 {
		t.Fatalf("空值覆盖了已有字段: %+v", got.Items[0])
	}
	if got.Items[1].RID != 22 || got.Items[1].Count != 1 {
		t.Fatalf("第二件不对: %+v", got.Items[1])
	}
}

// TestGatherRunIsolationAndDelete 校验记录按账号隔离;删除会连带清掉明细。
func TestGatherRunIsolationAndDelete(t *testing.T) {
	st := newTestStore(t)
	r1, err := st.CreateGatherRun("UID:1", "", 0, 1000)
	if err != nil {
		t.Fatalf("账号1 开始记录: %v", err)
	}
	r2, err := st.CreateGatherRun("UID:2", "", 0, 2000)
	if err != nil {
		t.Fatalf("账号2 开始记录: %v", err)
	}
	_ = r1
	_ = r2

	// 账号1 只看到自己的
	runs1, _ := st.ListGatherRuns("UID:1", 10)
	if len(runs1) != 1 || runs1[0].Account != "UID:1" {
		t.Fatalf("账号1 看到的记录不对: %+v", runs1)
	}

	if err := st.DeleteGatherRun(r1.ID); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if got, _ := st.GetGatherRun(r1.ID); got != nil {
		t.Fatalf("删除后还能读到记录: %+v", got)
	}
	// 账号2 的记录不受影响
	if got, _ := st.GetGatherRun(r2.ID); got == nil {
		t.Fatal("误删了账号2 的记录")
	}
}

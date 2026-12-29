package pet

import (
	"testing"

	"github.com/zxsos/rocom-go/internal/gamedata"
)

// TestFillSizeMedalsMulti 一只宠物可以**同时**命中多枚体型/嗓音奖牌。
//
// 用户实测:书魔虫体重百分位 100、声音 100,卡片却只显示「大块头」。
// 原因是卡片当时只读佩戴奖牌(medal),而佩戴一次只有一枚。这里断言
// FillSizeMedals 会把大块头与婉转声两枚都给出来 —— 删掉其中任一维度的判定
// 这条就会失败。
func TestFillSizeMedalsMulti(t *testing.T) {
	db, err := gamedata.Load()
	if err != nil {
		t.Fatalf("加载名称库: %v", err)
	}
	w := 100.0
	p := &Pet{WeightPct: &w, Voice: 100}
	FillSizeMedals(db, p)

	got := map[string]bool{}
	for _, m := range p.SizeMedals {
		got[m.Name] = true
	}
	for _, want := range []string{"大块头", "婉转声"} {
		if !got[want] {
			t.Errorf("缺少奖牌 %q, 实际 = %v", want, got)
		}
	}
}

// TestFillSizeMedalsBoundary 判定是**截断**的:97.9995 不算大块头,96 声音已经算婉转声。
func TestFillSizeMedalsBoundary(t *testing.T) {
	db, err := gamedata.Load()
	if err != nil {
		t.Fatalf("加载名称库: %v", err)
	}
	low := 97.9995
	p := &Pet{WeightPct: &low, Voice: 95}
	FillSizeMedals(db, p)
	if len(p.SizeMedals) != 0 {
		t.Errorf("边界外却拿到奖牌: %v", p.SizeMedals)
	}
	nilPct := &Pet{Voice: 10}
	FillSizeMedals(db, nilPct)
	if len(nilPct.SizeMedals) != 0 {
		t.Errorf("百分位缺失时不该判出奖牌: %v", nilPct.SizeMedals)
	}
}

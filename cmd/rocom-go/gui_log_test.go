//go:build windows

package main

import "testing"

// TestTrimLogTextKeepsKeyLines 验证窗口日志裁剪后关键行(采集记录/场景切换等)还在,
// 被裁掉的是普通诊断行。
func TestTrimLogTextKeepsKeyLines(t *testing.T) {
	// 构造:大量普通诊断行 + 少量关键行(场景切换/采集记录)
	var txt string
	for i := 0; i < 200; i++ {
		txt += "2026/12/28 03:13:07 [采集诊断] 0x0137 npcID=9581427855716260657 res=30001 pt=(0,0) hasPt=false fields=[1 2 3] mark=false seen=false(rid=0) → 未认成采集物\r\n"
	}
	txt += "2026/12/28 01:41:22 场景切换: res 0 → 10003 (room 5)\r\n"
	txt += "2026/12/28 01:41:28 龙棋士战斗: 挑战 actor=9293197479564826396 cfg=29401 mut=0 nature=0\r\n"
	txt += "2026/12/28 03:07:36 采集记录:6001535(本世界累计 1820 个,来源 0x0137)\r\n"

	got := trimLogText(txt, 5000)
	if len(got) > 5000 {
		t.Errorf("裁剪后超限: %d > 5000", len(got))
	}
	for _, key := range []string{"场景切换", "龙棋士战斗", "采集记录"} {
		if !contains(got, key) {
			t.Errorf("裁剪后丢了关键行 %q", key)
		}
	}
	// 普通诊断行应大量被裁掉
	diagCount := 0
	for i := 0; i+8 <= len(got); i++ {
		if got[i:i+8] == "[采集诊断]" {
			diagCount++
		}
	}
	if diagCount > 50 {
		t.Errorf("诊断行没被裁: %d 条", diagCount)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

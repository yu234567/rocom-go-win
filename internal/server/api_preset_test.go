package server

import "testing"

// TestWebPresetImport:拖入的 web 预设经服务端暂存 → 取走后清空(刷新不重复导入)。
func TestWebPresetImport(t *testing.T) {
	s := &Server{}
	s.presetMu.Lock()
	s.pendingPreset = nil
	s.presetMu.Unlock()

	// 空时取到 nil
	if p := s.takeWebPreset(); p != nil {
		t.Fatalf("初始应为空, 实得 %v", p)
	}
	// 放一份
	n := s.SetWebPreset(map[string]any{"map.rareIconPx": "32", "map.pipZoom.v1": "11.94"})
	if n != 2 {
		t.Errorf("SetWebPreset 返回 %d, 期望 2", n)
	}
	// 取走
	got := s.takeWebPreset()
	if len(got) != 2 || got["map.rareIconPx"] != "32" {
		t.Fatalf("取到 %v", got)
	}
	// 再取应为空(一次性,防刷新重复导入)
	if again := s.takeWebPreset(); again != nil {
		t.Errorf("取走后应清空, 实得 %v", again)
	}
}

// TestIsPresetKey 守「预设键白名单」与前端 presetKeys.js 的 PRESET_KEYS 一致:
// 前端导出的每个键都必须能通过这里,否则导入端会静默丢弃。
func TestIsPresetKey(t *testing.T) {
	// 前端 PRESET_KEYS 里的全部键(除 map.* 由前缀匹配外,其余逐一列出)。
	accept := []string{
		"map.gatherLayer", "map.hdBase", "map.pipZoom.v1", "map.wildLayers.v7",
		"rangeRules.v1", "petListFilter", "showcaseCards", "eggGuessCache.v1",
	}
	for _, k := range accept {
		if !isPresetKey(k) {
			t.Errorf("预设键 %q 应被接受(前端会导出它)", k)
		}
	}
	// 不该收的(安全相关/无关):账号、管理员令牌等。
	reject := []string{"account", "adminToken", "admin-unlocked", "someOtherKey"}
	for _, k := range reject {
		if isPresetKey(k) {
			t.Errorf("键 %q 不该被当作预设(可能泄露身份/令牌)", k)
		}
	}
}

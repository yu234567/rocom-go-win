package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// web 预设的导入通道。
//
// 为什么需要这条链路:地图页的配置(图层开关/图标大小/缩放/规则…)存在**浏览器
// localStorage** 里,而 localStorage 只能由**页面脚本**写 —— exe 是原生进程,
// 不管怎么读文件都改不了浏览器的存储。故只能:
//
//	exe 拖入 JSON 文件 → POST /api/preset/web → 暂存在服务端
//	→ 自动打开 #/import-preset → 页面取走并写 localStorage → 提示完成
//
// 同一时刻只保留一份(用户是手动拖一个文件),取走后即清空,避免下次打开
// 页面又弹一次导入。

// SetWebPreset 暂存一份 web 预设(exe 拖入文件后调用)。返回键值对数量。
//
// 只接受 map[string]any 形态:预设就是 localStorage 的键值对集合,值统一按
// 字符串写回(前端那边也按字符串 setItem)。
func (s *Server) SetWebPreset(preset map[string]any) int {
	s.presetMu.Lock()
	defer s.presetMu.Unlock()
	s.pendingPreset = preset
	return len(preset)
}

// takeWebPreset 取出并清空暂存的预设。
func (s *Server) takeWebPreset() map[string]any {
	s.presetMu.Lock()
	defer s.presetMu.Unlock()
	p := s.pendingPreset
	s.pendingPreset = nil
	return p
}

// handleWebPresetGet 返回待导入的预设(前端 #/import-preset 页调用)。
// 取过一次就清空 —— 刷新页面不会再导一遍(那会覆盖掉用户刚改的设置)。
func (s *Server) handleWebPresetGet(w http.ResponseWriter, r *http.Request) {
	p := s.takeWebPreset()
	if p == nil {
		writeJSON(w, map[string]any{"preset": nil})
		return
	}
	writeJSON(w, map[string]any{"preset": p})
}

// handleWebPresetPut 接收一份 web 预设(exe 拖拽导入时调用,也可用在网页里 PUT)。
//
// 请求体支持两种形态,两种都认(拖进来的文件是哪种就按哪种处理):
//
//	{"map.poiLayers":"[]","map.rareIconPx":"32", ...}   纯键值对
//	{"preset":{...}}                                     包了一层
func (s *Server) handleWebPresetPut(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20)) // 4MB 上限
	if err != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		http.Error(w, "预设不是合法 JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	// 支持 {"preset":{...}} 的包一层形态。
	if inner, ok := raw["preset"].(map[string]any); ok {
		raw = inner
	}
	// 只收我们认识的预设键,避免把无关数据(比如管理员令牌)写进浏览器。
	// 键名清单与前端 web/src/data/presetKeys.js 的 PRESET_KEYS 保持一致 ——
	// 三处(前端导出/后端/拖入)口径必须统一,否则导出的键会被导入端过滤掉。
	clean := map[string]any{}
	for k, v := range raw {
		if isPresetKey(k) {
			clean[k] = v
		}
	}
	n := s.SetWebPreset(clean)
	writeJSON(w, map[string]any{"ok": true, "count": n, "keys": keysOf(clean)})
}

// isPresetKey 判断一个 localStorage 键是否属于 web 预设(可导入/导出)。
// 与前端 presetKeys.js 的 PRESET_KEYS 对齐。
func isPresetKey(k string) bool {
	if strings.HasPrefix(k, "map.") {
		return true
	}
	switch k {
	case "rangeRules.v1", "petListFilter", "showcaseCards", "eggGuessCache.v1":
		return true
	}
	return false
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}


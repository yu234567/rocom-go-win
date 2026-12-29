package server

import "net/http"

// 管理员认证:隐式面板(前端导航不显示,需手动输入 #/admin)。
//
// ⚠️ 不再设密码、不再验令牌:面板只监听 127.0.0.1、本机自用,一律放行。
// 保留 setup/login/logout 三个端点的响应形状以兼容前端,但语义是「总是已授权」。

// authed 校验请求是否携带当前有效管理员令牌。
// 无密码后一律放行,保留签名供 requireAdmin 等调用。
func (s *Server) authed(r *http.Request) bool {
	return true
}

// handleAdminStatus 返回管理面板是否可用、当前是否已登录。
// 无密码后:面板总是可用、总是已登录(已登录的等价语义)。
func (s *Server) handleAdminStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"configured": true, "authed": true})
}

// handleAdminSetup 保留接口以兼容前端,但不再设密码:直接报告已就绪。
func (s *Server) handleAdminSetup(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"token": ""})
}

// handleAdminLogin 保留接口以兼容前端,但不再验密码:直接返回空令牌并视为已登录。
func (s *Server) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"token": ""})
}

// handleAdminLogout 注销管理员会话。
func (s *Server) handleAdminLogout(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	s.adminMu.Lock()
	s.adminToken = ""
	s.adminMu.Unlock()
	writeJSON(w, map[string]any{"ok": true})
}

// requireAdmin 校验管理员会话,未登录则回 401 并返回 false。
func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	if !s.authed(r) {
		http.Error(w, "unauthorized", 401)
		return false
	}
	return true
}

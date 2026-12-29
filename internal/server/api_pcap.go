package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// pcap 导出:运行期把抓到的原始 TCP 8195 包另存为标准 .pcap(libpcap 格式),
// 可用 pcapdump / Wireshark 回放。由 main 把 capture.Engine 的方法注入 PcapControl。
//
// 默认输出目录 = exe 同目录 pcap/,文件名带时间戳(如 rocom-20261226-001530.pcap),
// 不覆盖历史文件;用户也可通过 POST 指定路径(仅允许写在默认目录下,防任意路径写)。

func pcapDefaultDir() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(filepath.Dir(exe), "pcap")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

func pcapStatusJSON(s *Server) map[string]any {
	out := map[string]any{"enabled": s.pcapCtrl.Start != nil, "active": false, "count": int64(0), "path": "", "dir": ""}
	if dir, err := pcapDefaultDir(); err == nil {
		out["dir"] = dir
	}
	if s.pcapCtrl.Status != nil {
		active, count, path := s.pcapCtrl.Status()
		out["active"], out["count"], out["path"] = active, count, path
	}
	return out
}

// handlePcapStatus GET /api/pcap/status
func (s *Server) handlePcapStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, pcapStatusJSON(s))
}

// handlePcapToggle POST /api/pcap/toggle
// 未导出 → 开始;导出中 → 停止。可选 JSON {"path":"..."} 指定文件名(仅 basename)。
func (s *Server) handlePcapToggle(w http.ResponseWriter, r *http.Request) {
	if s.pcapCtrl.Start == nil || s.pcapCtrl.Stop == nil || s.pcapCtrl.Status == nil {
		http.Error(w, "pcap 导出不可用(当前为离线回放模式)", http.StatusServiceUnavailable)
		return
	}
	active, _, _ := s.pcapCtrl.Status()
	if active {
		count, path := s.pcapCtrl.Stop()
		writeJSON(w, map[string]any{
			"active": false, "count": count, "path": path,
			"message": fmt.Sprintf("已停止导出,共 %d 个包 → %s", count, path),
		})
		return
	}
	dir, err := pcapDefaultDir()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var body struct{ Name string `json:"name"` }
	_ = json.NewDecoder(r.Body).Decode(&body)
	name := strings.TrimSpace(body.Name)
	name = filepath.Base(name) // 只允许 basename,防路径穿越
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = "rocom-" + time.Now().Format("20060102-150405") + ".pcap"
	}
	if !strings.HasSuffix(strings.ToLower(name), ".pcap") {
		name += ".pcap"
	}
	path := filepath.Join(dir, name)
	if err := s.pcapCtrl.Start(path); err != nil {
		http.Error(w, "开始导出失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	// 自动断一次游戏连接:让客户端重连、重新协商会话密钥,把 0x1002 ACK 录进 pcap。
	// 不这么做的话,连接早已建立、密钥包不在文件里,导出的只有 0x4013 密文,解不开。
	reconnectMsg := ""
	if s.reconnectHook != nil {
		if ok, msg := s.reconnectHook(); ok {
			reconnectMsg = "　已自动断开游戏连接,等它重连即可(密钥包会录进来):" + msg
		} else {
			reconnectMsg = "　自动重连失败(" + msg + "),请手动点一下「重连游戏」"
		}
	}
	writeJSON(w, map[string]any{
		"active": true, "count": int64(0), "path": path,
		"message": "开始导出 → " + path + reconnectMsg,
	})
}

// handlePcapDownload GET /api/pcap/download
// 下载最近一次导出的 pcap 文件。若仍在导出,先停止再下载(保证文件完整关闭)。
func (s *Server) handlePcapDownload(w http.ResponseWriter, r *http.Request) {
	if s.pcapCtrl.Status == nil || s.pcapCtrl.Stop == nil {
		http.Error(w, "pcap 导出不可用", http.StatusServiceUnavailable)
		return
	}
	active, _, path := s.pcapCtrl.Status()
	if active {
		_, path = s.pcapCtrl.Stop()
	}
	if path == "" {
		http.Error(w, "还没有导出的 pcap 文件", http.StatusNotFound)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		http.Error(w, "打开 pcap 失败: "+err.Error(), http.StatusNotFound)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/vnd.tcpdump.pcap")
	w.Header().Set("Content-Disposition", "attachment; filename=\""+filepath.Base(path)+"\"")
	http.ServeContent(w, r, filepath.Base(path), time.Now(), f)
}

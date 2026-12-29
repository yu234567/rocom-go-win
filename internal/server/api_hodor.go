package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zxsos/rocom-go/internal/hodor"
)

// validatePcapFile 只做文件级魔数/大小校验,不做协议完整性判断(云端会校验)。
func validatePcapFile(path string, st os.FileInfo) error {
	if st == nil || !st.Mode().IsRegular() {
		return errors.New("不是普通文件")
	}
	if st.Size() <= 24 {
		return errors.New("抓包文件尚无可上传的数据")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return err
	}
	v := uint32(magic[0])<<24 | uint32(magic[1])<<16 | uint32(magic[2])<<8 | uint32(magic[3])
	switch v {
	case 0xa1b2c3d4, 0xd4c3b2a1, 0xa1b23c4d, 0x4d3cb2a1, 0x0a0d0d0a:
		return nil
	default:
		return errors.New("文件不是 PCAP 或 PCAPNG 抓包")
	}
}

// 一键上传云端:把 pcap 转成官方网页「文件上传」接受的 Hodor 消息文本并直接上传。
// 这个入口不需要任何凭据(随机 key 只是会话标识),所以 exe 不再需要内置采集令牌。
//
//	POST /api/upload/hodor {"fileName":"rocom-xxx.pcap"}
//	  → 立即返回 {"ok":true},后台转换+上传,状态见 /api/upload/status
//	  (fileName 为 pcap 名,state 走 converting/uploading/processing/persisted/pending/failed)

type hodorJob struct {
	FileName  string `json:"fileName"` // 展示用:对应 pcap 文件名
	State     string `json:"state"`    // converting/uploading/processing/persisted/pending/failed
	CaptureID string `json:"captureId,omitempty"`
	Message   string `json:"message"`
	UpdatedAt int64  `json:"updatedAt"`
}

type hodorJobManager struct {
	mu   sync.Mutex
	jobs map[string]*hodorJob
	run  map[string]bool
}

var hodorUploads = &hodorJobManager{jobs: map[string]*hodorJob{}, run: map[string]bool{}}

func (m *hodorJobManager) set(name, state, id, msg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.jobs[name]
	if j == nil {
		j = &hodorJob{FileName: name}
		m.jobs[name] = j
	}
	j.State, j.Message, j.UpdatedAt = state, msg, time.Now().UnixMilli()
	if id != "" {
		j.CaptureID = id
	}
}

func (m *hodorJobManager) list() []hodorJob {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]hodorJob, 0, len(m.jobs))
	for _, j := range m.jobs {
		out = append(out, *j)
	}
	return out
}

func (m *hodorJobManager) tryStart(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.run[name] {
		return false
	}
	m.run[name] = true
	return true
}

func (m *hodorJobManager) done(name string) {
	m.mu.Lock()
	delete(m.run, name)
	m.mu.Unlock()
}

func (s *Server) handleHodorUpload(w http.ResponseWriter, r *http.Request) {
	var body struct {
		FileName string `json:"fileName"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "请求无效", http.StatusBadRequest)
		return
	}
	name := filepath.Base(strings.TrimSpace(body.FileName))
	ext := strings.ToLower(filepath.Ext(name))
	if ext != ".pcap" && ext != ".pcapng" {
		http.Error(w, "只允许上传 PCAP / PCAPNG 文件", http.StatusBadRequest)
		return
	}
	dir, err := pcapDefaultDir()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	path := filepath.Join(dir, name)
	st, err := os.Stat(path)
	if err != nil {
		http.Error(w, "找不到本地抓包文件: "+err.Error(), http.StatusNotFound)
		return
	}
	if st.Size() <= 24 {
		http.Error(w, "抓包文件尚无可上传的数据", http.StatusBadRequest)
		return
	}
	if err := validatePcapFile(path, st); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !hodorUploads.tryStart(name) {
		http.Error(w, "该文件正在上传或转换中", http.StatusConflict)
		return
	}
	hodorUploads.set(name, "converting", "", "正在按游戏帧切分抓包")

	go func() {
		defer hodorUploads.done(name)
		text, conn, err := hodor.ConvertPcapToText(path, hodor.DefaultPort, "")
		if err != nil {
			hodorUploads.set(name, "failed", "", "转换失败: "+err.Error())
			return
		}
		hodorUploads.set(name, "uploading", "", "正在上传 "+strconv.Itoa(len(conn.Frames))+" 帧消息")
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		id, status, msg := hodor.UploadText(ctx, text, "")
		switch status {
		case "persisted", "stale":
			hodorUploads.set(name, "persisted", id, "上传成功,解析更新需要1-5分钟,请勿重复上传,稍后在蛋神助手小程序查看")
		case "failed":
			hodorUploads.set(name, "failed", id, msg)
		default:
			hodorUploads.set(name, "pending", id, msg)
		}
	}()
	writeJSON(w, map[string]any{"ok": true, "fileName": name})
}

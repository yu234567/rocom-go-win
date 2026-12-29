package server

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// 抓包导入/上传云端 API。本地 pcap 目录与 pcap 导出共用(exe 同目录 pcap/)。
// 上传走官方网页「文件上传」入口(Hodor 消息格式),不需要任何凭据,见 api_hodor.go。
//
//	GET  /api/upload/files   列出本地可上传的 pcap/pcapng 文件
//	GET  /api/upload/status  列出上传任务状态
//	POST /api/upload/import  从浏览器导入一个本地 pcap/pcapng(multipart: file)
//	POST /api/upload/hodor   一键转换+上传(见 api_hodor.go)

func (s *Server) handleUploadFiles(w http.ResponseWriter, r *http.Request) {
	dir, err := pcapDefaultDir()
	if err != nil {
		writeJSON(w, map[string]any{"files": []any{}, "dir": ""})
		return
	}
	ents, err := os.ReadDir(dir)
	type item struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
		Time int64  `json:"time"`
	}
	out := []item{}
	if err == nil {
		for _, e := range ents {
			if e.IsDir() {
				continue
			}
			n := e.Name()
			ext := strings.ToLower(filepath.Ext(n))
			if ext != ".pcap" && ext != ".pcapng" {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			out = append(out, item{Name: n, Size: info.Size(), Time: info.ModTime().UnixMilli()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time > out[j].Time })
	writeJSON(w, map[string]any{"files": out, "dir": dir})
}

func (s *Server) handleUploadStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"jobs": hodorUploads.list()})
}

func (s *Server) handleUploadImport(w http.ResponseWriter, r *http.Request) {
	dir, err := pcapDefaultDir()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	f, hdr, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "缺少文件", http.StatusBadRequest)
		return
	}
	defer f.Close()
	name := filepath.Base(hdr.Filename)
	ext := strings.ToLower(filepath.Ext(name))
	if ext != ".pcap" && ext != ".pcapng" {
		http.Error(w, "请选择 PCAP 或 PCAPNG 文件", http.StatusBadRequest)
		return
	}
	// 用时间戳前缀避免覆盖已有文件
	name = time.Now().Format("capture-20060102-150405") + ext
	path := filepath.Join(dir, name)
	dst, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		http.Error(w, "保存导入文件失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	_, err = io.Copy(dst, io.LimitReader(f, 512<<20+1))
	cerr := dst.Close()
	if err != nil || cerr != nil {
		_ = os.Remove(path)
		http.Error(w, "保存导入文件失败", http.StatusInternalServerError)
		return
	}
	st, _ := os.Stat(path)
	if err := validatePcapFile(path, st); err != nil {
		_ = os.Remove(path)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "fileName": name, "size": st.Size()})
}

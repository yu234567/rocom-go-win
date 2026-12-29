package hodor

import (
	"bytes"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 构造一帧最小的 GCP 报文:magic 3366 + 版本 + cmd + seq + hdr_len/body_len。
func gcpFrame(cmd uint16, payload []byte) []byte {
	hdr := make([]byte, 21)
	hdr[0], hdr[1] = 0x33, 0x66
	hdr[2], hdr[3] = 0x00, 0x0b
	hdr[4], hdr[5] = 0x00, 0x0b
	hdr[6] = byte(cmd >> 8)
	hdr[7] = byte(cmd)
	hdr[13], hdr[14], hdr[15], hdr[16] = 0, 0, 0, 21
	n := len(payload)
	hdr[17] = byte(n >> 24)
	hdr[18] = byte(n >> 16)
	hdr[19] = byte(n >> 8)
	hdr[20] = byte(n)
	return append(hdr, payload...)
}

func TestSplitFrames(t *testing.T) {
	// 两个完整帧 + 半截帧:应切出前两个,剩余半截
	f1 := gcpFrame(0x1001, []byte{1, 2, 3})
	f2 := gcpFrame(0x4013, []byte{9, 9, 9, 9})
	f3 := gcpFrame(0x4013, make([]byte, 50))
	stream := bytes.Join([][]byte{f1, f2}, nil)
	stream = append(stream, f3[:30]...)
	frames, rest := splitFrames(stream)
	if len(frames) != 2 {
		t.Fatalf("期望切出 2 帧, 实际 %d", len(frames))
	}
	if !bytes.Equal(frames[0], f1) || !bytes.Equal(frames[1], f2) {
		t.Fatalf("切出的帧内容不对")
	}
	if len(rest) != 30 {
		t.Fatalf("剩余半截期望 30 字节, 实际 %d", len(rest))
	}
}

func TestFormatHodorText(t *testing.T) {
	c := &Connection{ServerIP: "36.155.183.142", ServerPort: 8195, ClientIP: "192.168.1.7", ClientPort: 57306}
	// 两帧:先发的是较早的(时间小),Format 要倒序 → #1 是最新的
	c.Frames = []Frame{
		{C2S: true, Time: time.Date(2026, 12, 29, 20, 0, 0, 0, time.Local), Data: gcpFrame(0x1001, []byte{0xaa})},
		{C2S: false, Time: time.Date(2026, 12, 29, 20, 0, 1, 0, time.Local), Data: gcpFrame(0x4013, []byte{0xbb, 0xcc})},
	}
	out := string(Format(c, ""))
	for _, want := range []string{
		"==================================================================\n",
		"Connection: tcp://36.155.183.142:8195\n",
		"Protocol: TCP\n",
		"Remote: 36.155.183.142:8195\n",
		"Local: 192.168.1.7:57306\n",
		"Frames: 2 total (1 requests, 1 responses)\n",
		"[RSP] #1 | 2026-12-29T20:00:01.000 | 23 bytes\n",
		"[REQ] #2 | 2026-12-29T20:00:00.000 | 22 bytes\n",
		"[Binary data, 22 bytes]\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("输出缺少 %q\n---\n%s", want, out)
		}
	}
	// 倒序:最新的帧是 #1(RSP)
	i1 := strings.Index(out, "[RSP] #1")
	i2 := strings.Index(out, "[REQ] #2")
	if i1 < 0 || i2 < 0 || i1 > i2 {
		t.Errorf("帧序不对: #1 应是最新帧且在 #2 之前\n%s", out)
	}
	// hex 内容对齐:两条帧的 data 应是完整 hex
	f := gcpFrame(0x1001, []byte{0xaa})
	if !strings.Contains(out, hex.EncodeToString(f)+"\n") {
		t.Errorf("hex 内容缺失")
	}
}

func TestFormatTimestampLocalTime(t *testing.T) {
	// pcapgo 给的是 UTC 时间戳,而 Hodor 导出的是本地时间;要转本地。
	// 显式固定 +8 时区的 Local,确保即使测试机本身是 UTC 时区也能验出漏转。
	old := time.Local
	time.Local = time.FixedZone("CST8", 8*3600)
	defer func() { time.Local = old }()
	utc := time.Date(2026, 12, 29, 13, 3, 10, 0, time.UTC)
	const want = "2026-12-29T21:03:10.000"
	c := &Connection{ServerIP: "1.2.3.4", ServerPort: 8195, ClientIP: "5.6.7.8", ClientPort: 1234}
	c.Frames = []Frame{{C2S: true, Time: utc, Data: gcpFrame(0x1001, []byte{0xaa})}}
	if got := string(Format(c, "")); !strings.Contains(got, want) {
		t.Errorf("Format 时间戳未转本地: 期望含 %q, 实际 %q", want, got)
	}
}

func TestUploadTextSuccess(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("x-hodor-upload-key") == "" {
			t.Errorf("缺少 x-hodor-upload-key")
		}
		if r.Method == "POST" {
			if r.Header.Get("Content-Type") != "application/x-hodor-message" {
				t.Errorf("content-type 不对: %s", r.Header.Get("Content-Type"))
			}
			w.WriteHeader(200)
			w.Write([]byte(`{"captureId":"08c3c4fb-fbc9-4ea3-a456-03121ef3c262","status":"receiving"}`))
			return
		}
		w.WriteHeader(200)
		w.Write([]byte(`{"captureId":"08c3c4fb-fbc9-4ea3-a456-03121ef3c262","status":"persisted"}`))
	}))
	defer srv.Close()
	old := UploadBase
	UploadBase = srv.URL
	defer func() { UploadBase = old }()

	id, status, msg := UploadText(t.Context(), []byte("fake text"), "k")
	if status != "persisted" || id != "08c3c4fb-fbc9-4ea3-a456-03121ef3c262" {
		t.Fatalf("期望 persisted + id, 实际 %s %s %s", id, status, msg)
	}
	if calls < 2 {
		t.Fatalf("应先 POST 再 GET 轮询, 实际调用 %d 次", calls)
	}
}

func TestUploadTextRejectsFormatError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(422)
		w.Write([]byte(`{"error":"文件格式不正确，请在 Hodor 中导出“消息”，不要导出“原始连接”","code":"INVALID_CAPTURE_FORMAT"}`))
	}))
	defer srv.Close()
	old := UploadBase
	UploadBase = srv.URL
	defer func() { UploadBase = old }()
	id, status, msg := UploadText(t.Context(), []byte("x"), "k")
	if status != "failed" || id != "" {
		t.Fatalf("422 应判失败: id=%s status=%s msg=%s", id, status, msg)
	}
	if !strings.Contains(msg, "文件格式不正确") {
		t.Errorf("应透传服务端错误文案, 实际 %q", msg)
	}
}

func TestUploadTextRejectsBadCaptureID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.Write([]byte(`{"captureId":"not-a-uuid","status":"receiving"}`))
	}))
	defer srv.Close()
	old := UploadBase
	UploadBase = srv.URL
	defer func() { UploadBase = old }()
	id, status, msg := UploadText(t.Context(), []byte("x"), "k")
	if status != "failed" {
		t.Fatalf("服务端没给合法 captureId 时应直接判失败, 实际 status=%s msg=%s", status, msg)
	}
	if !strings.Contains(msg, "有效上传凭据") {
		t.Errorf("应提示未返回有效凭据, 实际 %q", msg)
	}
	_ = id
}

func TestUploadTextTooBig(t *testing.T) {
	old := UploadBase
	UploadBase = "http://127.0.0.1:1" // 不会被访问
	defer func() { UploadBase = old }()
	_, status, msg := UploadText(t.Context(), make([]byte, UploadLimit+1), "k")
	if status != "failed" || !strings.Contains(msg, "32MB") {
		t.Fatalf("超限应在本地直接拒绝: status=%s msg=%s", status, msg)
	}
}

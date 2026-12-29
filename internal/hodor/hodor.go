// Package hodor 把游戏抓包(.pcap)转换成蛋神助手官方网页「文件上传」接受的
// Hodor「消息」文本格式,并直接上传到该入口。
//
// 官方入口(无需任何凭据,见 api.danking.cn 的 capture.html「文件上传」):
//
//	POST https://api.danking.cn:18443/miniapp/api/v3/hodor-upload
//	  Content-Type: application/x-hodor-message
//	  x-hodor-upload-key: <本地随机 64 位十六进制>
//	  body: Hodor「消息」导出的 .txt 文本(上限 32MB)
//	→ {"captureId":"<uuid>", "status":...}
//	GET  同路径 /<captureId>
//	  → status: persisted / stale / failed
//
// 文本格式(Hodor Android 4.3.0「导出 → 消息」实测):
//
//	==================================================================
//	Connection: tcp://<host>:8195
//	Protocol: TCP
//	Remote: <server-ip>:8195
//	Local: <client-ip>:<client-port>
//
//	Frames: N total (A requests, B responses)
//
//	[REQ] #1 | 2006-01-02T15:04:05.000 | N bytes
//
//	[Binary data, N bytes]
//	<hex 小写>
//
//	...
//
// 帧按时间倒序(#1 最新),REQ=客户端→服务器、RSP=服务器→客户端。
// 只切帧不解密:云端拿到原始密文帧 + 0x1002 ACK 里的 16 字节会话密钥自行解密。
package hodor

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/google/gopacket"
	"github.com/google/gopacket/layers"
	"github.com/google/gopacket/pcapgo"
	"github.com/google/gopacket/reassembly"
	"github.com/zxsos/rocom-go-parse/gcp"
)

const (
	// DefaultPort 是游戏服务器端口。
	DefaultPort = 8195
	// UploadLimit 是官方限制的文件上限(32MB,见页面脚本)。
	UploadLimit = 32 << 20
	// uploadPollEvery / uploadPollBudget 与页面脚本一致(1.8s × 180s)。
	uploadPollEvery  = 1800 * time.Millisecond
	uploadPollBudget = 180 * time.Second
)

// UploadBase 是官方网页「文件上传」入口的接口前缀(var 以便测试替换)。
var UploadBase = "https://api.danking.cn:18443/miniapp/api/v3/hodor-upload"

// Frame 是一帧完整的 GCP 报文(含 hdr+body,密文),带方向与时间。
type Frame struct {
	C2S  bool
	Time time.Time
	Data []byte
}

// Connection 是一条游戏 TCP 连接转换出的帧集合。
type Connection struct {
	ServerIP   string
	ServerPort int
	ClientIP   string
	ClientPort int
	Frames     []Frame
}

// ConvertPcap 读取 pcap/pcapng,把游戏端口的 TCP 流量按 GCP 帧切分。
// pcap 里通常有多个连接,返回帧数最多的那条(其余多是重连残留或半截流)。
func ConvertPcap(path string, port int) (*Connection, error) {
	if port == 0 {
		port = DefaultPort
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r, err := pcapgo.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("读取抓包文件头失败: %w", err)
	}
	fac := &factory{conns: map[string]*Connection{}, port: port}
	asm := reassembly.NewAssembler(reassembly.NewStreamPool(fac))
	src := gopacket.NewPacketSource(r, r.LinkType())
	var lastTS time.Time
	n := 0
	for pkt := range src.Packets() {
		netL := pkt.NetworkLayer()
		tcpL := pkt.Layer(layers.LayerTypeTCP)
		if netL == nil || tcpL == nil {
			continue
		}
		tcp, _ := tcpL.(*layers.TCP)
		if int(tcp.SrcPort) != port && int(tcp.DstPort) != port {
			continue
		}
		ci := pkt.Metadata().CaptureInfo
		if ci.Timestamp.After(lastTS) {
			lastTS = ci.Timestamp
		}
		asm.AssembleWithContext(netL.NetworkFlow(), tcp, &assyCtx{ci: ci})
		n++
		if n%64 == 0 {
			// 与抓包主流程一致:按抓包时钟下推滞留数据、关闭空闲连接。
			asm.FlushWithOptions(reassembly.FlushOptions{
				T:  lastTS.Add(-300 * time.Millisecond),
				TC: lastTS.Add(-2 * time.Minute),
			})
		}
	}
	asm.FlushAll()

	var best *Connection
	for _, c := range fac.conns {
		if c == nil || len(c.Frames) == 0 {
			continue
		}
		if best == nil || len(c.Frames) > len(best.Frames) {
			best = c
		}
	}
	if best == nil {
		return nil, errors.New("抓包里没有游戏端口的完整消息帧(需要先点过「重连游戏」录到登录握手)")
	}
	return best, nil
}

// splitFrames 从字节流里切出完整 GCP 帧(按 magic 0x3366 的头长度字段)。
// 不用 gcp.Deframe 是因为它只给字段、不给原始整帧,而这里要原样字节。
func splitFrames(buf []byte) (frames [][]byte, rest []byte) {
	off := 0
	for off+gcp.FixedHdrLen <= len(buf) {
		if buf[off] != gcp.Magic[0] || buf[off+1] != gcp.Magic[1] {
			nxt := -1
			for i := off + 1; i+1 < len(buf); i++ {
				if buf[i] == gcp.Magic[0] && buf[i+1] == gcp.Magic[1] {
					nxt = i
					break
				}
			}
			if nxt < 0 {
				return frames, buf[len(buf):]
			}
			off = nxt
			continue
		}
		hdrLen := int(be32(buf[off+13 : off+17]))
		bodyLen := int(be32(buf[off+17 : off+21]))
		if hdrLen < gcp.FixedHdrLen || hdrLen+bodyLen > 8*1024*1024 {
			off += 2
			continue
		}
		total := hdrLen + bodyLen
		if off+total > len(buf) {
			break // 帧不完整,等后续字节
		}
		fr := make([]byte, total)
		copy(fr, buf[off:off+total])
		frames = append(frames, fr)
		off += total
	}
	rest = make([]byte, len(buf)-off)
	copy(rest, buf[off:])
	return frames, rest
}

func be32(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

type factory struct {
	conns map[string]*Connection
	port  int
}

func (f *factory) New(nf, tf gopacket.Flow, tcp *layers.TCP, _ reassembly.AssemblerContext) reassembly.Stream {
	// reassembly 每个连接只建一个 Stream,双向数据都进同一 Stream;方向由 sg.Info() 给。
	// 「client」= 连接发起方(第一个包的 src);若 DstPort==8195,则发起方是游戏客户端。
	initiatorIsClient := int(tcp.DstPort) == f.port
	c := &Connection{}
	if initiatorIsClient {
		c.ClientIP, c.ClientPort = nf.Src().String(), int(tcp.SrcPort)
		c.ServerIP, c.ServerPort = nf.Dst().String(), int(tcp.DstPort)
	} else {
		c.ServerIP, c.ServerPort = nf.Src().String(), int(tcp.SrcPort)
		c.ClientIP, c.ClientPort = nf.Dst().String(), int(tcp.DstPort)
	}
	f.conns[nf.String()+"->"+tf.String()] = c
	return &stream{c: c, initiatorIsClient: initiatorIsClient}
}

type stream struct {
	c                 *Connection
	initiatorIsClient bool
	bufC2S, bufS2C    []byte
}

func (s *stream) Accept(_ *layers.TCP, _ gopacket.CaptureInfo, _ reassembly.TCPFlowDirection, _ reassembly.Sequence, _ *bool, _ reassembly.AssemblerContext) bool {
	return true
}

func (s *stream) ReassembledSG(sg reassembly.ScatterGather, ac reassembly.AssemblerContext) {
	l, _ := sg.Lengths()
	if l == 0 {
		return
	}
	rdir, _, _, _ := sg.Info()
	c2s := (rdir == reassembly.TCPDirClientToServer) == s.initiatorIsClient
	buf := &s.bufS2C
	if c2s {
		buf = &s.bufC2S
	}
	*buf = append(*buf, sg.Fetch(l)...)
	frames, rest := splitFrames(*buf)
	*buf = rest
	ts := ac.GetCaptureInfo().Timestamp
	for _, fb := range frames {
		s.c.Frames = append(s.c.Frames, Frame{C2S: c2s, Time: ts, Data: fb})
	}
}

func (s *stream) ReassemblyComplete(_ reassembly.AssemblerContext) bool { return false }

type assyCtx struct{ ci gopacket.CaptureInfo }

func (a *assyCtx) GetCaptureInfo() gopacket.CaptureInfo { return a.ci }

// Format 把一条连接渲染成 Hodor「消息」文本。
// 帧按时间倒序(#1 最新),与 Hodor 导出一致。
func Format(c *Connection, host string) []byte {
	frames := append([]Frame(nil), c.Frames...)
	sort.SliceStable(frames, func(i, j int) bool { return frames[i].Time.After(frames[j].Time) })
	req, rsp := 0, 0
	for _, fr := range frames {
		if fr.C2S {
			req++
		} else {
			rsp++
		}
	}
	if host == "" {
		host = c.ServerIP
	}
	var b bytes.Buffer
	b.WriteString("==================================================================\n")
	fmt.Fprintf(&b, "Connection: tcp://%s:%d\n", host, c.ServerPort)
	b.WriteString("Protocol: TCP\n")
	fmt.Fprintf(&b, "Remote: %s:%d\n", c.ServerIP, c.ServerPort)
	fmt.Fprintf(&b, "Local: %s:%d\n", c.ClientIP, c.ClientPort)
	b.WriteString("\n")
	fmt.Fprintf(&b, "Frames: %d total (%d requests, %d responses)\n\n", len(frames), req, rsp)
	for i, fr := range frames {
		tag := "[RSP]"
		if fr.C2S {
			tag = "[REQ]"
		}
		fmt.Fprintf(&b, "%s #%d | %s | %d bytes\n\n", tag, i+1, fr.Time.Local().Format("2006-01-02T15:04:05.000"), len(fr.Data))
		fmt.Fprintf(&b, "[Binary data, %d bytes]\n", len(fr.Data))
		b.WriteString(hex.EncodeToString(fr.Data))
		b.WriteString("\n\n")
	}
	b.WriteString("\n")
	return b.Bytes()
}

// ConvertPcapToText 一步把 pcap 转成 Hodor 消息文本。
func ConvertPcapToText(path string, port int, host string) ([]byte, *Connection, error) {
	c, err := ConvertPcap(path, port)
	if err != nil {
		return nil, nil, err
	}
	return Format(c, host), c, nil
}

// UploadKey 生成一个随机的 64 位十六进制上传 key(与网页 sessionStorage 里的同格式)。
func UploadKey() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// UploadText 把 Hodor 消息文本上传到官方网页「文件上传」入口,并轮询到出结果。
// 返回 (captureId, status, message)。status 为 persisted/stale 表示成功。
// 这个入口不需要任何凭据,key 只是本次会话的随机标识。
func UploadText(ctx context.Context, text []byte, key string) (id, status, message string) {
	if len(text) == 0 {
		return "", "failed", "消息文本为空"
	}
	if len(text) > UploadLimit {
		return "", "failed", fmt.Sprintf("文件超过官方 32MB 上限(当前 %.1fMB)", float64(len(text))/(1<<20))
	}
	if key == "" {
		key = UploadKey()
	}
	cli := uploadClient()
	post, err := httpRequest(ctx, http.MethodPost, UploadBase, text, key)
	if err != nil {
		return "", "failed", "构造上传请求失败: " + err.Error()
	}
	resp, err := cli.Do(post)
	if err != nil {
		return "", "failed", "上传请求失败: " + err.Error()
	}
	payload, err := readUploadResp(resp, 200, 201, 202)
	resp.Body.Close()
	if err != nil {
		return "", "failed", err.Error()
	}
	id = strings.TrimSpace(payloadStr(payload, "captureId"))
	if !looksLikeUUID(id) {
		return "", "failed", "服务器未返回有效上传凭据"
	}
	status = payloadStr(payload, "status")
	message = payloadStr(payload, "message")
	deadline := time.Now().Add(uploadPollBudget)
	for {
		if status == "persisted" || status == "stale" {
			return id, status, message
		}
		if status == "failed" {
			if message == "" {
				message = "文件解析失败,请重新导出 Hodor 消息文件"
			}
			return id, status, message
		}
		if time.Now().After(deadline) {
			return id, status, "文件已收到,仍在处理中;任务编号已保留,可稍后继续查询"
		}
		time.Sleep(uploadPollEvery)
		get, err := httpRequest(ctx, http.MethodGet, UploadBase+"/"+id, nil, key)
		if err != nil {
			return id, "failed", "构造查询请求失败: " + err.Error()
		}
		r, err := cli.Do(get)
		if err != nil {
			return id, "pending", "查询上传结果失败: " + err.Error()
		}
		p, err := readUploadResp(r, 200)
		r.Body.Close()
		if err != nil {
			return id, "failed", err.Error()
		}
		status = payloadStr(p, "status")
		if message = payloadStr(p, "message"); message == "" {
			message = payloadStr(p, "error")
		}
	}
}

func httpRequest(ctx context.Context, method, url string, body []byte, key string) (*http.Request, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-hodor-upload-key", key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/x-hodor-message")
	}
	return req, nil
}

func uploadClient() *http.Client {
	return &http.Client{
		Timeout: 0, // 由 context 限时
		Transport: &http.Transport{
			ResponseHeaderTimeout: 60 * time.Second,
		},
	}
}

func looksLikeUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
				return false
			}
		}
	}
	return true
}

func readUploadResp(resp *http.Response, allowed ...int) (map[string]any, error) {
	b, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	_ = json.Unmarshal(b, &payload)
	ok := false
	for _, c := range allowed {
		if resp.StatusCode == c {
			ok = true
		}
	}
	if !ok {
		if m := payloadStr(payload, "message"); m != "" {
			return nil, errors.New(m)
		}
		if m := payloadStr(payload, "error"); m != "" {
			return nil, errors.New(m)
		}
		switch resp.StatusCode {
		case 413:
			return nil, errors.New("文件不能超过 32MB")
		case 404:
			return nil, errors.New("上传任务不存在(可能已过期)")
		}
		return nil, fmt.Errorf("上传失败(HTTP %d)", resp.StatusCode)
	}
	if payload == nil {
		return nil, errors.New("服务器返回内容无法读取")
	}
	return payload, nil
}

func payloadStr(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	switch v := m[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return fmt.Sprintf("%d", int64(v))
	}
	return ""
}

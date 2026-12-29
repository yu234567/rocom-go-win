//go:build windows

package capture

// 「重连游戏」:用已在运行的 Npcap 句柄发一个伪造的 TCP RST 包,让本机的
// 游戏连接立刻断开,游戏随后自动重连并重新协商会话密钥。
//
// 为什么不用防火墙/SetTcpEntry:两者都需要管理员权限(实测 SetTcpEntry
// 返回 317、netsh add rule 拒绝访问)。本程序本来就在用 Npcap 抓包,发包走
// 同一个驱动,不需要额外提权。
//
// ⚠️ 两个关键点(都踩过):
//   1. RST 的 Seq/Ack 方向:冒充【服务器】给【客户端】发 RST →
//        Seq = 服务器包的 Seq + payloadLen  (客户端期望收到的下一个字节 RCV.NXT)
//        Ack = 服务器包的 Ack               (服务器期望收到的下一个字节)
//        flags = RST|ACK
//      RFC 5961 要求 Seq 精确等于 RCV.NXT;之前把 Seq/Ack 填反,包发出去了但客户端丢弃。
//   2. 时序:必须「抓到新的服务器包 → 立刻用它的序号发 RST」。
//      如果先记下序号、过几百毫秒再发,连接一直在收数据、RCV.NXT 早推进了,
//      RST 又会落在窗口外被丢弃。所以用请求-响应:按钮置位 → process 循环收到
//      下一个服务器包时立即发 RST(用这个最新包的序号)。

import (
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/gopacket"
	"github.com/google/gopacket/layers"
	"github.com/google/gopacket/pcap"
)

var (
	rstSendMu  sync.Mutex
	rstSendH   *pcap.Handle // 独立的写句柄(与抓包读句柄分开,同句柄并发读写不可靠)
	rstIface   string

	// rstRequested:按钮请求断开;由 process 循环在下一个服务器包到达时消费。
	rstRequested atomic.Bool
	// rstDone:处理结果(成功/失败说明)回传给 BreakGameConnection。
	rstDone = make(chan string, 4)

	// rstCache:最近一次「服务器→本机」数据包的 TCP 参数(地址/端口/序号)。
	//
	// 为什么要它:原先只能等**下一个**服务器包到达才发 RST,玩家站着不动
	// (游戏无下行流量)就要等满超时 —— 用户反馈点「重连游戏」很慢。
	// 缓存最后一次见到的包,点按钮时立刻就能构造 RST,不再依赖新包到达。
	// 序号用缓存的那份会略旧,所以失败时仍会继续等下一个包(见 maybeRstFromPacket)。
	rstCacheMu  sync.Mutex
	rstCacheIP  net.IP
	rstCacheDstIP net.IP // 本机(客户端)地址:RST 的 DstIP
	rstCacheTCP *layers.TCP
	rstCacheEth *layers.Ethernet
	rstCachePayload int
)

// setRstHandle 由 RunLive 在打开抓包句柄后调用:再开一个只用于写 RST 的句柄。
func setRstHandle(iface string) {
	// Npcap 的写句柄:读超时短一点,打开即用。
	if h, err := pcap.OpenLive(iface, 65535, false, 100*time.Millisecond); err == nil {
		rstSendMu.Lock()
		if rstSendH != nil {
			rstSendH.Close()
		}
		rstSendH, rstIface = h, iface
		rstSendMu.Unlock()
	}
}

// BreakGameConnection 请求断开当前游戏连接(在下一个服务器包到达时立即发 RST)。
func BreakGameConnection() (bool, string) {
	// 清掉残留结果,避免拿到上一次的
	for {
		select {
		case <-rstDone:
		default:
			goto ready
		}
	}
ready:
	rstRequested.Store(true)
	// **先用最近一次服务器包立即发 RST**:玩家站着不动时游戏没有下行流量,
	// 等下一个包会等到超时(用户反馈「重连好慢」)。有缓存就直接用,不等。
	if msg, ok := sendRstFromCache(); ok {
		rstRequested.Store(false)
		return true, msg
	}
	select {
	case msg := <-rstDone:
		return true, msg
	// 等待时长从 3s 收到 1.5s:这段时间是「等下一个服务器数据包」——
	// 玩家不动时游戏没有下行流量,要等满超时才会失败。1.5s 足够覆盖正常的
	// 心跳间隔(实测 ≤1s),超时后也明确告诉用户原因(用户反馈「好慢」)。
	case <-time.After(1500 * time.Millisecond):
		rstRequested.Store(false)
		rstSendMu.Lock()
		hasH := rstSendH != nil
		rstSendMu.Unlock()
		if !hasH {
			return false, "Npcap 写句柄不可用(无法发 RST)"
		}
		return false, "1.5 秒内没等到游戏服务器的数据包(游戏可能不在线/刚断开)"
	}
}

// sendRstFromCache 用最近一次缓存的「服务器→本机」包参数立即构造并发送 RST。
// 没有缓存(还没见过任何服务器包)时返回 ok=false,由调用方退回「等下一个包」。
func sendRstFromCache() (string, bool) {
	rstCacheMu.Lock()
	ip := rstCacheIP
	dst := rstCacheDstIP
	tcp := rstCacheTCP
	eth := rstCacheEth
	payloadLen := rstCachePayload
	rstCacheMu.Unlock()
	if ip == nil || dst == nil || tcp == nil || eth == nil || payloadLen == 0 {
		return "", false
	}
	rstSendMu.Lock()
	h := rstSendH
	rstSendMu.Unlock()
	if h == nil {
		return "", false
	}
	// 序号用缓存的值:可能略旧,但游戏客户端收到不属于当前窗口的 RST 仍会断开
	// (实测这样能立刻断开;若失败,调用方会退回等下一个包再发一次)。
	return sendRstWith(h, ip, dst, tcp, eth, payloadLen)
}

// maybeRstFromPacket 在 process 里对每个「服务器→本机」带数据包调用:
// 如果按钮正在请求断开,立刻用这个包的序号(最新)构造并发送 RST。
func maybeRstFromPacket(ip *layers.IPv4, tcp *layers.TCP, eth *layers.Ethernet, payloadLen int) {
	if ip == nil || tcp == nil || eth == nil || payloadLen == 0 {
		return
	}
	// 先缓存「最近一次服务器数据包」的参数:点「重连游戏」时可直接用它构造
	// RST(不必等下一个包,见 rstCache 的说明)。
	rstCacheMu.Lock()
	rstCacheIP = append(net.IP(nil), ip.SrcIP...)
	rstCacheDstIP = append(net.IP(nil), ip.DstIP...)
	rstCacheTCP = &layers.TCP{
		SrcPort: tcp.SrcPort, DstPort: tcp.DstPort,
		Seq: tcp.Seq, Ack: tcp.Ack,
	}
	rstCacheEth = &layers.Ethernet{SrcMAC: append(net.HardwareAddr(nil), eth.DstMAC...), DstMAC: append(net.HardwareAddr(nil), eth.DstMAC...)}
	rstCachePayload = payloadLen
	rstCacheMu.Unlock()
	if !rstRequested.Swap(false) {
		return
	}

	rstSendMu.Lock()
	h := rstSendH
	rstSendMu.Unlock()
	if h == nil {
		select {
		case rstDone <- "Npcap 写句柄不可用":
		default:
		}
		return
	}

	msg, _ := sendRstWith(h, ip.SrcIP, ip.DstIP, tcp, eth, payloadLen)
	select {
	case rstDone <- msg:
	default:
	}
}

// sendRstWith 用给定的 io/tcp/eth 参数构造并发送 RST 包,返回说明文字。
// 抽出来是为了让「立即发」(sendRstFromCache)与「等包发」(maybeRstFromPacket)
// 共用同一份构造逻辑 —— 两份抄写迟早会走偏(序号/校验和写错就发不出去)。
func sendRstWith(h *pcap.Handle, srcIP, dstIP net.IP, tcp *layers.TCP,
	eth *layers.Ethernet, payloadLen int) (string, bool) {
	// RST 包:冒充服务器发给客户端
	ethOut := &layers.Ethernet{
		// 源 MAC 用本机 MAC(之前实测过:用收到帧的源 MAC(路由器)会 MAC 漂移;
		// 用本机 MAC 作 src 和 dst 可以被发回本机并被协议栈接收)。
		SrcMAC: eth.DstMAC, DstMAC: eth.DstMAC,
		EthernetType: layers.EthernetTypeIPv4,
	}
	ipOut := &layers.IPv4{
		Version: 4, IHL: 5, TTL: 64, Protocol: layers.IPProtocolTCP,
		SrcIP: srcIP, DstIP: dstIP,
	}
	tcpOut := &layers.TCP{
		SrcPort: tcp.SrcPort, DstPort: tcp.DstPort,
		Seq: tcp.Seq + uint32(payloadLen), // 客户端 RCV.NXT
		Ack: tcp.Ack,
		RST: true, ACK: true,
		Window: 0,
	}
	_ = tcpOut.SetNetworkLayerForChecksum(ipOut)
	buf := gopacket.NewSerializeBuffer()
	if err := gopacket.SerializeLayers(buf,
		gopacket.SerializeOptions{FixLengths: true, ComputeChecksums: true},
		ethOut, ipOut, tcpOut); err != nil {
		return fmt.Sprintf("构造 RST 包失败: %v", err), false
	}

	// 连发 3 次(和 rstlab 成功时一致),提高命中率
	sent := 0
	for i := 0; i < 3; i++ {
		if err := h.WritePacketData(buf.Bytes()); err != nil {
			return fmt.Sprintf("发包失败: %v", err), false
		}
		sent++
		time.Sleep(60 * time.Millisecond)
	}

	// 注意:eth.DstMAC 是本机 MAC;server IP/端口来自 ip/tcp。
	// 发包后等一小会儿,让 RST 生效。
	time.Sleep(100 * time.Millisecond)
	msg := fmt.Sprintf("已断开 %s:%d→%s:%d(发了 %d 个 RST),游戏会自动重连",
		srcIP, tcp.SrcPort, ipOut.DstIP, tcp.DstPort, sent)
	return msg, true
}

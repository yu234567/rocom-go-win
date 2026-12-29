//go:build windows

package capture

import (
	"fmt"
	"log"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/google/gopacket"
	"github.com/google/gopacket/pcap"
)

// IfaceInfo 描述选中的抓包网卡。
type IfaceInfo struct {
	Name string
	IPs  []netip.Addr
	Auto bool
	Warn string
}

// defaultRouteIP 返回默认路由出口使用的本机 IPv4。
//
// 用 UDP「连接」一个公网地址查路由表 —— 不会真的发包,也不需要管理员权限。
// 换到 WiFi / 多网卡设备时,不能按枚举顺序挑「第一张有 IPv4 的物理网卡」:
// 笔记本可能同时有 WiFi、没插网线的以太网(残留 169.254 地址)、甚至 VPN 虚拟网卡
// 排在前面,选错就会抓不到游戏流量(网页一直显示「抓包状态异常」)。
func defaultRouteIP() netip.Addr {
	c, err := net.Dial("udp4", "223.5.5.5:53")
	if err != nil {
		return netip.Addr{}
	}
	defer c.Close()
	ua, ok := c.LocalAddr().(*net.UDPAddr)
	if !ok || ua.IP == nil {
		return netip.Addr{}
	}
	ip, ok := netip.AddrFromSlice(ua.IP.To4())
	if !ok {
		return netip.Addr{}
	}
	return ip
}

// ResolveIface 在 Windows 上用 Npcap 枚举网卡。
// name 为空或 "auto" 时优先选**默认路由出口 IP** 所在网卡;找不到再退回
// 「第一张有非链路本地 IPv4 的物理网卡」(排除回环/虚拟网卡)。
func ResolveIface(name string) (IfaceInfo, error) {
	explicit := name != "" && name != "auto"

	devs, err := pcap.FindAllDevs()
	if err != nil {
		return IfaceInfo{}, fmt.Errorf("枚举网卡失败(是否已安装 Npcap?): %w", err)
	}
	if len(devs) == 0 {
		return IfaceInfo{}, fmt.Errorf("没有找到任何网卡,请确认已安装 Npcap")
	}

	if explicit {
		for _, d := range devs {
			if d.Name == name || d.Description == name {
				return IfaceInfo{Name: d.Name, IPs: devIPs(d), Auto: false}, nil
			}
		}
		return IfaceInfo{}, fmt.Errorf("网卡 %q 不存在。%s", name, ifaceCandidatesWin(devs))
	}

	// auto: 先按默认路由出口 IP 精确匹配 —— WiFi / 多网卡 / VPN 环境下最可靠。
	if want := defaultRouteIP(); want.IsValid() {
		for _, d := range devs {
			for _, ip := range devIPs(d) {
				if ip.Unmap() == want {
					return IfaceInfo{Name: d.Name, IPs: devIPs(d), Auto: true}, nil
				}
			}
		}
	}

	// auto: 选第一张有非回环 IPv4 的**物理**网卡。
	// 先排除虚拟网卡(描述/名字带 Hyper-V、WSL、vEthernet、Virtual 等 —— WSL 的
	// vEthernet 也有非回环 IPv4,排在物理网卡前面时会把 auto 带偏,结果抓不到游戏流量)。
	// 若全是虚拟网卡(例如容器/特殊环境),退回原来的"第一张有 IPv4 的"。
	has4 := func(d pcap.Interface) bool {
		for _, ip := range devIPs(d) {
			if ip.Is4() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsUnspecified() {
				return true
			}
		}
		return false
	}
	for _, d := range devs {
		if isVirtualIface(d.Name, d.Description) {
			continue
		}
		if has4(d) {
			return IfaceInfo{Name: d.Name, IPs: devIPs(d), Auto: true}, nil
		}
	}
	for _, d := range devs {
		if has4(d) {
			return IfaceInfo{Name: d.Name, IPs: devIPs(d), Auto: true}, nil
		}
	}
	// 兜底:第一张网卡
	d := devs[0]
	return IfaceInfo{Name: d.Name, IPs: devIPs(d), Auto: true,
		Warn: "未找到带 IPv4 的网卡,已选第一张"}, nil
}

// isVirtualIface 判断网卡是否为虚拟网卡(按名字/描述关键词)。
func isVirtualIface(name, desc string) bool {
	s := strings.ToLower(name + " " + desc)
	for _, kw := range []string{"hyper-v", "vethernet", "wsl", "virtual", "loopback", "wan miniport", "npcap loopback"} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

func devIPs(d pcap.Interface) []netip.Addr {
	var out []netip.Addr
	for _, a := range d.Addresses {
		ipStr := a.IP.String()
		if ip, err := netip.ParseAddr(strings.Split(ipStr, "%")[0]); err == nil {
			out = append(out, ip)
		}
	}
	return out
}

func ifaceCandidatesWin(devs []pcap.Interface) string {
	var sb strings.Builder
	sb.WriteString("可用网卡: ")
	for i, d := range devs {
		if i > 0 {
			sb.WriteString("; ")
		}
		sb.WriteString(fmt.Sprintf("%q(%s)", d.Name, d.Description))
	}
	return sb.String()
}

// RunLive 用 Npcap 实时抓包,复用跨平台的 process 循环。
func (e *Engine) RunLive(iface string, skipSelf bool) error {
	if skipSelf {
		// Windows 本机抓包:游戏流量源/目的都是本机,不能按"忽略本机 IP"去重,
		// 否则会把真实流量全丢掉。故 Windows 下 skipSelf 语义改为:忽略回环副本。
		// 这里不做额外处理(见 droppedBySelfIP 在 Windows 下的行为)。
	}

	// snaplen 65535 抓全包;promisc=false 本机流量无需混杂模式;
	// timeout 决定 ReadPacketData 的返回节奏。
	handle, err := pcap.OpenLive(iface, 65535, false, 100*time.Millisecond)
	if err != nil {
		return fmt.Errorf("打开网卡 %q 失败(需管理员权限 + Npcap): %w", iface, err)
	}
	defer handle.Close()
	// 给「重连游戏」准备一个独立的写句柄(与抓包读句柄分开)。
	setRstHandle(iface)

	// 只抓游戏端口,减少负载(Npcap 的 BPF 过滤)
	filter := fmt.Sprintf("tcp port %d", e.Port)
	if err := handle.SetBPFFilter(filter); err != nil {
		log.Printf("提示: 设置 BPF 过滤失败(%v),将抓全部 TCP", err)
	}

	log.Printf("Npcap 实时抓包已启动: 网卡 %q, 过滤 %q", iface, filter)

	src := gopacket.NewPacketSource(handle, handle.LinkType())
	src.NoCopy = true
	e.process(src, handle.LinkType())
	return nil
}

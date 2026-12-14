//go:build windows

package capture

import (
	"fmt"
	"log"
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

// ResolveIface 在 Windows 上用 Npcap 枚举网卡。
// name 为空或 "auto" 时自动选第一张有 IP 的物理网卡(排除回环)。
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

	// auto: 选第一张有非回环 IPv4 的网卡
	for _, d := range devs {
		ips := devIPs(d)
		for _, ip := range ips {
			if ip.Is4() && !ip.IsLoopback() {
				return IfaceInfo{Name: d.Name, IPs: ips, Auto: true}, nil
			}
		}
	}
	// 兜底:第一张网卡
	d := devs[0]
	return IfaceInfo{Name: d.Name, IPs: devIPs(d), Auto: true,
		Warn: "未找到带 IPv4 的网卡,已选第一张"}, nil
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

	// 只抓游戏端口,减少负载(Npcap 的 BPF 过滤)
	filter := fmt.Sprintf("tcp port %d", e.Port)
	if err := handle.SetBPFFilter(filter); err != nil {
		log.Printf("提示: 设置 BPF 过滤失败(%v),将抓全部 TCP", err)
	}

	log.Printf("Npcap 实时抓包已启动: 网卡 %q, 过滤 %q", iface, filter)

	src := gopacket.NewPacketSource(handle, handle.LinkType())
	src.NoCopy = true
	e.process(src)
	return nil
}

//go:build !windows

package capture

import "github.com/google/gopacket/layers"

// 非 Windows 平台没有 Npcap 的写句柄,也无法发伪造 TCP RST。
// 这里只提供空实现让跨平台编译通过;真正的实现在 reset_windows.go。

// setRstHandle 在非 Windows 上什么都不做。
func setRstHandle(iface string) {}

// maybeRstFromPacket 在非 Windows 上不做任何事。
func maybeRstFromPacket(ip *layers.IPv4, tcp *layers.TCP, eth *layers.Ethernet, payloadLen int) {}

// BreakGameConnection 在非 Windows 上恒返回失败。
func BreakGameConnection() (bool, string) {
	return false, "非 Windows 平台不支持发 RST"
}

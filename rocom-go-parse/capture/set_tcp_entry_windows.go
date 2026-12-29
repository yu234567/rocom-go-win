//go:build windows

package capture

import (
	"fmt"
	"net"
	"syscall"
	"unsafe"
)

// BreakBySetTcpEntry 用系统级方式断开远端端口为 remotePort 的 TCP 连接。
//
// 原理:用 GetTcpTable(TCP_TABLE_OWNER_PID_ALL) 枚举本机所有 TCP 连接,找到
// ForeignPort == remotePort 的那条,把它的 State 改成 TCP_DELETE_TCB(12) 再调
// SetTcpEntry 让系统删除连接表项 —— 连接立即失效,游戏自动重连。
//
// 与发伪造 RST 的区别:这是操作系统内核的正规操作,**不构造、不发送任何网络包**,
// 反作弊在网络层看不到异常。需要管理员权限(配合启动自提权使用)。
//
// 返回 (说明, 是否成功);失败时调用方**不得**回退到发 RST(用户要求不发任何包)。
//
// ⚠️ 实测(4.9.196):原来调的是 GetExtendedTcpTable → 恒返回 87(ERROR_INVALID_PARAMETER)。
// 这个系统的 api 是 **GetTcpTable**,签名一样,但行结构是 **20 字节(5 个 DWORD)**:
//   {State, LocalAddr, LocalPort, ForeignAddr, ForeignPort},表头 4 字节 = 行数。
// (原先按 24 字节(含 OwningPid)的 MIB_TCPROW_OWNER_PID 解析,是错的。)
// 端口在表里以网络字节序存放(低 16 位),故要 portFromNetworkOrder 还原。

var (
	getTcpTable  = syscall.NewLazyDLL("iphlpapi.dll").NewProc("GetTcpTable")
	setTcpEntryProc = syscall.NewLazyDLL("iphlpapi.dll").NewProc("SetTcpEntry")
)

const (
	tcpTableOwnerPidAll = 5  // TCP_TABLE_OWNER_PID_ALL
	tcpDeleteTCB        = 12 // 删除连接表项的 State 值
)

// mibTcpRow 是本系统 GetTcpTable 返回的行(5 个 DWORD,共 20 字节)。
type mibTcpRow struct {
	State       uint32
	LocalAddr   uint32
	LocalPort   uint32
	ForeignAddr uint32
	ForeignPort uint32
}

// BreakBySetTcpEntry 用系统级方式断开远端端口为 remotePort 的 TCP 连接。
func BreakBySetTcpEntry(remotePort uint16) (string, bool) {
	// 先问需要多大缓冲:GetTcpTable(buf, &size, 0, 5, 0) 返回 122 时 size 被填成所需大小。
	size := uint32(0)
	r1, _, _ := getTcpTable.Call(0, uintptr(unsafe.Pointer(&size)), 0, tcpTableOwnerPidAll, 0)
	if r1 != 122 || size == 0 {
		return fmt.Sprintf("GetTcpTable 取表大小失败(返回 %d, size=%d)", r1, size), false
	}
	buf := make([]byte, size)
	r2, _, _ := getTcpTable.Call(
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)),
		0, tcpTableOwnerPidAll, 0)
	if r2 != 0 {
		return fmt.Sprintf("GetTcpTable 枚举连接失败(返回 %d)", r2), false
	}
	numEntries := *(*uint32)(unsafe.Pointer(&buf[0]))
	if numEntries == 0 {
		return "GetTcpTable: 本机没有任何 TCP 连接", false
	}
	// 行从偏移 4 开始,每行 20 字节。
	rows := unsafe.Slice((*mibTcpRow)(unsafe.Pointer(&buf[4])), int(numEntries))
	// 先扫一遍报告有多少条「到游戏端口」的连接(便于日志自检)。
	found := 0
	for _, r := range rows {
		if portFromNetworkOrder(r.ForeignPort) == remotePort {
			found++
		}
	}
	if found == 0 {
		return fmt.Sprintf("GetTcpTable: 未找到远端端口 %d 的连接(共 %d 条连接)", remotePort, numEntries), false
	}
	for _, r := range rows {
		if portFromNetworkOrder(r.ForeignPort) != remotePort {
			continue
		}
		del := mibTcpRow{
			State:       tcpDeleteTCB,
			LocalAddr:   r.LocalAddr,
			LocalPort:   r.LocalPort,
			ForeignAddr: r.ForeignAddr,
			ForeignPort: r.ForeignPort,
		}
		rc, _, _ := setTcpEntryProc.Call(uintptr(unsafe.Pointer(&del)))
		if rc != 0 {
			return fmt.Sprintf("SetTcpEntry 删除连接失败(返回 %d)", rc), false
		}
		lp := portFromNetworkOrder(r.LocalPort)
		fp := portFromNetworkOrder(r.ForeignPort)
		return fmt.Sprintf("已用 SetTcpEntry 删除连接 %s:%d → %s:%d (共 %d 条匹配),不发包,游戏会自动重连",
			ipFromUint32(r.LocalAddr), lp, ipFromUint32(r.ForeignAddr), fp, found), true
	}
	return fmt.Sprintf("GetTcpTable: 未找到远端端口 %d 的连接", remotePort), false
}

// ipFromUint32 把 Windows 的 IPv4(uint32) 转成 net.IP。
func ipFromUint32(v uint32) net.IP {
	return net.IP{byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)}
}

// portFromNetworkOrder 把表里的端口值(network byte order 存于低 16 位)转成主机序。
func portFromNetworkOrder(p uint32) uint16 {
	// 表里端口以网络字节序存放:高 16 位为 0,低 16 位 = htons(port)。
	// htons(port) 的字节序是 big-endian,故用 ntohs 还原。
	return uint16((p&0xff)<<8 | (p>>8)&0xff)
}

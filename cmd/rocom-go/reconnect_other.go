//go:build !windows

package main

// reconnectElevated 在非 Windows 上恒为 false(没有 SetTcpEntry;跨平台编译需要这个符号)。
func reconnectElevated() bool { return false }

// breakBySetTcpEntry 在非 Windows 上不支持,恒返回失败(调用方会回退到发 RST)。
func breakBySetTcpEntry(port uint16) (string, bool) { return "非 Windows 平台不支持 SetTcpEntry", false }

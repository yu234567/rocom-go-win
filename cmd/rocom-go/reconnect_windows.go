//go:build windows

package main

import "github.com/zxsos/rocom-go-parse/capture"

// reconnectElevated 报告当前进程是否以管理员身份运行 —— 决定能否用 SetTcpEntry
// 做系统级断连(比发伪造 RST 更干净)。直接复用 elevate_windows.go 的 isElevated。
func reconnectElevated() bool { return isElevated() }

// breakBySetTcpEntry 用 SetTcpEntry 系统级断开「远端端口=port」的那条连接。
// Windows 专用(capture 里该实现只在 windows 构建标签下存在)。
func breakBySetTcpEntry(port uint16) (string, bool) { return capture.BreakBySetTcpEntry(port) }

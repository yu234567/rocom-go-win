//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

// 管理员权限检测。
//
// 提权本身由 exe 内嵌的 manifest(rocom-go.manifest,requireAdministrator)负责:
// Windows 在进程启动时据此自动弹 UAC 提权,不依赖任何代码调用,也不会阻塞。
// (曾试过代码里调 ShellExecuteW("runas") 自重启,但那是阻塞调用,用户没处理
//  UAC 弹窗时会卡在启动最早阶段 —— 表现为「exe 卡死、无日志、无监听」,已弃用。)
//
// 本文件只保留 isElevated():供「重连游戏」判断走哪条断开路径
// (管理员 → SetTcpEntry 系统级断开;非管理员 → 回退发 RST)。

var (
	openProcessToken = syscall.NewLazyDLL("advapi32.dll").NewProc("OpenProcessToken")
	getTokenInfo     = syscall.NewLazyDLL("advapi32.dll").NewProc("GetTokenInformation")
)

const (
	tokenQuery = 0x0008
	// TokenElevation = 20(TOKEN_INFORMATION_CLASS),返回 TOKEN_ELEVATION{TokenIsElevated DWORD}。
	// 注意:不是 2(TokenGroups)、也不是 18(TokenElevationType)。
	tokenElevation = 20
)

// tokenElevationInfo 是 GetTokenInformation(TokenElevation) 的输出:1 个 DWORD。
type tokenElevationInfo struct {
	TokenIsElevated uint32
}

// isElevated 报告当前进程是否以管理员权限运行。
func isElevated() bool {
	proc, err := syscall.GetCurrentProcess()
	if err != nil {
		return false
	}
	var token syscall.Handle
	// OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, &token)
	r1, _, _ := openProcessToken.Call(
		uintptr(proc), tokenQuery,
		uintptr(unsafe.Pointer(&token)))
	if r1 == 0 || token == 0 {
		return false
	}
	defer syscall.CloseHandle(token)

	var info tokenElevationInfo
	var length uint32 = uint32(unsafe.Sizeof(info))
	var outLen uint32
	// GetTokenInformation(token, TokenElevation, &info, size, &outLen)
	// ⚠️ 第 5 个参数必须是**指向输出长度的指针**(out 参数)。之前传字面量 0 →
	// 该调用必然失败(r2=0)→ isElevated() 恒返回 false,即使以管理员运行也报
	// 「需要管理员权限」(用户实测 4.9.196 用管理员启动仍报此错)。
	r2, _, _ := getTokenInfo.Call(
		uintptr(token), tokenElevation,
		uintptr(unsafe.Pointer(&info)), uintptr(length),
		uintptr(unsafe.Pointer(&outLen)))
	if r2 == 0 {
		return false
	}
	return info.TokenIsElevated != 0
}

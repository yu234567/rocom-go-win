//go:build !windows

package main

import "io"

// 非 Windows 平台没有图形窗口:一律走命令行模式。
// 用函数而不是变量,是为了让 main.go 里的设置代码在两个平台都能编译。

func useGUIMode() bool  { return false }
func setUseGUIMode(bool) {}
func runGUI(webURL string, openOnStart bool) error { return nil }

// guiLogHook 在非 Windows 上就是原样返回(不接窗口)。
func guiLogHook(orig io.Writer) io.Writer { return orig }

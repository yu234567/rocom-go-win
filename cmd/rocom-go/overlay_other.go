//go:build !windows

package main

import "github.com/zxsos/rocom-go/internal/server"

// 非 Windows 没有原生悬浮窗。
func setupOverlay(*server.Server) {}
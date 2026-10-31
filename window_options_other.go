//go:build !darwin

package main

import "github.com/wailsapp/wails/v3/pkg/application"

// applyPlatformWindowOptions 在 Windows / Linux 上不做改动，
// 沿用原来的无边框自绘标题栏（右上角最小化/最大化/关闭按钮）。
func applyPlatformWindowOptions(_ *application.WebviewWindowOptions) {}

// registerPlatformWindowHooks 在 Windows / Linux 上不注册任何额外的窗口事件钩子，
// 关闭行为完全沿用原有的 AppService.Close（自绘 X 按钮）。
func registerPlatformWindowHooks(_ *application.WebviewWindow) {}

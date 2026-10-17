//go:build !windows

package main

import "github.com/wailsapp/wails/v3/pkg/application"

// applyWindowChrome 在非 Windows 平台无操作（图标与圆角仅需在 Windows 上覆盖）。
func applyWindowChrome(_ *application.WebviewWindow, _ []byte) {}

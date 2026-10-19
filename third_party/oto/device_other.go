//go:build !windows

package oto

// SetRenderDeviceID 在非 Windows 平台上为空实现（暂不支持指定输出设备）。
func SetRenderDeviceID(id string) {}

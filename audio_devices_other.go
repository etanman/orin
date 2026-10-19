//go:build !windows

package main

// enumRenderDevices 非 Windows 平台存根：暂不支持声卡枚举
func enumRenderDevices() ([]AudioDevice, error) {
	return nil, nil
}

//go:build !darwin

package main

import "github.com/wailsapp/wails/v3/pkg/application"

// Windows/Linux 没有模板图机制，沿用原来的彩色托盘小图
func setTrayIcon(tray *application.SystemTray) {
	tray.SetIcon(miniIconBytes)
}

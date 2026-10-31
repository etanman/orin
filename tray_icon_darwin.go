//go:build darwin

package main

import (
	_ "embed"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// 菜单栏模板图：44px（22pt @2x），底板 alpha 0.55、声波 alpha 0（镂空）。
// 模板图只用 alpha 通道，系统按菜单栏明暗自动染色（暗:白 / 亮:黑）。
//
//go:embed orin-mini-template.png
var trayTemplateBytes []byte

func setTrayIcon(tray *application.SystemTray) {
	tray.SetTemplateIcon(trayTemplateBytes)
}

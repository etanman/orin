package main

import (
	"github.com/wailsapp/wails/v3/pkg/application"
)

// AppService exposes native app/window controls to the custom (frameless) title bar.
type AppService struct{}

func (s *AppService) getWindow() application.Window {
	app := application.Get()
	if app == nil {
		return nil
	}
	return app.Window.Current()
}

// GetWindowSize 返回当前窗口尺寸档位（small/medium/large）。
func (s *AppService) GetWindowSize() string {
	return loadConfig().WindowSize
}

// SetWindowSize 设置窗口尺寸档位并实时应用，同时持久化供下次启动生效。
func (s *AppService) SetWindowSize(size string) {
	if _, ok := windowSizes[size]; !ok {
		size = defaultWindowSize
	}
	cur := loadConfig()
	cur.WindowSize = size
	if err := saveConfig(cur); err != nil {
		// 存档失败不影响本次调整
	}
	if w := s.getWindow(); w != nil {
		wh := windowSizes[size]
		w.SetSize(wh[0], wh[1])
		// 每档的最小尺寸限制随档位联动：切到该档后，窗口无法被拖得比该档更小
		w.SetMinSize(wh[0], wh[1])
	}
}

func (s *AppService) Minimize() {
	if w := s.getWindow(); w != nil {
		w.Minimise()
	}
}

// Maximize 在最大化与还原之间切换（重复点击可还原窗口）。
func (s *AppService) Maximize() {
	if w := s.getWindow(); w != nil {
		w.ToggleMaximise()
	}
}

// Close 点击标题栏 X：默认退出程序；若在设置中开启"最小化到系统托盘"，则隐藏到托盘而不退出。
func (s *AppService) Close() {
	if loadConfig().CloseToTray {
		if w := s.getWindow(); w != nil {
			w.Hide()
		}
		return
	}
	if app := application.Get(); app != nil {
		app.Quit()
	}
}

// GetCloseToTray 返回"点击关闭时最小化到系统托盘"是否开启。
func (s *AppService) GetCloseToTray() bool {
	return loadConfig().CloseToTray
}

// SetCloseToTray 设置"点击关闭时最小化到系统托盘"并持久化。
func (s *AppService) SetCloseToTray(on bool) {
	cur := loadConfig()
	cur.CloseToTray = on
	_ = saveConfig(cur)
}

// Quit 彻底退出程序。
func (s *AppService) Quit() {
	if app := application.Get(); app != nil {
		app.Quit()
	}
}

func (s *AppService) GetAppVersion() string {
	return "0.1.0"
}

// GetAppSettings 返回完整设置（供前端一次性加载）。
func (s *AppService) GetAppSettings() appSettings {
	return loadConfig()
}

// SetAppSettings 接收前端传入的完整设置并持久化。
func (s *AppService) SetAppSettings(cur appSettings) {
	_ = saveConfig(cur)
}

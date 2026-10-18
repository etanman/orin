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
	if err := saveConfig(appSettings{WindowSize: size}); err != nil {
		// 存档失败不影响本次调整
	}
	if w := s.getWindow(); w != nil {
		wh := windowSizes[size]
		w.SetSize(wh[0], wh[1])
	}
}

func (s *AppService) Minimize() {
	if w := s.getWindow(); w != nil {
		w.Minimise()
	}
}

func (s *AppService) Maximize() {
	if w := s.getWindow(); w != nil {
		w.Maximise()
	}
}

// Close 点击标题栏 X：最小化到系统托盘而不是退出程序。
// 若要真正退出，请使用托盘菜单的“退出”，或调用 Quit()。
func (s *AppService) Close() {
	if w := s.getWindow(); w != nil {
		w.Hide()
	}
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

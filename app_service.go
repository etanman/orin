package main

import (
	"github.com/wailsapp/wails/v3/pkg/application"
)

// AppService exposes native app/window controls to the custom (frameless) title bar.
type AppService struct{}

func (s *AppService) window() application.Window {
	app := application.Get()
	if app == nil {
		return nil
	}
	return app.Window.Current()
}

func (s *AppService) Minimize() {
	if w := s.window(); w != nil {
		w.Minimise()
	}
}

func (s *AppService) Maximize() {
	if w := s.window(); w != nil {
		w.Maximise()
	}
}

// Close 点击标题栏 X：最小化到系统托盘而不是退出程序。
// 若要真正退出，请使用托盘菜单的“退出”，或调用 Quit()。
func (s *AppService) Close() {
	if w := s.window(); w != nil {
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

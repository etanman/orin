package main

import (
	"os/exec"
	"runtime"

	"github.com/ebitengine/oto/v3"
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
	return "1.6.0"
}

// OpenURL 用系统默认浏览器打开外部链接（跨平台）。
// 供"关于"对话框里的 GitHub 反馈 / 支持作者 图标使用。
func (s *AppService) OpenURL(url string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		return exec.Command("open", url).Start()
	default: // linux
		return exec.Command("xdg-open", url).Start()
	}
}

// SetLanguage 接收前端解析的界面语言（zh/zh-TW/en），用于动态重建系统托盘右键菜单文案。
func (s *AppService) SetLanguage(lang string) error {
	if sysTray != nil {
		sysTray.SetMenu(buildTrayMenu(lang))
	}
	return nil
}

// GetAppSettings 返回完整设置（供前端一次性加载）。
func (s *AppService) GetAppSettings() appSettings {
	return loadConfig()
}

// Log 供前端 JS 埋点，把执行进度写入 orin-crash.log，用于定位"界面假死"卡点。
func (s *AppService) Log(msg string) { appendLog("JS: %s", msg) }

// SetAppSettings 接收前端传入的设置并持久化。
// 只覆盖前端管理的字段；WindowSize/CloseToTray/LastPlay 由各自接口单独维护，避免被覆盖。
func (s *AppService) SetAppSettings(in appSettings) {
	cur := loadConfig()
	cur.AutoPlay = in.AutoPlay
	cur.WaveStyle = in.WaveStyle
	cur.LeftWidth = in.LeftWidth
	cur.FxEQ = in.FxEQ
	cur.FxTone = in.FxTone
	cur.FxEQMode = in.FxEQMode
	cur.RememberPlay = in.RememberPlay
	cur.Theme = in.Theme
	cur.CoverStyle = in.CoverStyle
	cur.Volume = in.Volume // 音量持久化（0..1），重启恢复
	_ = saveConfig(cur)
}

// SetLastPlay 保存上次播放状态（仅在"记住上次播放状态"开启时生效）。
func (s *AppService) SetLastPlay(st playState) {
	cur := loadConfig()
	if !cur.RememberPlay {
		return
	}
	cur.LastPlay = &st
	_ = saveConfig(cur)
}

// GetLastPlay 返回上次播放状态（未开启或无记录时返回 nil）。
func (s *AppService) GetLastPlay() *playState {
	cur := loadConfig()
	if !cur.RememberPlay {
		return nil
	}
	return cur.LastPlay
}

// GetAudioDevices 枚举当前可用的声卡输出设备（含系统默认设备标记）。
func (s *AppService) GetAudioDevices() []AudioDevice {
	devices, err := enumRenderDevices()
	if err != nil {
		appendLog("GetAudioDevices fail: %v", err)
		return []AudioDevice{}
	}
	return devices
}

// GetAudioDevice 返回当前选定的输出设备 ID（空串表示跟随系统默认）。
func (s *AppService) GetAudioDevice() string {
	return loadConfig().AudioDeviceID
}

// SetAudioDevice 保存用户选定的输出设备并立即生效（播放不中断，约 500ms 内无缝切换）。
// id 为空串时恢复跟随系统默认输出设备。
func (s *AppService) SetAudioDevice(id string) {
	cur := loadConfig()
	cur.AudioDeviceID = id
	_ = saveConfig(cur)
	oto.SetRenderDeviceID(id)
	appendLog("SetAudioDevice: %s", id)
}

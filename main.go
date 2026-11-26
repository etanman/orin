package main

import (
	"embed"
	"log"
	"runtime"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

//go:embed all:frontend
var assets embed.FS

//go:embed orin.png
var winIconBytes []byte

//go:embed orin-macos-icon.png
var macIconBytes []byte

//go:embed orin-mini.png
var miniIconBytes []byte

// runtimeIcon 返回应用/窗口图标字节。Windows/Linux 沿用 orin.png（满幅）；macOS 使用
// 标准留白母版图（内容约占 80%），使运行时覆盖的 Dock 图标与系统图标大小一致。
func runtimeIcon() []byte {
	if runtime.GOOS == "darwin" {
		return macIconBytes
	}
	return winIconBytes
}

// mainWin 保存主窗口引用，供"打开Orin"/第二实例唤起时使用
var mainWin *application.WebviewWindow

// sysTray 保存系统托盘引用，供语言切换时动态重建右键菜单
var sysTray *application.SystemTray

// buildTrayMenu 根据界面语言构建系统托盘右键菜单，供启动与语言切换时重建。
func buildTrayMenu(lang string) *application.Menu {
	menu := application.NewMenu()
	menu.Add(trayLabel(lang, "open")).OnClick(func(*application.Context) {
		if mainWin != nil {
			mainWin.Show().Focus()
		}
	})
	menu.Add(trayLabel(lang, "settings")).OnClick(func(*application.Context) {
		// 唤起窗口并通知前端打开设置面板
		if mainWin != nil {
			mainWin.Show().Focus()
		}
		application.Get().Event.Emit("open-settings", map[string]any{})
	})
	menu.AddSeparator()
	menu.Add(trayLabel(lang, "quit")).OnClick(func(*application.Context) {
		if app := application.Get(); app != nil {
			app.Quit()
		}
	})
	return menu
}

// trayLabel 返回托盘右键菜单文案在指定语言下的翻译。
func trayLabel(lang, key string) string {
	open, settings, quit := "打开Orin", "设置", "退出"
	switch lang {
	case "en":
		open, settings, quit = "Open Orin", "Settings", "Quit"
	case "zh-TW":
		open, settings, quit = "開啟Orin", "設定", "退出"
	}
	switch key {
	case "open":
		return open
	case "settings":
		return settings
	default:
		return quit
	}
}

// windowThemeBackground 返回与用户界面主题匹配的窗口初始背景色：
// light 用白色，dark（默认）用接近黑的底色，避免加载 HTML 前闪现相反颜色。
func windowThemeBackground(theme string) application.RGBA {
	if theme == "light" {
		return application.NewRGB(255, 255, 255)
	}
	return application.NewRGB(18, 18, 22)
}

// trackWindowPosition 后台持续追踪窗口位置并保存。
// 只在窗口健康（可见、未最小化、未最大化）且坐标为正常范围时记录，
// 因为 Windows 在窗口最小化时 GetWindowRect 会返回 (-32000,-32000) 之类的异常坐标。
// 这样最小化还原后 restoreWindowPosition 用的是最小化前记录的真正位置。
func trackWindowPosition(w *application.WebviewWindow) {
	t := time.NewTicker(300 * time.Millisecond)
	defer t.Stop()
	var lastX, lastY int
	first := true
	if cur := loadConfig(); cur.HasWindowPos {
		lastX, lastY = cur.WindowX, cur.WindowY
	}
	for range t.C {
		if w == nil || !w.IsVisible() || w.IsMinimised() || w.IsMaximised() {
			continue
		}
		x, y := w.Position()
		if x < -1000 || y < -1000 { // 最小化等异常坐标
			continue
		}
		if first || x != lastX || y != lastY {
			first = false
			lastX, lastY = x, y
			cur := loadConfig()
			cur.WindowX, cur.WindowY, cur.HasWindowPos = x, y, true
			_ = saveConfig(cur)
		}
	}
}

// restoreWindowPosition 若上次保存过窗口位置，则把窗口移回该位置。
// 用于：启动首显时恢复上次位置；最小化还原时纠正系统把无边框窗口摆到右下角的错位。
func restoreWindowPosition(w *application.WebviewWindow) {
	if w == nil {
		return
	}
	cur := loadConfig()
	if !cur.HasWindowPos {
		return
	}
	w.SetPosition(cur.WindowX, cur.WindowY)
}

func main() {
	// 任意 goroutine 的 panic/fatal 都落盘到 orin-crash.log（Finder 启动时没有 stderr）
	installCrashOutput()
	// 全局崩溃捕获：把 panic 堆栈写入 orin-crash.log，便于定位闪退根因
	defer recoverPanic()

	// 把 exe 同目录 plugins\ 加入 DLL 搜索路径，供 FFmpeg / lame 动态库运行时加载
	setupPluginDir()

	app := application.New(application.Options{
		Name:        "Orin",
		Description: "A modern music player replacing foobar2000",
		Icon:        runtimeIcon(),
		Assets: application.AssetOptions{
			Handler: uiScaleMiddleware(coverHTTPMiddleware(application.BundledAssetFileServer(assets))),
		},
		Services: []application.Service{
			application.NewService(&LibraryService{}),
			application.NewService(&LyricsService{}),
			application.NewService(&AppService{}),
			application.NewService(&AudioService{}),
			application.NewService(&CDService{}),
			application.NewServiceWithOptions(&MediaService{}, application.ServiceOptions{
				Route: "/media",
			}),
		},
		Windows: application.WindowsOptions{
			// 关闭窗口不自动退出：退出逻辑由 AppService.Close 统一控制
			// （点击自绘标题栏 X → Close()，支持"最小化到系统托盘"）。
			DisableQuitOnLastWindowClosed: true,
		},
		// 单实例：窗口与托盘只允许一个程序实例；二次启动时唤起已运行窗口并退出
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: "com.orin.player",
			OnSecondInstanceLaunch: func(data application.SecondInstanceData) {
				if mainWin != nil {
					mainWin.Show().Focus()
				}
			},
		},
	})

	// 创建窗口时就直接使用上次保存的尺寸档位和位置（而不是先按默认档居中显示、
	// 再由 WindowShow 里的 SetSize/SetPosition 调整）。窗口一出现就是最终尺寸和
	// 最终位置，避免启动瞬间"先在屏幕中间闪一下再跳回原位"，也避免放大过程中
	// 新扩展出来、WebView 还没重绘的白色条（右/下边缘的白边）。
	cfg := loadConfig()
	winW, winH := 1062, 684 // 默认档 small
	if size := cfg.WindowSize; size != "" {
		if wh, ok := windowSizes[size]; ok {
			winW, winH = wh[0], wh[1]
		}
	}

	winOpts := application.WebviewWindowOptions{
		Name:           "main",
		Title:          "Orin",
		Width:          winW,
		Height:         winH,
		MinWidth:       winW,
		MinHeight:      winH,
		Frameless:      true,
		URL:            "/",
		EnableFileDrop: true,
		Windows: application.WindowsWindow{
			Theme:                             application.Dark,
			DisableFramelessWindowDecorations: true,
			NonClientRegionSupport:            true,
		},
		// 窗口背景色跟随用户上次保存的主题：深色用接近黑的底色，浅色用白色，
		// 避免 HTML 内容渲染前先闪现与最终主题相反的颜色（例如浅色主题下的黑窗）。
		BackgroundColour: windowThemeBackground(cfg.Theme),
		StartState:       application.WindowStateNormal,
	}
	// 上次退出时保存了坐标：直接以该坐标创建窗口（WindowXY），不要先居中再移动
	if cfg.HasWindowPos {
		winOpts.InitialPosition = application.WindowXY
		winOpts.X = cfg.WindowX
		winOpts.Y = cfg.WindowY
	}
	// macOS：改用原生标题栏（保留系统交通灯按钮），其余平台保持无边框自绘标题栏
	applyPlatformWindowOptions(&winOpts)
	win := app.Window.NewWithOptions(winOpts)
	mainWin = win
	// macOS：接管原生交通灯关闭按钮，避免窗口被销毁后托盘无法再唤起
	registerPlatformWindowHooks(win)

	// 接收系统级文件拖放，把文件路径转发给前端
	win.OnWindowEvent(events.Common.WindowFilesDropped, func(event *application.WindowEvent) {
		files := event.Context().DroppedFiles()
		if len(files) > 0 {
			application.Get().Event.Emit("files-dropped", map[string]any{
				"files": files,
			})
		}
	})

	// 窗口首次显示时：覆盖窗口/任务栏图标为 orin-mini、应用系统窗口圆角、
	// 初始化任务栏缩略图工具栏（上一首/播放暂停/下一首）、应用上次保存的窗口位置，
	// 并应用上次保存的非默认尺寸档位（含该档的最小尺寸限制，窗口已就绪时操作才安全）
	win.OnWindowEvent(events.Common.WindowShow, func(event *application.WindowEvent) {
		applyWindowChrome(win, miniIconBytes)
		InitThumbbar(uintptr(win.NativeWindow()))
		restoreWindowPosition(win)
		if size := loadConfig().WindowSize; size != "" && size != defaultWindowSize {
			wh, ok := windowSizes[size]
			if !ok {
				return
			}
			win.SetSize(wh[0], wh[1])
			win.SetMinSize(wh[0], wh[1])
		}
	})

	// 记住/还原窗口位置：
	// - 位置由后台定时任务持续追踪（见 trackWindowPosition），只记录窗口健康（非最小化）
	//   状态下的坐标，避免最小化时 Windows 返回 -32000 异常坐标被误存
	// - 启动首显时恢复上次保存的位置
	// - 从最小化/托盘还原时，回到上次保存的位置（纠正系统把无边框窗口摆到右下角的错位）
	win.OnWindowEvent(events.Common.WindowShow, func(event *application.WindowEvent) {
		restoreWindowPosition(win)
	})
	win.OnWindowEvent(events.Common.WindowRestore, func(event *application.WindowEvent) {
		restoreWindowPosition(win)
	})
	// 启动后启动后台任务，持续追踪并保存窗口位置
	go trackWindowPosition(win)

	// 系统托盘：图标（orin-mini）、右键菜单（打开Orin / 设置 / 退出）、双击还原窗口
	// 首次以中文构建，前端加载后按用户界面语言 SetLanguage 重建
	sysTray = app.SystemTray.New()
	setTrayIcon(sysTray) // macOS 用模板图，Windows/Linux 用彩色小图
	sysTray.SetTooltip("Orin")
	sysTray.SetMenu(buildTrayMenu("zh"))
	sysTray.AttachWindow(win) // 左键单击切换显示 / 隐藏
	// macOS：AttachWindow 的左键单击会先把窗口挪到托盘图标下方（Windows 的托盘弹窗行为）
	// 再显示，mac 上表现为"正式界面出现前先在托盘附近闪一下窗口影子"。这里改用自定义
	// 点击处理，直接在原位置显示/隐藏；Windows/Linux 保持原有行为。
	// 右键仍沿用 AttachWindow，菜单弹出前会先收起窗口。
	if runtime.GOOS == "darwin" {
		sysTray.OnClick(func() {
			if win.IsVisible() {
				win.Hide()
				return
			}
			win.Show().Focus()
		})
	}
	sysTray.OnDoubleClick(func() {
		win.Show().Focus()
	})

	err := app.Run()
	if err != nil {
		log.Fatal(err)
	}
}

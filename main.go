package main

import (
	"embed"
	"log"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

//go:embed all:frontend
var assets embed.FS

//go:embed orin.png
var iconBytes []byte

//go:embed orin-mini.png
var miniIconBytes []byte

// mainWin 保存主窗口引用，供"打开Orin"/第二实例唤起时使用
var mainWin *application.WebviewWindow

// windowThemeBackground 返回与用户界面主题匹配的窗口初始背景色：
// light 用白色，dark（默认）用接近黑的底色，避免加载 HTML 前闪现相反颜色。
func windowThemeBackground(theme string) application.RGBA {
	if theme == "light" {
		return application.NewRGB(255, 255, 255)
	}
	return application.NewRGB(18, 18, 22)
}

func main() {
	// 全局崩溃捕获：把 panic 堆栈写入 orin-crash.log，便于定位闪退根因
	defer recoverPanic()

	app := application.New(application.Options{
		Name:        "Orin Player",
		Description: "A modern music player replacing foobar2000",
		Icon:        iconBytes,
		Assets: application.AssetOptions{
			Handler: application.BundledAssetFileServer(assets),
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

	win := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:          "main",
		Title:         "Orin Player",
		Width:         1180,
		Height:        760,
		MinWidth:      1180,
		MinHeight:     760,
		Frameless:     true,
		URL:           "/",
		EnableFileDrop: true,
		Windows: application.WindowsWindow{
			Theme:                  application.Dark,
			DisableFramelessWindowDecorations: true,
			NonClientRegionSupport: true,
		},
		// 窗口背景色跟随用户上次保存的主题：深色用接近黑的底色，浅色用白色，
		// 避免 HTML 内容渲染前先闪现与最终主题相反的颜色（例如浅色主题下的黑窗）。
		BackgroundColour: windowThemeBackground(loadConfig().Theme),
		StartState:       application.WindowStateNormal,
	})
	mainWin = win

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
	// 初始化任务栏缩略图工具栏（上一首/播放暂停/下一首），
	// 并应用上次保存的非默认尺寸档位（含该档的最小尺寸限制，窗口已就绪时操作才安全）。
	win.OnWindowEvent(events.Common.WindowShow, func(event *application.WindowEvent) {
		applyWindowChrome(win, miniIconBytes)
		InitThumbbar(uintptr(win.NativeWindow()))
		if size := loadConfig().WindowSize; size != "" && size != defaultWindowSize {
			wh, ok := windowSizes[size]
			if !ok {
				return
			}
			win.SetSize(wh[0], wh[1])
			win.SetMinSize(wh[0], wh[1])
		}
	})

	// 系统托盘：图标（orin-mini）、右键菜单（打开Orin / 退出）、双击还原窗口
	menu := application.NewMenu()
	menu.Add("打开Orin").OnClick(func(*application.Context) {
		win.Show().Focus()
	})
	menu.AddSeparator()
	menu.Add("退出").OnClick(func(*application.Context) {
		app.Quit()
	})
	tray := app.SystemTray.New()
	tray.SetIcon(miniIconBytes).SetTooltip("Orin Player")
	tray.SetMenu(menu)
	tray.AttachWindow(win) // 左键单击切换显示 / 隐藏
	tray.OnDoubleClick(func() {
		win.Show().Focus()
	})

	err := app.Run()
	if err != nil {
		log.Fatal(err)
	}
}

//go:build darwin

package main

import (
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

// applyPlatformWindowOptions 在 macOS 上把窗口切换为原生标题栏模式：
// 保留系统自带的红/黄/绿交通灯按钮（左上角），隐藏标题文字与标题栏底色，
// 并让网页内容铺满整个窗口（含标题栏区域），从而与 macOS 应用惯例一致。
// 拖拽由前端 style.css 里的 --wails-draggable 控制，这里不设
// InvisibleTitleBarHeight，避免整条顶栏吞掉菜单按钮的点击事件。
func applyPlatformWindowOptions(o *application.WebviewWindowOptions) {
	o.Frameless = false
	o.Mac.TitleBar = application.MacTitleBarHidden
	o.Mac.InvisibleTitleBarHeight = 0
}

// registerPlatformWindowHooks 接管 macOS 原生交通灯的红色关闭按钮。
// Wails 默认在收到 WindowClosing 后会直接销毁窗口（DisableQuitOnLastWindowClosed
// 为 true，程序继续驻留托盘，但窗口没了，托盘"打开Orin"就再也唤不起来）。
// 这里用 RegisterHook 同步拦截并取消销毁，改为执行与自绘标题栏关闭按钮
// 完全相同的逻辑：开启"最小化到系统托盘"时隐藏窗口，否则退出程序。
func registerPlatformWindowHooks(w *application.WebviewWindow) {
	// WKWebView 默认带一层不透明白底，网页首帧绘制前会白闪；Windows 上 Wails
	// 会同时设置窗口与 WebView 的底色，所以只有 macOS 需要这一步。
	// 窗口显示事件在窗口已经出现在屏幕上之后才触发，只靠它会残留几帧白闪，
	// 因此在窗口创建时就立刻设置，并在 webview 尚未挂到视图树、或晚于窗口
	// 显示才创建的情况下短暂重试（操作幂等）。
	setWebviewBackgroundColour(w, windowThemeBackground(loadConfig().Theme))
	go func() {
		for i := 0; i < 20; i++ {
			time.Sleep(50 * time.Millisecond)
			setWebviewBackgroundColour(w, windowThemeBackground(loadConfig().Theme))
		}
	}()
	w.OnWindowEvent(events.Common.WindowShow, func(e *application.WindowEvent) {
		setWebviewBackgroundColour(w, windowThemeBackground(loadConfig().Theme))
	})
	w.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		e.Cancel()
		// 放到独立 goroutine 执行，避免在事件分发线程里同步阻塞（退出/隐藏都会回主线程）
		go func() {
			if loadConfig().CloseToTray {
				w.Hide()
				return
			}
			if app := application.Get(); app != nil {
				app.Quit()
			}
		}()
	})
}

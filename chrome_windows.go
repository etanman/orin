//go:build windows

package main

import (
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/w32"
)

// DWMWA_WINDOW_CORNER_PREFERENCE 与 DWMWCP_ROUND（w32 包未导出，需自定义）
const (
	dwmwaWindowCornerPreference = 33
	dwmcpRound                  = 2
)

// applyWindowChrome 在 Windows 上：
//  1. 把窗口/任务栏图标覆盖为 orin-mini；
//  2. 通过 DWM 让系统窗口真正带圆角。
//
// nativeWindow() 返回 unsafe.Pointer（Windows 下即 hwnd）。图标以 WM_SETICON
// 发送大、小两个图标（任务栏/标题栏都会读取）。窗口会复制图标句柄，因此使用后
// 可立即销毁。
func applyWindowChrome(win *application.WebviewWindow, mini []byte) {
	hwnd := w32.HWND(uintptr(win.NativeWindow()))
	if hwnd == 0 {
		return
	}

	// 1) 窗口 / 任务栏图标 -> orin-mini
	big, errBig := w32.CreateLargeHIconFromImage(mini)
	if errBig == nil && big != 0 {
		w32.SendMessage(hwnd, w32.WM_SETICON, w32.ICON_BIG, uintptr(big))
		w32.DestroyIcon(big)
	}
	small, errSmall := w32.CreateSmallHIconFromImage(mini)
	if errSmall == nil && small != 0 {
		w32.SendMessage(hwnd, w32.WM_SETICON, w32.ICON_SMALL, uintptr(small))
		w32.DestroyIcon(small)
	}

	// 2) 系统窗口圆角（Windows 11 DWM）
	round := int32(dwmcpRound)
	w32.DwmSetWindowAttribute(hwnd, w32.DWMWINDOWATTRIBUTE(dwmwaWindowCornerPreference),
		unsafe.Pointer(&round), uintptr(unsafe.Sizeof(round)))
}

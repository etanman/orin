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
// nativeWindow() 返回 unsafe.Pointer（Windows 下即 hwnd）。注意：WM_SETICON 不会
// 复制图标——窗口与任务栏后续渲染直接使用传入的句柄，因此自己创建的 HICON 必须
// 保持存活（存到 lastIcon* 中，下次替换时才销毁旧句柄），不能像 DestroyIcon
// 注释旧写法那样设完立即销毁，否则任务栏/Alt-Tab 会回退到窗口类的通用图标。

// 上一次通过 WM_SETICON 设置的大/小图标句柄（由本进程创建，替换时销毁）
var (
	lastBigIcon   w32.HICON
	lastSmallIcon w32.HICON
)

func applyWindowChrome(win *application.WebviewWindow, mini []byte) {
	hwnd := w32.HWND(uintptr(win.NativeWindow()))
	if hwnd == 0 {
		return
	}

	// 1) 窗口 / 任务栏图标 -> orin-mini（句柄需保持存活，见上方注释）
	big, errBig := w32.CreateLargeHIconFromImage(mini)
	if errBig == nil && big != 0 {
		w32.SendMessage(hwnd, w32.WM_SETICON, w32.ICON_BIG, uintptr(big))
		if lastBigIcon != 0 && lastBigIcon != big {
			w32.DestroyIcon(lastBigIcon)
		}
		lastBigIcon = big
	}
	small, errSmall := w32.CreateSmallHIconFromImage(mini)
	if errSmall == nil && small != 0 {
		w32.SendMessage(hwnd, w32.WM_SETICON, w32.ICON_SMALL, uintptr(small))
		if lastSmallIcon != 0 && lastSmallIcon != small {
			w32.DestroyIcon(lastSmallIcon)
		}
		lastSmallIcon = small
	}

	// 2) 系统窗口圆角（Windows 11 DWM）
	round := int32(dwmcpRound)
	w32.DwmSetWindowAttribute(hwnd, w32.DWMWINDOWATTRIBUTE(dwmwaWindowCornerPreference),
		unsafe.Pointer(&round), uintptr(unsafe.Sizeof(round)))
}

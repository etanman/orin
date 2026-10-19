//go:build windows

package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"syscall"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/w32"
)

// 自定义 ITaskbarList3（导出 Vtbl 以便访问 ThumbBar* 方法）
type iTaskbarList3 struct {
	vtbl       *taskbarList3Vtbl
	needUninit bool
}

type taskbarList3Vtbl struct {
	QueryInterface        uintptr
	AddRef                uintptr
	Release               uintptr
	HrInit                uintptr
	AddTab                uintptr
	DeleteTab             uintptr
	ActivateTab           uintptr
	SetActiveAlt          uintptr
	MarkFullscreenWindow  uintptr
	SetProgressValue      uintptr
	SetProgressState      uintptr
	RegisterTab           uintptr
	UnregisterTab         uintptr
	SetTabOrder           uintptr
	SetTabActive          uintptr
	ThumbBarAddButtons    uintptr
	ThumbBarUpdateButtons uintptr
	ThumbBarSetImageList  uintptr
	SetOverlayIcon        uintptr
	SetThumbnailTooltip   uintptr
	SetThumbnailClip      uintptr
}

func newTaskbarList3() (tb *iTaskbarList3, err error) {
	defer func() {
		if r := recover(); r != nil {
			tb = nil
			err = fmt.Errorf("COM init panic: %v", r)
		}
	}()
	const coinitApartment = 0x2
	hr := w32.CoInitializeEx(coinitApartment)
	// S_OK(0) / S_FALSE(1) 表示本线程 COM 已就绪，需配对调用 CoUninitialize；
	// RPC_E_CHANGED_MODE(0x80010106) 表示已用其他模型初始化，此时不调用 CoUninitialize。
	needUninit := hr == 0 || hr == 1
	hr2 := w32.CoCreateInstance(&w32.CLSID_TaskbarList, w32.CLSCTX_INPROC_SERVER, &w32.IID_ITaskbarList3, uintptr(unsafe.Pointer(&tb)))
	if hr2 != 0 {
		if needUninit {
			w32.CoUninitialize()
		}
		return nil, syscall.Errno(hr2)
	}
	if r, _, _ := syscall.SyscallN(tb.vtbl.HrInit, uintptr(unsafe.Pointer(tb))); r != 0 {
		syscall.SyscallN(tb.vtbl.Release, uintptr(unsafe.Pointer(tb)))
		if needUninit {
			w32.CoUninitialize()
		}
		return nil, syscall.Errno(r)
	}
	tb.needUninit = needUninit
	return tb, nil
}

func (t *iTaskbarList3) release() {
	if t != nil {
		syscall.SyscallN(t.vtbl.Release, uintptr(unsafe.Pointer(t)))
		if t.needUninit {
			w32.CoUninitialize()
		}
	}
}

// THUMBBUTTON 对应 Windows 的 THUMBBUTTON 结构
type THUMBBUTTON struct {
	DwMask  uint32
	IId     uint32
	IBitmap uint32
	HIcon   w32.HICON
	SzTip   [260]uint16
	DwFlags uint32
}

const (
	THB_ICON    = 0x2
	THB_TOOLTIP = 0x4
	THB_FLAGS   = 0x8
	THBF_ENABLED = 0
)

// 缩略图按钮 ID
const (
	btnPrev = 1001
	btnPlay = 1002
	btnNext = 1003
)

var (
	taskbar        *iTaskbarList3
	taskbarHWND    w32.HWND
	imgList        w32.HIMAGELIST
	origWndProc    uintptr
	thumbbarInited bool
)

func strToUTF16(s string) [260]uint16 {
	var arr [260]uint16
	r := []rune(s)
	for i := 0; i < len(r) && i < 259; i++ {
		arr[i] = uint16(r[i])
	}
	return arr
}

func mathAbs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// drawIcon 生成 24x24 RGBA 图标
func drawIcon(draw func(x, y int) color.RGBA) w32.HICON {
	const s = 24
	img := image.NewRGBA(image.Rect(0, 0, s, s))
	for y := 0; y < s; y++ {
		for x := 0; x < s; x++ {
			img.SetRGBA(x, y, draw(x, y))
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	h, _ := w32.CreateSmallHIconFromImage(buf.Bytes())
	return h
}

func makePrevIcon() w32.HICON {
	return drawIcon(func(x, y int) color.RGBA {
		t1 := x >= 4 && x <= 10 && float64(y) >= 6 && float64(y) <= 18 &&
			float64(x-4) >= mathAbs((float64(y)-12)*0.5)
		t2 := x >= 10 && x <= 16 && float64(y) >= 6 && float64(y) <= 18 &&
			float64(16-x) >= mathAbs((float64(y)-12)*0.5)
		if t1 || t2 {
			return color.RGBA{255, 255, 255, 255}
		}
		return color.RGBA{0, 0, 0, 0}
	})
}

func makePlayIcon() w32.HICON {
	return drawIcon(func(x, y int) color.RGBA {
		if float64(y) >= 5 && float64(y) <= 19 && x >= 7 && x <= 18 {
			dy := float64(y - 12)
			xRight := 18.0 - mathAbs(dy)*(11.0/7.0)
			if float64(x) <= xRight+0.5 {
				return color.RGBA{255, 255, 255, 255}
			}
		}
		return color.RGBA{0, 0, 0, 0}
	})
}

func makePauseIcon() w32.HICON {
	return drawIcon(func(x, y int) color.RGBA {
		if (x >= 7 && x <= 10 || x >= 14 && x <= 17) && y >= 5 && y <= 19 {
			return color.RGBA{255, 255, 255, 255}
		}
		return color.RGBA{0, 0, 0, 0}
	})
}

func makeNextIcon() w32.HICON {
	return drawIcon(func(x, y int) color.RGBA {
		t1 := x >= 8 && x <= 14 && float64(y) >= 6 && float64(y) <= 18 &&
			float64(x-8) >= mathAbs((float64(y)-12)*0.5)
		t2 := x >= 14 && x <= 20 && float64(y) >= 6 && float64(y) <= 18 &&
			float64(20-x) >= mathAbs((float64(y)-12)*0.5)
		if t1 || t2 {
			return color.RGBA{255, 255, 255, 255}
		}
		return color.RGBA{0, 0, 0, 0}
	})
}

// thumbbarWndProc 子类化窗口过程，捕获缩略图按钮的 WM_COMMAND
func thumbbarWndProc(hwnd w32.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	if msg == w32.WM_COMMAND {
		id := uint32(wParam & 0xFFFF)
		switch id {
		case btnPrev:
			emitThumbbarEvent("prev")
			return 0
		case btnPlay:
			emitThumbbarEvent("toggle")
			return 0
		case btnNext:
			emitThumbbarEvent("next")
			return 0
		}
	}
	return w32.CallWindowProc(origWndProc, hwnd, msg, wParam, lParam)
}

func emitThumbbarEvent(name string) {
	if app := application.Get(); app != nil {
		app.Event.Emit("thumbbar", map[string]any{"action": name})
	}
}

// InitThumbbar 在窗口显示后初始化任务栏缩略图工具栏
func InitThumbbar(hwnd uintptr) {
	if thumbbarInited {
		return
	}
	taskbarHWND = w32.HWND(hwnd)

	var err error
	taskbar, err = newTaskbarList3()
	if err != nil || taskbar == nil {
		return
	}

	iconPrev := makePrevIcon()
	iconPlay := makePlayIcon()
	iconPause := makePauseIcon()
	iconNext := makeNextIcon()
	defer func() {
		w32.DestroyIcon(iconPrev)
		w32.DestroyIcon(iconPlay)
		w32.DestroyIcon(iconPause)
		w32.DestroyIcon(iconNext)
	}()

	imgList = w32.ImageList_Create(24, 24, w32.ILC_COLOR32, 4, 0)
	w32.ImageList_AddIcon(imgList, iconPrev)  // 0
	w32.ImageList_AddIcon(imgList, iconPlay)  // 1
	w32.ImageList_AddIcon(imgList, iconPause) // 2
	w32.ImageList_AddIcon(imgList, iconNext)  // 3

	// ThumbBarSetImageList
	syscall.SyscallN(
		taskbar.vtbl.ThumbBarSetImageList,
		uintptr(unsafe.Pointer(taskbar)),
		uintptr(taskbarHWND),
		uintptr(imgList),
	)

	// 三个按钮：上一首(0) + 播放(1) + 下一首(3)
	buttons := [3]THUMBBUTTON{
		{DwMask: THB_ICON | THB_TOOLTIP | THB_FLAGS, IId: btnPrev, IBitmap: 0, SzTip: strToUTF16("上一首"), DwFlags: THBF_ENABLED},
		{DwMask: THB_ICON | THB_TOOLTIP | THB_FLAGS, IId: btnPlay, IBitmap: 1, SzTip: strToUTF16("播放"), DwFlags: THBF_ENABLED},
		{DwMask: THB_ICON | THB_TOOLTIP | THB_FLAGS, IId: btnNext, IBitmap: 3, SzTip: strToUTF16("下一首"), DwFlags: THBF_ENABLED},
	}

	syscall.SyscallN(
		taskbar.vtbl.ThumbBarAddButtons,
		uintptr(unsafe.Pointer(taskbar)),
		uintptr(taskbarHWND),
		uintptr(3),
		uintptr(unsafe.Pointer(&buttons)),
	)

	// 子类化窗口过程以捕获按钮点击
	cb := syscall.NewCallback(thumbbarWndProc)
	origWndProc = w32.SetWindowLongPtr(taskbarHWND, w32.GWLP_WNDPROC, cb)

	thumbbarInited = true
}

// UpdateThumbbarPlayState 根据播放状态切换播放/暂停图标
func UpdateThumbbarPlayState(playing bool) {
	if !thumbbarInited || taskbar == nil {
		return
	}
	var idx uint32 = 1 // 播放
	var tip = "播放"
	if playing {
		idx = 2 // 暂停
		tip = "暂停"
	}
	btn := THUMBBUTTON{
		DwMask:  THB_ICON | THB_TOOLTIP | THB_FLAGS,
		IId:     btnPlay,
		IBitmap: idx,
		SzTip:   strToUTF16(tip),
		DwFlags: THBF_ENABLED,
	}
	syscall.SyscallN(
		taskbar.vtbl.ThumbBarUpdateButtons,
		uintptr(unsafe.Pointer(taskbar)),
		uintptr(taskbarHWND),
		uintptr(1),
		uintptr(unsafe.Pointer(&btn)),
	)
}

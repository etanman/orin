//go:build windows

package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"runtime"
	"syscall"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/w32"
)

// 自定义 ITaskbarList3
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
		}
	}()
	const coinitApartment = 0x2
	hr := w32.CoInitializeEx(coinitApartment)
	needUninit := hr == 0 || hr == 1
	hr2 := w32.CoCreateInstance(&w32.CLSID_TaskbarList, w32.CLSCTX_INPROC_SERVER, &w32.IID_ITaskbarList3, uintptr(unsafe.Pointer(&tb)))
	if hr2 != 0 {
		if needUninit {
			w32.CoUninitialize()
		}
		return nil, fmt.Errorf("CoCreateInstance: %w", syscall.Errno(hr2))
	}
	if r, _, _ := syscall.SyscallN(tb.vtbl.HrInit, uintptr(unsafe.Pointer(tb))); r != 0 {
		syscall.SyscallN(tb.vtbl.Release, uintptr(unsafe.Pointer(tb)))
		if needUninit {
			w32.CoUninitialize()
		}
		return nil, fmt.Errorf("HrInit: %w", syscall.Errno(r))
	}
	tb.needUninit = needUninit
	return tb, nil
}

// THUMBBUTTON 结构
type THUMBBUTTON struct {
	DwMask  uint32
	IId     uint32
	IBitmap uint32
	HIcon   w32.HICON
	SzTip   [260]uint16
	DwFlags uint32
}

const (
	THB_ICON     = 0x2
	THB_TOOLTIP  = 0x4
	THB_FLAGS    = 0x8
	THBF_ENABLED = 0
)

const (
	btnPrev = 1001
	btnPlay = 1002
	btnNext = 1003
)

var (
	taskbar        *iTaskbarList3
	taskbarHWND    w32.HWND
	origWndProc    uintptr
	thumbbarInited bool

	// 长期持有图标句柄，避免被 GC/ImageList 回收
	iconPrev  w32.HICON
	iconPlay  w32.HICON
	iconPause w32.HICON
	iconNext  w32.HICON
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

// drawIcon 生成 32x32 PNG 转 HICON。图形白色不透明，背景全透明
func drawIcon(fn func(x, y int) color.RGBA) w32.HICON {
	const s = 32
	img := image.NewRGBA(image.Rect(0, 0, s, s))
	for y := 0; y < s; y++ {
		for x := 0; x < s; x++ {
			img.SetRGBA(x, y, fn(x, y))
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	h, _ := w32.CreateLargeHIconFromImage(buf.Bytes())
	return h
}

func makePrevIcon() w32.HICON {
	return drawIcon(func(x, y int) color.RGBA {
		// ⏮ 竖线 |◀
		a := x >= 5 && x <= 8 && y >= 6 && y <= 26
		b := x >= 10 && x <= 24 && y >= 8 && y <= 24 &&
			(float64(x-10))/14.0 >= mathAbs((float64(y)-16))/8.0
		if a || b {
			return color.RGBA{0, 0, 0, 255}
		}
		return color.RGBA{0, 0, 0, 0}
	})
}

func makePlayIcon() w32.HICON {
	return drawIcon(func(x, y int) color.RGBA {
		// ▶ 实心三角（DIB 翻转后实际朝右）
		if y >= 6 && y <= 26 && x >= 6 && x <= 24 {
			if float64(24-x)/18.0 >= mathAbs((float64(y)-16))/10.0 {
				return color.RGBA{0, 0, 0, 255}
			}
		}
		return color.RGBA{0, 0, 0, 0}
	})
}

func makePauseIcon() w32.HICON {
	return drawIcon(func(x, y int) color.RGBA {
		// ⏸ 两条竖线
		if ((x >= 9 && x <= 13) || (x >= 19 && x <= 23)) && y >= 6 && y <= 26 {
			return color.RGBA{0, 0, 0, 255}
		}
		return color.RGBA{0, 0, 0, 0}
	})
}

func makeNextIcon() w32.HICON {
	return drawIcon(func(x, y int) color.RGBA {
		// ⏭ ▶|
		a := x >= 8 && x <= 22 && y >= 8 && y <= 24 &&
			(float64(22-x))/14.0 >= mathAbs((float64(y)-16))/8.0
		b := x >= 24 && x <= 27 && y >= 6 && y <= 26
		if a || b {
			return color.RGBA{0, 0, 0, 255}
		}
		return color.RGBA{0, 0, 0, 0}
	})
}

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
// taskbarRunCh 把后续 COM 调用串行 dispatch 到专用 STA 线程
var taskbarRunCh = make(chan func(), 16)

func InitThumbbar(hwnd uintptr) {
	if thumbbarInited {
		return
	}
	thumbbarInited = true
	taskbarHWND = w32.HWND(hwnd)

	go func() {
		// 本线程以 STA(0x2) 模式初始化 COM 后，该 OS 线程的 COM 线程模式即被永久设定。
		// 必须 LockOSThread 且永不归还 Go 线程池——否则 oto(WASAPI, MTA) 的
		// goroutine 一旦调度到此线程，CoInitializeEx 会返回
		// "Cannot change thread mode after it is set"，导致无法播放。
		runtime.LockOSThread()

		var err error
		taskbar, err = newTaskbarList3()
		if err == nil && taskbar != nil {
			// 预先创建所有图标，长期持有
			iconPrev = makePrevIcon()
			iconPlay = makePlayIcon()
			iconPause = makePauseIcon()
			iconNext = makeNextIcon()
			if iconPrev != 0 && iconPlay != 0 && iconPause != 0 && iconNext != 0 {
				// 直接用 HIcon 字段，不走 ImageList（绕开 mask 丢失问题）
				buttons := [3]THUMBBUTTON{
					{DwMask: THB_ICON | THB_TOOLTIP | THB_FLAGS, IId: btnPrev, HIcon: iconPrev, SzTip: strToUTF16("上一首"), DwFlags: THBF_ENABLED},
					{DwMask: THB_ICON | THB_TOOLTIP | THB_FLAGS, IId: btnPlay, HIcon: iconPlay, SzTip: strToUTF16("播放"), DwFlags: THBF_ENABLED},
					{DwMask: THB_ICON | THB_TOOLTIP | THB_FLAGS, IId: btnNext, HIcon: iconNext, SzTip: strToUTF16("下一首"), DwFlags: THBF_ENABLED},
				}
				syscall.SyscallN(
					taskbar.vtbl.ThumbBarAddButtons,
					uintptr(unsafe.Pointer(taskbar)),
					uintptr(taskbarHWND),
					uintptr(3),
					uintptr(unsafe.Pointer(&buttons)),
				)
			}
		}

		cb := syscall.NewCallback(thumbbarWndProc)
		origWndProc = w32.SetWindowLongPtr(taskbarHWND, w32.GWLP_WNDPROC, cb)

		// 永久驻留该线程，串行处理后续 COM 调用；即使初始化失败也不退出（防 STA 线程污染线程池）
		for f := range taskbarRunCh {
			func() {
				defer func() { recover() }()
				f()
			}()
		}
	}()
}

// UpdateThumbbarPlayState 根据播放状态切换播放/暂停图标（dispatch 到专用 STA 线程）
func UpdateThumbbarPlayState(playing bool) {
	if !thumbbarInited || taskbar == nil {
		return
	}
	select {
	case taskbarRunCh <- func() { updateThumbbarPlayStateOnThread(playing) }:
	default: // 队列满则跳过，不阻塞音频线程
	}
}

func updateThumbbarPlayStateOnThread(playing bool) {
	if taskbar == nil {
		return
	}
	var hIcon w32.HICON = iconPlay
	var tip = "播放"
	if playing {
		hIcon = iconPause
		tip = "暂停"
	}
	btn := THUMBBUTTON{
		DwMask:  THB_ICON | THB_TOOLTIP | THB_FLAGS,
		IId:     btnPlay,
		HIcon:   hIcon,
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

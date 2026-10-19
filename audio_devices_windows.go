//go:build windows

package main

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	devOLE32 = windows.NewLazySystemDLL("ole32")

	procDevCoCreateInstance = devOLE32.NewProc("CoCreateInstance")
)

var (
	// CLSID_MMDeviceEnumerator {BCDE0395-E52F-467C-8E3D-C4579291692E}
	devCLSIDMMDeviceEnumerator = windows.GUID{0xbcde0395, 0xe52f, 0x467c, [...]byte{0x8e, 0x3d, 0xc4, 0x57, 0x92, 0x91, 0x69, 0x2e}}
	// IID_IMMDeviceEnumerator {A95664D2-9614-4F35-A746-DE8DB63617E6}
	devIIDIMMDeviceEnumerator = windows.GUID{0xa95664d2, 0x9614, 0x4f35, [...]byte{0xa7, 0x46, 0xde, 0x8d, 0xb6, 0x36, 0x17, 0xe6}}
	// PKEY_Device_FriendlyName fmtid {A45C254E-DF1C-4EFD-8020-67D146A850E0}, pid = 14
	devPKEYFriendlyName = windows.GUID{0xa45c254e, 0xdf1c, 0x4efd, [...]byte{0x80, 0x20, 0x67, 0xd1, 0x46, 0xa8, 0x50, 0xe0}}
)

type devPropertyKey struct {
	fmtid windows.GUID
	pid   uint32
}

// devPropVariant x64 下 PROPVARIANT 共 24 字节：vt@0，联合体指针@8，填充至 24
type devPropVariant struct {
	vt         uint16
	wReserved1 uint16
	wReserved2 uint16
	wReserved3 uint16
	pwszVal    *uint16
	_          [8]byte
}

const devVTLPWSTR = 31 // VT_LPWSTR

type devMMDevice struct {
	vtbl *struct {
		QueryInterface    uintptr
		AddRef            uintptr
		Release           uintptr
		Activate          uintptr
		OpenPropertyStore uintptr
		GetId             uintptr
		GetState          uintptr
	}
}

type devMMDeviceCollection struct {
	vtbl *struct {
		QueryInterface uintptr
		AddRef         uintptr
		Release        uintptr
		GetCount       uintptr
		Item           uintptr
	}
}

type devMMDeviceEnumerator struct {
	vtbl *struct {
		QueryInterface uintptr
		AddRef         uintptr
		Release        uintptr

		EnumAudioEndpoints                     uintptr
		GetDefaultAudioEndpoint                uintptr
		GetDevice                              uintptr
		RegisterEndpointNotificationCallback   uintptr
		UnregisterEndpointNotificationCallback uintptr
	}
}

type devPropertyStore struct {
	vtbl *struct {
		QueryInterface uintptr
		AddRef         uintptr
		Release        uintptr
		GetCount       uintptr
		GetAt          uintptr
		GetValue       uintptr
		SetValue       uintptr
		Commit         uintptr
	}
}

func (d *devMMDevice) release() {
	syscall.Syscall(d.vtbl.Release, 1, uintptr(unsafe.Pointer(d)), 0, 0)
}

// getID 取设备端点 ID 字符串（COM 分配，需 CoTaskMemFree）
func (d *devMMDevice) getID() (string, error) {
	var strID *uint16
	r, _, _ := syscall.Syscall(d.vtbl.GetId, 2, uintptr(unsafe.Pointer(d)), uintptr(unsafe.Pointer(&strID)), 0)
	if uint32(r) != uint32(windows.S_OK) {
		return "", fmt.Errorf("IMMDevice::GetId failed: HRESULT(0x%08x)", uint32(r))
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(strID))
	return windows.UTF16PtrToString(strID), nil
}

// friendlyName 读 PKEY_Device_FriendlyName（即 Windows 声音设置里显示的名称）
func (d *devMMDevice) friendlyName() string {
	var ps *devPropertyStore
	r, _, _ := syscall.Syscall(d.vtbl.OpenPropertyStore, 3, uintptr(unsafe.Pointer(d)), 0 /* STGM_READ */, uintptr(unsafe.Pointer(&ps)))
	if uint32(r) != uint32(windows.S_OK) || ps == nil {
		return ""
	}
	defer syscall.Syscall(ps.vtbl.Release, 1, uintptr(unsafe.Pointer(ps)), 0, 0)

	key := devPropertyKey{fmtid: devPKEYFriendlyName, pid: 14}
	var pv devPropVariant
	r, _, _ = syscall.Syscall(ps.vtbl.GetValue, 3, uintptr(unsafe.Pointer(ps)), uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(&pv)))
	if uint32(r) != uint32(windows.S_OK) {
		return ""
	}
	if pv.vt != devVTLPWSTR || pv.pwszVal == nil {
		return ""
	}
	// VT_LPWSTR 的 PropVariantClear 等价于对字符串指针 CoTaskMemFree
	defer windows.CoTaskMemFree(unsafe.Pointer(pv.pwszVal))
	return windows.UTF16PtrToString(pv.pwszVal)
}

// enumRenderDevices 枚举所有处于活动状态（DEVICE_STATE_ACTIVE）的音频渲染设备。
// COM 以 MTA 模式在当前线程初始化，配对 CoUninitialize，不影响其他 COM 使用方。
func enumRenderDevices() (devices []AudioDevice, err error) {
	// COM 调用环境异常时兜底，避免进程崩溃
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("枚举声卡设备异常: %v", r)
			devices = nil
		}
	}()

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// S_FALSE 表示 COM 已初始化（嵌套场景），也视为成功；即使返回 S_FALSE 也需配对 CoUninitialize
	if e := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); e != nil && !errors.Is(e, syscall.Errno(windows.S_FALSE)) {
		return nil, fmt.Errorf("CoInitializeEx failed: %w", e)
	}
	defer windows.CoUninitialize()

	var enumPtr unsafe.Pointer
	r, _, _ := procDevCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&devCLSIDMMDeviceEnumerator)), 0, 0x17, /* CLSCTX_ALL */
		uintptr(unsafe.Pointer(&devIIDIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&enumPtr)))
	if uint32(r) != uint32(windows.S_OK) || enumPtr == nil {
		return nil, fmt.Errorf("CoCreateInstance(MMDeviceEnumerator) failed: HRESULT(0x%08x)", uint32(r))
	}
	en := (*devMMDeviceEnumerator)(enumPtr)
	defer syscall.Syscall(en.vtbl.Release, 1, uintptr(unsafe.Pointer(en)), 0, 0)

	// 系统默认输出设备 ID（用于标记 IsDefault）
	defaultID := ""
	{
		var def *devMMDevice
		r, _, _ := syscall.Syscall6(en.vtbl.GetDefaultAudioEndpoint, 4,
			uintptr(unsafe.Pointer(en)), 0 /* eRender */, 0 /* eConsole */, uintptr(unsafe.Pointer(&def)), 0, 0)
		if uint32(r) == uint32(windows.S_OK) && def != nil {
			defaultID, _ = def.getID()
			def.release()
		}
	}

	var coll *devMMDeviceCollection
	r, _, _ = syscall.Syscall6(en.vtbl.EnumAudioEndpoints, 4,
		uintptr(unsafe.Pointer(en)), 0 /* eRender */, 1 /* DEVICE_STATE_ACTIVE */, uintptr(unsafe.Pointer(&coll)), 0, 0)
	if uint32(r) != uint32(windows.S_OK) || coll == nil {
		return nil, fmt.Errorf("EnumAudioEndpoints failed: HRESULT(0x%08x)", uint32(r))
	}
	defer syscall.Syscall(coll.vtbl.Release, 1, uintptr(unsafe.Pointer(coll)), 0, 0)

	var count uint32
	r, _, _ = syscall.Syscall(coll.vtbl.GetCount, 2, uintptr(unsafe.Pointer(coll)), uintptr(unsafe.Pointer(&count)), 0)
	if uint32(r) != uint32(windows.S_OK) {
		return nil, fmt.Errorf("IMMDeviceCollection::GetCount failed: HRESULT(0x%08x)", uint32(r))
	}

	devices = make([]AudioDevice, 0, count)
	for i := uint32(0); i < count; i++ {
		var dev *devMMDevice
		r, _, _ := syscall.Syscall(coll.vtbl.Item, 3, uintptr(unsafe.Pointer(coll)), uintptr(i), uintptr(unsafe.Pointer(&dev)))
		if uint32(r) != uint32(windows.S_OK) || dev == nil {
			continue
		}
		id, idErr := dev.getID()
		name := dev.friendlyName()
		dev.release()
		if idErr != nil || id == "" {
			continue
		}
		if name == "" {
			name = id
		}
		devices = append(devices, AudioDevice{ID: id, Name: name, IsDefault: id == defaultID})
	}
	return devices, nil
}

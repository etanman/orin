//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

// pickFolderDialog 弹现代风格的"选择文件夹"对话框（IFileOpenDialog + FOS_PICKFOLDERS，
// 与"打开文件"同款的系统文件管理器界面，支持地址栏/快速访问/搜索）。
// 返回用户选中的绝对路径；用户取消时返回空字符串且无错误。
func pickFolderDialog() (string, error) {
	var (
		modOle32             = syscall.NewLazyDLL("ole32.dll")
		procCoCreateInstance = modOle32.NewProc("CoCreateInstance")
		procCoTaskMemFree    = modOle32.NewProc("CoTaskMemFree")
		modUser32            = syscall.NewLazyDLL("user32.dll")
		procGetForegroundWnd = modUser32.NewProc("GetForegroundWindow")
	)

	// CLSID_FileOpenDialog / IID_IFileOpenDialog
	clsid := guid{0xDC1C5A9C, 0xE88A, 0x4DDE, [8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7}}
	iidOpen := guid{0xD57C7288, 0xD4AD, 0x4768, [8]byte{0xBE, 0x02, 0x9D, 0x96, 0x95, 0x32, 0xD9, 0x60}}

	var fd uintptr
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsid)),
		0,
		1, // CLSCTX_INPROC_SERVER
		uintptr(unsafe.Pointer(&iidOpen)),
		uintptr(unsafe.Pointer(&fd)),
	)
	if hr != 0 || fd == 0 {
		return "", comError(hr)
	}
	defer comRelease(fd)

	// SetOptions(FOS_PICKFOLDERS | FOS_FORCEFILESYSTEM)   —— IFileDialog 第 9 个虚方法
	const (
		fosPickFolders     = 0x20
		fosForceFilesystem = 0x40
	)
	comCall(fd, 9, fosPickFolders|fosForceFilesystem)

	// SetTitle —— 第 17 个虚方法
	title, _ := syscall.UTF16PtrFromString("选择文件夹")
	comCall(fd, 17, uintptr(unsafe.Pointer(title)))

	// Show —— IModalWindow 第 3 个虚方法
	hwnd, _, _ := procGetForegroundWnd.Call()
	hr = comCall(fd, 3, hwnd)
	const hrCancel = 0x800704C7 // HRESULT_FROM_WIN32(ERROR_CANCELLED)
	if hr == hrCancel {
		return "", nil // 用户取消
	}
	if hr != 0 {
		return "", comError(hr)
	}

	// GetResult —— IFileDialog 第 20 个虚方法，得到 IShellItem*
	var item uintptr
	hr = comCall(fd, 20, uintptr(unsafe.Pointer(&item)))
	if hr != 0 || item == 0 {
		return "", comError(hr)
	}
	defer comRelease(item)

	// IShellItem.GetDisplayName(SIGDN_FILESYSPATH, &psz) —— IShellItem 第 5 个虚方法
	const sigdnFileSysPath = 0x80058000
	var psz uintptr
	hr = comCall(item, 5, sigdnFileSysPath, uintptr(unsafe.Pointer(&psz)))
	if hr != 0 || psz == 0 {
		return "", comError(hr)
	}
	defer procCoTaskMemFree.Call(psz)

	return syscall.UTF16ToString((*[1 << 20]uint16)(unsafe.Pointer(psz))[:]), nil
}

// guid 对应 win32 GUID 二进制布局。
type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

// comCall 通过 vtable 索引调用 COM 接口方法，返回 HRESULT。
func comCall(obj uintptr, idx int, args ...uintptr) uintptr {
	// obj -> vtable指针 -> 第 idx 个方法指针（每项 8 字节，64 位）
	vtable := *(*uintptr)(unsafe.Pointer(obj))
	fn := *(*uintptr)(unsafe.Pointer(vtable + uintptr(idx)*8))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{obj}, args...)...)
	return r
}

// comRelease 调用 IUnknown::Release（vtable 第 2 个方法）。
func comRelease(obj uintptr) {
	comCall(obj, 2)
}

// comError 把 HRESULT 转成 error。
func comError(hr uintptr) error {
	// HRESULT 高位为负数（有符号 int32）
	return syscall.Errno(int32(hr) & 0xFFFF)
}

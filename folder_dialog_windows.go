//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

// 使用现代 IFileOpenDialog (COM) 弹出“选择文件夹”对话框（FOS_PICKFOLDERS），
// 用于批量导出 MP3 时一次性选定输出目录。

var (
	ole32                        = syscall.NewLazyDLL("ole32.dll")
	procCoCreateInstance         = ole32.NewProc("CoCreateInstance")
	procCoInitialize             = ole32.NewProc("CoInitializeEx")
	procCoUninitialize           = ole32.NewProc("CoUninitialize")
	procCoTaskMemFree            = ole32.NewProc("CoTaskMemFree")
)

// 接口布局：IUnknown: QI(0)/AddRef(1)/Release(2)；IFileDialog 继承 IModalWindow(Show=3)。
// 之后为 IFileDialog 自身方法，索引按 SDK 头文件排定。
const (
	vdIUnknown    = iota // 0 QueryInterface
	_                    // 1 AddRef
	_                    // 2 Release
	_                    // 3 IModalWindow::Show
	_                    // 4 SetFileTypes
	_                    // 5 SetFileTypeIndex
	_                    // 6 GetFileTypeIndex
	_                    // 7 Advise
	_                    // 8 Unadvise
	vdSetOptions          // 9
	_                     // 10 GetOptions
	_                     // 11 SetDefaultFolder
	_                     // 12 SetFolder
	_                     // 13 GetFolder
	_                     // 14 GetCurrentSelection
	_                     // 15 SetFileName
	_                     // 16 GetFileName
	vdSetTitle            // 17
	_                     // 18 SetOkButtonLabel
	_                     // 19 SetFileNameLabel
	vdGetResult           // 20 GetResult
)

// IShellItem vtable（IUnknown 后）：GetBindingContext(3)/GetParent(4)/GetDisplayName(5)…
const vdGetDisplayName = 5

const (
	fosPickFolders     = 0x00000020
	fosForceFileSystem = 0x00000040
	fosPathMustExist   = 0x00000800
	sigdnFilesyspath   = 0x80058000
)

type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

func guidFromString(s string) guid {
	var g guid
	p := 0
	parse := func(n int) uint32 {
		v := uint32(0)
		for i := 0; i < n; i++ {
			c := s[p]
			p++
			var d uint32
			switch {
			case c >= '0' && c <= '9':
				d = uint32(c - '0')
			case c >= 'A' && c <= 'F':
				d = uint32(c-'A') + 10
			case c >= 'a' && c <= 'f':
				d = uint32(c-'a') + 10
			}
			v = v<<4 | d
		}
		return v
	}
	g.Data1 = parse(8)
	p++ // '-'
	g.Data2 = uint16(parse(4))
	p++
	g.Data3 = uint16(parse(4))
	p++
	for i := 0; i < 2; i++ {
		g.Data4[i] = byte(parse(2))
	}
	p++
	for i := 2; i < 8; i++ {
		g.Data4[i] = byte(parse(2))
	}
	return g
}

var (
	clsidFileOpenDialog = guidFromString("{DC1C5A9C-E88A-4DDE-A5A1-60F82A20AEF7}")
	iidIFileOpenDialog  = guidFromString("{D57C7288-D4AD-4768-BE02-9D969532D960}")
)

// pickFolderDialog 弹“选择文件夹”对话框，返回选中的目录；用户取消返回空串且无错误。
func pickFolderDialog() (string, error) {
	procCoInitialize.Call(0, 0x0) // COINIT_APARTMENTTHREADED
	defer procCoUninitialize.Call()

	var pDlg unsafe.Pointer
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidFileOpenDialog)),
		0,
		0x01, // CLSCTX_INPROC_SERVER
		uintptr(unsafe.Pointer(&iidIFileOpenDialog)),
		uintptr(unsafe.Pointer(&pDlg)))
	if hr != 0 {
		return "", syscall.Errno(hr)
	}
	defer comRelease(pDlg)

	comCall(pDlg, vdSetOptions, 0, fosPickFolders|fosForceFileSystem|fosPathMustExist)
	title, _ := syscall.UTF16PtrFromString("选择 MP3 导出目录")
	comCall(pDlg, vdSetTitle, 0, uintptr(unsafe.Pointer(title)))

	// Show(3) —— 模态阻塞直至关闭
	hr, _, _ = comCall(pDlg, 3, 0, 0)
	if hr == 0x800704C7 { // HRESULT_FROM_WIN32(ERROR_CANCELLED)
		return "", nil
	}
	if hr != 0 {
		return "", syscall.Errno(hr)
	}

	// GetResult(20) → IShellItem
	var pItem unsafe.Pointer
	hr, _, _ = comCall(pDlg, vdGetResult, 0, uintptr(unsafe.Pointer(&pItem)))
	if hr != 0 {
		return "", syscall.Errno(hr)
	}
	if pItem == nil {
		return "", nil
	}
	defer comRelease(pItem)

	// IShellItem::GetDisplayName(SIGDN_FILESYSPATH)
	var pStr uintptr
	hr, _, _ = comCall(pItem, vdGetDisplayName, 0, uintptr(sigdnFilesyspath), uintptr(unsafe.Pointer(&pStr)))
	if hr != 0 {
		return "", syscall.Errno(hr)
	}
	if pStr == 0 {
		return "", nil
	}
	defer procCoTaskMemFree.Call(pStr)
	return syscall.UTF16ToString((*[1 << 20]uint16)(unsafe.Pointer(pStr))[:]), nil
}

// comVtbl 取接口第 index 个虚函数地址。
func comVtbl(obj unsafe.Pointer, index uintptr) uintptr {
	vt := *(*uintptr)(unsafe.Pointer(obj))
	return *(*uintptr)(unsafe.Pointer(vt + index*8))
}

func comCall(obj unsafe.Pointer, index uintptr, args ...uintptr) (uintptr, uintptr, error) {
	fn := comVtbl(obj, index)
	all := []uintptr{uintptr(unsafe.Pointer(obj))}
	all = append(all, args...)
	return syscall.SyscallN(fn, all...)
}

func comRelease(obj unsafe.Pointer) {
	if obj == nil {
		return
	}
	fn := comVtbl(obj, 2) // IUnknown::Release
	syscall.SyscallN(fn, uintptr(unsafe.Pointer(obj)))
}

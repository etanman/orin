//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

// pickFolderDialog 弹系统的"选择文件夹"对话框，返回用户选中的绝对路径。
// 用户取消时返回空字符串且无错误。基于 SHBrowseForFolderW（shell32.dll）。
func pickFolderDialog() (string, error) {
	var (
		shell32               = syscall.NewLazyDLL("shell32.dll")
		procSHGetPathFromID   = shell32.NewProc("SHGetPathFromIDListW")
		ole32                 = syscall.NewLazyDLL("ole32.dll")
		procCoTaskMemFree     = ole32.NewProc("CoTaskMemFree")
		user32                = syscall.NewLazyDLL("user32.dll")
		procGetForegroundWnd  = user32.NewProc("GetForegroundWindow")
	)
	procSHBrowseForFolder := shell32.NewProc("SHBrowseForFolderW")

	type browseInfo struct {
		hwndOwner   uintptr
		pidlRoot    uintptr
		pszDisplay  *uint16
		lpszTitle   *uint16
		ulFlags     uint32
		lpfn        uintptr
		lParam      uintptr
		iImage      int32
	}

	title, _ := syscall.UTF16PtrFromString("选择文件夹")
	display := make([]uint16, 260)
	hwnd, _, _ := procGetForegroundWnd.Call()

	bi := browseInfo{
		hwndOwner:  hwnd,
		pszDisplay: &display[0],
		lpszTitle:  title,
		// BIF_RETURNONLYFSDIRS=0x1 | BIF_NEWDIALOGSTYLE=0x40
		ulFlags: 0x1 | 0x40,
	}

	r, _, _ := procSHBrowseForFolder.Call(uintptr(unsafe.Pointer(&bi)))
	if r == 0 {
		return "", nil // 用户取消
	}
	pidl := r

	path := make([]uint16, 260)
	ok, _, _ := procSHGetPathFromID.Call(pidl, uintptr(unsafe.Pointer(&path[0])))
	// 释放 shell 分配的 pidl 内存
	procCoTaskMemFree.Call(pidl)

	if ok == 0 {
		return "", nil
	}
	return syscall.UTF16ToString(path), nil
}

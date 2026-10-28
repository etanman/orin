//go:build windows

package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

// openFolderAndSelect 用 shell32 的 SHOpenFolderAndSelectItems 在资源管理器中定位文件。
var (
	procSHParseDisplayName        = syscall.NewLazyDLL("shell32.dll").NewProc("SHParseDisplayName")
	procSHOpenFolderAndSelectItem = syscall.NewLazyDLL("shell32.dll").NewProc("SHOpenFolderAndSelectItems")
	procILFreeIDList              = syscall.NewLazyDLL("shell32.dll").NewProc("ILFreeIDList")
)

func openFolderAndSelect(path string) error {
	p16, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	var pidl uintptr
	r, _, _ := procSHParseDisplayName.Call(
		uintptr(unsafe.Pointer(p16)), 0, uintptr(unsafe.Pointer(&pidl)), 0, 0)
	if r != 0 || pidl == 0 {
		return fmt.Errorf("SHParseDisplayName failed: 0x%08x", r)
	}
	defer procILFreeIDList.Call(pidl)
	r, _, _ = procSHOpenFolderAndSelectItem.Call(pidl, 0, 0, 0)
	if r != 0 {
		return fmt.Errorf("SHOpenFolderAndSelectItems failed: 0x%08x", r)
	}
	return nil
}

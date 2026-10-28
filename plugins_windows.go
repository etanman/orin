//go:build windows

package main

// plugins 目录的 DLL 注册与加载辅助。
// 封装的 FFmpeg / lame 动态库放在可执行文件同目录的 plugins\ 子目录下。
// 通过 AddDllDirectory 把该目录加入进程级 DLL 搜索路径，再以纯文件名
// LoadLibraryExW(flags=0) 加载——这样按标准搜索顺序能正确解析库之间的
// 交叉依赖（api-ms-win-crt-*.dll、libwinpthread-1.dll），避免直接传绝对
// 路径时 ALTERED_SEARCH_PATH 导致依赖解析失败的问题。

import (
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

var kernel32DLL = syscall.NewLazyDLL("kernel32.dll")

const (
	loadLibrarySearchDefaultDirs = 0x00001000
	loadLibrarySearchUserDirs    = 0x00000400
)

// setupPluginDir 在程序启动早期调用：把 exe 同目录的 plugins\ 目录加入全局
// DLL 搜索路径，使纯文件名加载能命中其中的 FFmpeg / lame 动态库及交叉依赖。
func setupPluginDir() {
	procSetDefaultDllDirs := kernel32DLL.NewProc("SetDefaultDllDirectories")
	procAddDllDirectory := kernel32DLL.NewProc("AddDllDirectory")
	exe, err := os.Executable()
	if err != nil {
		return
	}
	dir := filepath.Join(filepath.Dir(exe), "plugins")
	procSetDefaultDllDirs.Call(loadLibrarySearchDefaultDirs | loadLibrarySearchUserDirs)
	pu, _ := syscall.UTF16PtrFromString(dir)
	procAddDllDirectory.Call(uintptr(unsafe.Pointer(pu)))
}

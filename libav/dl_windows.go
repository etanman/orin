//go:build windows

package libav

// Windows 动态库加载：LoadLibraryExW + FindProc，行为与改造前完全一致。
// ensurePluginDir 把 exe 同目录的 plugins\ 注册进全局 DLL 搜索路径。

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"
)

var (
	kernel32DLL           = syscall.NewLazyDLL("kernel32.dll")
	loadLibraryExW        = kernel32DLL.NewProc("LoadLibraryExW")
	procSetDefaultDllDirs = kernel32DLL.NewProc("SetDefaultDllDirectories")
	procAddDllDirectory   = kernel32DLL.NewProc("AddDllDirectory")
	winPluginDirOnce      sync.Once
)

// LoadLibs 从候选名列表中加载第一个可用的动态库（标准搜索路径，含 plugins\）。
func LoadLibs(names ...string) (*Handle, error) {
	ensurePluginDir()
	var lastErr error
	for _, n := range names {
		h, err := loadLibraryEx(n)
		if err == nil {
			return &Handle{h: uintptr(h)}, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// Sym 解析符号；找不到返回 nil（不视为致命错误）。
func (h *Handle) Sym(name string) *Fn {
	if h == nil || h.h == 0 {
		return nil
	}
	p, err := syscall.GetProcAddress(syscall.Handle(h.h), name)
	if err != nil {
		return nil
	}
	return &Fn{p: uintptr(p)}
}

// Call 调用函数。原 syscall.Proc.Call 等价。
// syscall.SyscallN 返回 err 为 Errno，转换为 error 与其它平台签名一致。
func (f *Fn) Call(args ...uintptr) (r1, r2 uintptr, lastErr error) {
	if f == nil || f.p == 0 {
		return 0, 0, errors.New("libav: call on nil function")
	}
	r1, r2, e := syscall.SyscallN(f.p, args...)
	if e != 0 {
		lastErr = e
	}
	return r1, r2, lastErr
}

func loadLibraryEx(name string) (syscall.Handle, error) {
	p, _ := syscall.UTF16PtrFromString(name)
	h, _, e := loadLibraryExW.Call(uintptr(unsafe.Pointer(p)), 0, 0)
	if h == 0 {
		return 0, e
	}
	return syscall.Handle(h), nil
}

// ensurePluginDir 把 exe 同目录的 plugins\ 加入全局 DLL 搜索路径（只执行一次）。
func ensurePluginDir() {
	winPluginDirOnce.Do(func() {
		exe, err := os.Executable()
		if err != nil {
			return
		}
		dir := filepath.Join(filepath.Dir(exe), "plugins")
		procSetDefaultDllDirs.Call(loadLibrarySearchDefaultDirs | loadLibrarySearchUserDirs)
		pu, _ := syscall.UTF16PtrFromString(dir)
		procAddDllDirectory.Call(uintptr(unsafe.Pointer(pu)))
	})
}

const (
	loadLibrarySearchDefaultDirs = 0x00001000
	loadLibrarySearchUserDirs    = 0x00000400
)

// FFmpeg 各库的候选文件名（Windows: .dll）。按 ABI 新到旧排列。
func codecNames() []string {
	return []string{"avcodec-63.dll", "libavcodec-63.dll", "libavcodec-61.dll", "avcodec.dll"}
}
func formatNames() []string {
	return []string{"avformat-63.dll", "libavformat-63.dll", "libavformat-61.dll", "avformat.dll"}
}
func utilNames() []string {
	return []string{"avutil-61.dll", "libavutil-61.dll", "libavutil-59.dll", "avutil.dll"}
}
func resampleNames() []string {
	return []string{"swresample-7.dll", "libswresample-7.dll", "libswresample-5.dll", "swresample.dll"}
}
func filterNames() []string {
	return []string{"avfilter-12.dll", "libavfilter-12.dll", "avfilter-11.dll", "avfilter-10.dll", "avfilter-9.dll", "avfilter.dll"}
}
func LameNames() []string {
	return []string{"lame_enc.dll"}
}

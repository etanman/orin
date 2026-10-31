package libav

import (
	"os"
	"path/filepath"
)

// 跨平台动态库抽象层。
//
// decoder.go / fxgraph.go / lame.go 等共享逻辑只调用 *Fn 的 Call(...) 方法，
// 不关心背后的加载机制。加载与符号解析在 *_windows.go / *_linux.go 中分别实现：
//   - Windows：syscall.LoadLibraryExW + FindProc（保留原有行为）
//   - Linux：  purego.Dlopen + purego.Dlsym + purego.SyscallN（硬链接系统 lib）。
//
// 这样 decoder/fxgraph（无 build tag 的共享文件）无需任何平台分支。

// Handle 表示一个已加载的动态库。nil/零值表示未加载成功。
type Handle struct {
	h uintptr
}

// Fn 表示动态库中的一个导出函数。nil/零值表示不可用。
type Fn struct {
	p uintptr
}

// PluginDir 指向与可执行文件同目录的 plugins\ 目录（各平台启动代码设置）。
// Windows 通过 AddDllDirectory 注册无需该值；Linux 用它拼绝对路径 dlopen。
var PluginDir string

// resolvePluginDir 兜底解析插件目录：若 PluginDir 尚未设置，用 os.Executable()
// 计算 exe 同目录的 plugins。这样即使懒加载早于启动代码（setupPluginDir）触发，
// loadLibs 也能正确找到离线插件目录。仅当 PluginDir 为空时才尝试。
func resolvePluginDir() {
	if PluginDir != "" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	base := filepath.Dir(exe)
	// Linux：exe 同目录 plugins/；macOS .app：Contents/Frameworks/
	for _, sub := range []string{"plugins", "../Frameworks"} {
		dir := filepath.Clean(filepath.Join(base, sub))
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			PluginDir = dir
			return
		}
	}
}

// Enabled 报告句柄是否有效。
func (h *Handle) Enabled() bool { return h != nil && h.h != 0 }

// FnP 返回底层函数地址（诊断用）。
func (f *Fn) Ptr() uintptr {
	if f == nil {
		return 0
	}
	return f.p
}

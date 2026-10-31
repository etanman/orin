//go:build darwin

package libav

// macOS 动态库加载：purego.Dlopen + purego.Dlsym + purego.SyscallN。
// purego v0.11.0 通过 dlfcn_darwin.go（cgo_import_dynamic 链接 /usr/lib/libSystem.B.dylib）
// 提供与 Linux 一致的 Dlopen/Dlsym/SyscallN 接口，Apple 各架构调用约定统一，
// 因此本文件可沿用 dl_linux.go 同构实现，仅候选文件名换成 macOS 的 .dylib。
//
// 优先从 PluginDir（exe 同目录的 plugins\，.app 内为 Contents/plugins）用绝对路径
// 加载，失败则回退到裸名（依赖 DYLD_LIBRARY_PATH / /usr/local/lib 等系统搜索路径）。

import (
	"errors"
	"path/filepath"

	"github.com/ebitengine/purego"
)

// LoadLibs 从候选名列表中加载第一个可用的动态库。
func LoadLibs(names ...string) (*Handle, error) {
	var lastErr error
	for _, n := range names {
		h, err := tryOpen(n)
		if err == nil {
			return &Handle{h: h}, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func tryOpen(name string) (uintptr, error) {
	if PluginDir != "" {
		abs := filepath.Join(PluginDir, name)
		h, err := purego.Dlopen(abs, purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err == nil {
			return h, nil
		}
		// 绝对路径失败则回退到裸名（依赖 DYLD_LIBRARY_PATH / 系统库搜索路径）
		if eh, e := purego.Dlopen(name, purego.RTLD_NOW|purego.RTLD_GLOBAL); e == nil {
			return eh, nil
		} else {
			return 0, e
		}
	}
	h, err := purego.Dlopen(name, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return 0, err
	}
	return h, nil
}

// Sym 解析符号；找不到返回 nil（不视为致命错误）。
func (h *Handle) Sym(name string) *Fn {
	if h == nil || h.h == 0 {
		return nil
	}
	p, err := purego.Dlsym(h.h, name)
	if err != nil {
		return nil
	}
	return &Fn{p: p}
}

// Call 调用函数（Apple 各架构调用约定统一，由 purego 处理）。
func (f *Fn) Call(args ...uintptr) (r1, r2 uintptr, lastErr error) {
	if f == nil || f.p == 0 {
		return 0, 0, errors.New("libav: call on nil function")
	}
	r1, r2, _ = purego.SyscallN(f.p, args...)
	return r1, r2, nil
}

// FFmpeg 各库的候选文件名（macOS: .dylib）。按 ABI 新到旧排列。
// 与 build-ffmpeg-linux.sh（FFmpeg 9.0）对齐，与 Linux/Windows 版一致：
// avcodec=63 avformat=63 avutil=61 swresample=7 avfilter=12。
// 其余为老版本回退与裸名回退。
func codecNames() []string {
	return []string{"libavcodec.63.dylib", "libavcodec.62.dylib", "libavcodec.61.dylib", "libavcodec.dylib"}
}
func formatNames() []string {
	return []string{"libavformat.63.dylib", "libavformat.62.dylib", "libavformat.61.dylib", "libavformat.dylib"}
}
func utilNames() []string {
	return []string{"libavutil.61.dylib", "libavutil.60.dylib", "libavutil.59.dylib", "libavutil.dylib"}
}
func resampleNames() []string {
	return []string{"libswresample.7.dylib", "libswresample.6.dylib", "libswresample.5.dylib", "libswresample.dylib"}
}
func filterNames() []string {
	return []string{"libavfilter.12.dylib", "libavfilter.11.dylib", "libavfilter.10.dylib", "libavfilter.9.dylib", "libavfilter.dylib"}
}
func LameNames() []string {
	return []string{"libmp3lame.0.dylib", "libmp3lame.dylib"}
}

//go:build linux

package libav

// Linux 动态库加载：purego.Dlopen + purego.Dlsym + purego.SyscallN。
// 优先从 PluginDir（exe 同目录的 plugins\）用绝对路径加载，失败则回退到
// 裸名（依赖 LD_LIBRARY_PATH / 系统库搜索路径）。

import (
	"errors"
	"fmt"
	"os"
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
		// 记录绝对路径失败原因，便于诊断（尤其缺依赖库或文件缺失时）
		eh, e := purego.Dlopen(name, purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if e == nil {
			fmt.Fprintf(os.Stderr, "[libav] %q (abs) failed: %v; fell back to bare %q\n", abs, err, name)
			return eh, nil
		}
		fmt.Fprintf(os.Stderr, "[libav] %q failed: %v; bare %q failed: %v\n", abs, err, name, e)
		return 0, e
	}
	h, err := purego.Dlopen(name, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[libav] bare %q failed: %v\n", name, err)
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

// Call 调用函数（amd64 SysV 调用约定，由 purego 处理）。
func (f *Fn) Call(args ...uintptr) (r1, r2 uintptr, lastErr error) {
	if f == nil || f.p == 0 {
		return 0, 0, errors.New("libav: call on nil function")
	}
	r1, r2, _ = purego.SyscallN(f.p, args...)
	return r1, r2, nil
}

// FFmpeg 各库的候选文件名（Linux: .so）。按 ABI 新到旧排列。
// 与 build-ffmpeg.sh（FFmpeg 9.0）对齐，与 Windows 版一致：
// avcodec=63 avformat=63 avutil=61 swresample=7 avfilter=12。
// 其余为老版本回退与裸名回退。
func codecNames() []string {
	return []string{"libavcodec.so.63", "libavcodec.so.62", "libavcodec.so.61", "libavcodec.so"}
}
func formatNames() []string {
	return []string{"libavformat.so.63", "libavformat.so.62", "libavformat.so.61", "libavformat.so"}
}
func utilNames() []string {
	return []string{"libavutil.so.61", "libavutil.so.60", "libavutil.so.59", "libavutil.so"}
}
func resampleNames() []string {
	return []string{"libswresample.so.7", "libswresample.so.6", "libswresample.so.5", "libswresample.so"}
}
func filterNames() []string {
	return []string{"libavfilter.so.12", "libavfilter.so.11", "libavfilter.so.10", "libavfilter.so.9", "libavfilter.so"}
}
func LameNames() []string {
	return []string{"libmp3lame.so.0", "libmp3lame.so"}
}

//go:build !windows

package main

import (
	"os"
	"path/filepath"

	"orin-player/libav"
)

// setupPluginDir 在程序启动早期调用：把动态库所在目录记录到 libav.PluginDir，
// 供 dlopen 按绝对路径加载其中的 FFmpeg / lame 动态库。
// Linux 下是 exe 同目录的 plugins/（.so）；macOS .app 内动态库在
// Contents/Frameworks/（.dylib），与可执行文件（Contents/MacOS/orin）不同目录，
// 因此这里两种候选都要探测。
func setupPluginDir() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	base := filepath.Dir(exe)
	for _, sub := range []string{"plugins", "../Frameworks"} {
		dir := filepath.Clean(filepath.Join(base, sub))
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			libav.PluginDir = dir
			return
		}
	}
}

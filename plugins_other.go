//go:build !windows

package main

import (
	"fmt"
	"os"
	"path/filepath"

	"orin-player/libav"
)

// setupPluginDir 在程序启动早期调用：把 exe 同目录的 plugins 目录记录到
// libav.PluginDir，供 Linux 端 dlopen 按绝对路径加载其中的 FFmpeg / lame
// 动态库（.so）。Windows 端改用 AddDllDirectory 注册到系统 DLL 搜索路径。
func setupPluginDir() {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "[main] os.Executable failed: %v\n", err)
		return
	}
	dir := filepath.Join(filepath.Dir(exe), "plugins")
	if st, err := os.Stat(dir); err == nil && st.IsDir() {
		libav.PluginDir = dir
		fmt.Fprintf(os.Stderr, "[main] PluginDir set to %q\n", libav.PluginDir)
	} else {
		fmt.Fprintf(os.Stderr, "[main] stat plugins %q failed: %v (exe=%q)\n", dir, err, exe)
	}
}

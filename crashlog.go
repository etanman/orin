package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"
)

// installCrashOutput 把 Go 运行时的崩溃输出（任意 goroutine 的未捕获 panic、
// fatal error、非法内存访问等）追加写入崩溃日志。Finder 启动的 App 没有终端，
// stderr 会被系统丢弃，此前"闪退"因此完全不留痕迹；goSafe 只覆盖自己启动的
// 协程，oto 声卡线程、Wails 调用线程里的 panic 都会直接终止进程。
func installCrashOutput() {
	f, err := os.OpenFile(crashLogPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return
	}
	if err := debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
		_ = f.Close()
		return
	}
	// SetCrashOutput 内部已复制文件描述符，此处可安全关闭。
	_ = f.Close()
}

// crashLogPath 返回崩溃日志文件路径（与 exe 同目录）。
func crashLogPath() string {
	exe, err := os.Executable()
	if err != nil {
		return "orin-crash.log"
	}
	return filepath.Join(filepath.Dir(exe), "orin-crash.log")
}

// writeCrashLog 把 panic 值与完整堆栈追加写入崩溃日志。
func writeCrashLog(r any) {
	stamp := time.Now().Format("2006-01-02 15:04:05")
	stack := debug.Stack()
	line := fmt.Sprintf("===== %s PANIC =====\n%v\n%s\n\n", stamp, r, stack)
	f, err := os.OpenFile(crashLogPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	f.WriteString(line)
}

// appendLog 把普通错误/事件追加到同一份日志，便于排查"无法播放"等间歇性问题。
func appendLog(format string, args ...any) {
	stamp := time.Now().Format("2006-01-02 15:04:05")
	line := fmt.Sprintf("[%s] %s\n", stamp, fmt.Sprintf(format, args...))
	f, err := os.OpenFile(crashLogPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	f.WriteString(line)
}

// recoverPanic 用于 defer，捕获 panic 并写入崩溃日志（主 goroutine 用）。
func recoverPanic() {
	if r := recover(); r != nil {
		writeCrashLog(r)
		// 崩溃日志已落盘，重新 panic 让进程正常退出（避免带病运行）
		panic(r)
	}
}

// goSafe 启动一个带 panic 恢复的 goroutine，崩溃时写入日志而非直接炸进程。
func goSafe(fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				writeCrashLog(r)
			}
		}()
		fn()
	}()
}

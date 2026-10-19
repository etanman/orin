package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"
)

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

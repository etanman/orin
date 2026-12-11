//go:build darwin

package main

import (
	"os/exec"
	"strings"
)

// pickFolderDialog 在 macOS 下用 osascript 调系统"选择文件夹"面板，返回用户选中的绝对路径。
// 用户取消（osascript 退出码 1）时返回空串且无错误。
func pickFolderDialog() (string, error) {
	out, err := exec.Command("osascript", "-e",
		`POSIX path of (choose folder with prompt "选择文件夹")`).Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

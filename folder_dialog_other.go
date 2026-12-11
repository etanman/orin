//go:build !windows && !darwin

package main

import (
	"os/exec"
	"strings"
)

// pickFolderDialog 在 Linux 下用 zenity 弹"选择文件夹"对话框，返回用户选中的绝对路径。
// 用户取消或无 zenity 时返回空串且无错误。
func pickFolderDialog() (string, error) {
	if _, err := exec.LookPath("zenity"); err != nil {
		return "", nil
	}
	out, err := exec.Command("zenity", "--file-selection",
		"--directory", "--title=选择文件夹").Output()
	if err != nil {
		// 用户取消（exit code 1），返回空串无错误
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

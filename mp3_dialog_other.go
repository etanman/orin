//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// saveMP3Dialog 在 Linux 下用 zenity 弹"另存为"对话框确定保存路径。
// 与 Windows 版语义一致：返回完整保存路径（含 .mp3），用户取消返回空串且无错误。
// 未安装 zenity 时回退到 ~/Downloads/<defName>.mp3，保证导出功能可用。
func saveMP3Dialog(defName string) (string, error) {
	defName = sanitizeFileName(defName)
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	defaultPath := filepath.Join(filepath.Dir(exe), defName+".mp3")
	if _, err := exec.LookPath("zenity"); err == nil {
		out, err := exec.Command("zenity", "--file-selection",
			"--save", "--confirm-overwrite",
			"--title=导出 MP3",
			"--filename="+defaultPath).Output()
		if err != nil {
			// 用户取消（exit code 1），返回空串无错误
			if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
				return "", nil
			}
			return "", err
		}
		path := strings.TrimSpace(string(out))
		if path != "" {
			return ensureMP3Ext(path), nil
		}
		return "", nil
	}
	// 无 zenity：采用用户主目录 Downloads 作为默认目录
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, "Downloads")
	if home == "" {
		dir = filepath.Dir(defaultPath)
	}
	return filepath.Join(dir, defName+".mp3"), nil
}

// sanitizeFileName 去掉 Windows 不允许的文件名字符，保证生成的文件名可写。
func sanitizeFileName(s string) string {
	replacer := strings.NewReplacer(
		"\\", "_", "/", "_", ":", "_", "*", "_", "?", "_",
		"\"", "_", "<", "_", ">", "_", "|", "_")
	return strings.TrimSpace(replacer.Replace(s))
}

// ensureMP3Ext 确保路径以 .mp3 结尾（不区分大小写兜底，避免用户误输入其它扩展名）。
func ensureMP3Ext(p string) string {
	if !strings.EqualFold(filepath.Ext(p), ".mp3") {
		return p + ".mp3"
	}
	return p
}

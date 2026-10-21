//go:build windows

package main

import (
	"fmt"
	"strings"
	"syscall"
	"unsafe"
)

// GetSaveFileNameW 弹系统"另存为"对话框，返回用户选中的完整路径。
// 用户取消时返回空字符串且无错误。defName 为建议文件名（可含中文）。
var (
	comdlg32            = syscall.NewLazyDLL("comdlg32.dll")
	procGetSaveFileName = comdlg32.NewProc("GetSaveFileNameW")
	procCommDlgError    = comdlg32.NewProc("CommDlgExtendedError")
)

type openFileNameW struct {
	lStructSize       uint32
	hwndOwner         uintptr
	hInstance         uintptr
	lpstrFilter       *uint16
	lpstrCustomFilter *uint16
	nMaxCustFilter    uint32
	nFilterIndex      uint32
	lpstrFile         *uint16
	nMaxFile          uint32
	lpstrFileTitle    *uint16
	nMaxFileTitle     uint32
	lpstrInitialDir   *uint16
	lpstrTitle        *uint16
	flags             uint32
	nFileOffset       uint16
	nFileExtension    uint16
	lpstrDefExt       *uint16
	lCustData         uintptr
	lpfnHook          uintptr
	lpTemplateName    *uint16
	pvReserved        uintptr
	dwReserved        uint32
	flagsEx           uint32
}

const (
	ofnOverwritePrompt = 0x00000002
	ofnNoChangeDir     = 0x00000008
	ofnPathMustExist   = 0x00000800
)

// saveMP3Dialog 弹出保存对话框，默认文件名 defName，限定 .mp3 扩展。
func saveMP3Dialog(defName string) (string, error) {
	if defName == "" {
		defName = "output"
	}
	defName = strings.TrimSuffix(defName, ".mp3")
	// 曲目标题可能含 Windows 文件名非法字符，替换为全角等效字符避免 FNERR_INVALIDFILENAME
	rep := strings.NewReplacer("\\", "＼", "/", "／", ":", "：", "*", "＊",
		"?", "？", "\"", "＂", "<", "＜", ">", "＞", "|", "｜")
	defName = rep.Replace(defName)

	// 过滤器需要内嵌 NUL 分隔（显示名\0模式\0结尾\0），但 Go 的 UTF16FromString/
	// UTF16PtrFromString 遇内嵌 NUL 直接报 EINVAL，必须手动逐段转 UTF16 再拼接。
	filter := append(syscall.StringToUTF16("MP3 音频 (*.mp3)"), uint16(0))
	filter = append(filter, syscall.StringToUTF16("*.mp3")...)
	filter = append(filter, uint16(0))

	title, err := syscall.UTF16PtrFromString("导出 MP3")
	if err != nil {
		return "", err
	}
	defExt, err := syscall.UTF16PtrFromString("mp3")
	if err != nil {
		return "", err
	}

	buf := make([]uint16, 1024)
	copy(buf, syscall.StringToUTF16(defName+".mp3"))

	ofn := openFileNameW{
		lStructSize:  uint32(unsafe.Sizeof(openFileNameW{})),
		lpstrFilter:  &filter[0],
		nFilterIndex: 1,
		lpstrFile:    &buf[0],
		nMaxFile:     uint32(len(buf)),
		lpstrTitle:   title,
		lpstrDefExt:  defExt,
		flags:        ofnOverwritePrompt | ofnNoChangeDir | ofnPathMustExist,
	}
	r, _, _ := procGetSaveFileName.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		ec, _, _ := procCommDlgError.Call()
		appendLog("saveMP3Dialog: GetSaveFileNameW=0, CommDlgExtendedError=0x%x", uint32(ec))
		if ec == 0 {
			return "", nil // 用户真正取消
		}
		return "", fmt.Errorf("保存对话框失败 (0x%x)", uint32(ec))
	}
	return syscall.UTF16ToString(buf), nil
}

//go:build !windows

package main

import "errors"

// openFolderAndSelect 非 Windows 平台不提供资源管理器定位（Linux 走 xdg-open
// 打开所在目录，不定位到文件），故为供共享的 RevealInExplorer 引用而保留空实现。
func openFolderAndSelect(_ string) error {
	return errors.New("openFolderAndSelect 仅支持 Windows")
}

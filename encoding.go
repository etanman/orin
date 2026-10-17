package main

import (
	"bytes"
	"os"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// decodeTextBytes 自动把字节序列转为 UTF-8 字符串。
//
// 判定顺序（纯 Go 实现，Windows / Linux / macOS 行为一致）：
//  1. 若带 UTF-8 BOM（EF BB BF）→ 按 UTF-8，去掉 BOM；
//  2. 若整体是合法 UTF-8 → 直接按 UTF-8；
//  3. 否则回退为 GB18030 解码（GB18030 是 GB2312/GBK 的超集，能覆盖
//     中文字符，且不会因非法字节而报错），从而保证读取 GB2312 编码的
//     CUE / LRC 文件时中文不乱码。
func decodeTextBytes(b []byte) string {
	b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
	if utf8.Valid(b) {
		return string(b)
	}
	// 回退：按 GB18030 解码。
	dec := simplifiedchinese.GB18030.NewDecoder()
	if out, err := dec.Bytes(b); err == nil {
		return string(out)
	}
	return string(b)
}

// decodeTextFile 读取文件并自动识别编码返回 UTF-8 字符串。
func decodeTextFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return decodeTextBytes(b), nil
}

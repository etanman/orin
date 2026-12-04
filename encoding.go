package main

import (
	"bytes"
	"os"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
)

// cueLrcEncodings 是用户可手动指定的 CUE/LRC 编码 -> x/text 解码器。
// 键名即设置项 CueLrcEncoding 的取值（"auto" 不在此表，走 decodeTextBytes 的自动逻辑）。
var cueLrcEncodings = map[string]encoding.Encoding{
	"GB18030":     simplifiedchinese.GB18030,
	"Big5":        traditionalchinese.Big5,
	"Shift_JIS":   japanese.ShiftJIS,
	"EUC-KR":      korean.EUCKR,
	"Windows-1251": charmap.Windows1251,
	"Windows-1252": charmap.Windows1252,
}

// decodeTextBytes 把字节序列转为 UTF-8 字符串。
//
// forced 为设置项 CueLrcEncoding："" 或 "auto" 表示自动识别；否则强制使用该编码。
// 判定顺序：
//  1. 若带 UTF-8 BOM（EF BB BF）→ 按 UTF-8，去掉 BOM；
//  2. 若整体是合法 UTF-8 → 直接按 UTF-8（优先，保证任意设置下 UTF-8 文件都能识别）；
//  3. 自动模式：回退用 GB18030 解码（覆盖简体中文旧版 EAC 生成的 ANSI CUE/LRC）；
//     手动模式：回退用指定的编码解码。
func decodeTextBytes(b []byte, forced string) string {
	b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
	if utf8.Valid(b) {
		return string(b)
	}

	enc := cueLrcEncodings[forced]
	if enc == nil {
		enc = simplifiedchinese.GB18030 // auto / 未知值兜底为中文
	}
	if out, err := enc.NewDecoder().Bytes(b); err == nil {
		return string(out)
	}
	return string(b)
}

// decodeTextFile 读取文件并自动识别编码返回 UTF-8 字符串。
func decodeTextFile(path, forced string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return decodeTextBytes(b, forced), nil
}

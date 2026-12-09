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
	"golang.org/x/text/transform"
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

// fixID3Gbk 修复 ID3 enc=0x00 (ISO-8859-1) 标签被逐字节展开成合法 UTF-8 的中文乱码。
//
// dhowden/tag 按 Latin-1 解码时会先把每个原始字节转成对应 U+00xx 的 UTF-8（如 0xCA
// → "Ê"，字节 C3 8A）。若标签实际用 GBK 写入中文，m.Title() 返回的就是一串"合法但
// 混乱"的 UTF-8，utf8.ValidString 判定为真，普通 GBK 兜底不会触发。这里把 U+0000~
// U+00FF 的每个 rune 还原成单字节，得到原始标签字节，再对非 UTF-8 的做 GBK→UTF-8。
// 纯 ASCII 或含真实多字节字符（正常 UTF-8 标签）的字符串原样返回，不会误伤。
func fixID3Gbk(s string) string {
	if s == "" {
		return s
	}
	var b []byte
	hasHi := false
	for _, r := range s {
		if r > 0xFF {
			return s // 含真实多字节字符，已是正常 UTF-8
		}
		b = append(b, byte(r))
		if r > 0x7F {
			hasHi = true
		}
	}
	if !hasHi {
		return s // 纯 ASCII，正常
	}
	if utf8.Valid(b) {
		return s // 还原字节仍是合法 UTF-8（如本来标 UTF-8 却被当 Latin-1），原样
	}
	if dec, _, err := transform.String(simplifiedchinese.GBK.NewDecoder(), string(b)); err == nil && utf8.ValidString(dec) {
		return dec
	}
	return s
}

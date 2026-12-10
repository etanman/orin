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

// fixTagEncoding 修复音频标签（ID3 等）被逐字节展开成"合法但混乱" UTF-8 的非 UTF-8 文本。
//
// dhowden/tag 对 enc=0x00 (ISO-8859-1) 标签按 Latin-1 解码，把每个原始字节转成对应
// U+00xx 的 UTF-8（如 0xCA → "Ê"，字节 C3 8A），于是以 GBK/Big5/Shift_JIS 等编码写入
// 的标签就变成一串合法却混乱的 UTF-8，utf8.ValidString 判定为真、普通 GBK 兜底不触发。
// 这里先把 U+0000~U+00FF 的每个 rune 还原成单字节得到原始标签字节，再交给
// decodeTextBytes 统一处理：UTF-8 优先，失败则按 forced 指定的编码（auto 时回退
// GB18030）解码。纯 ASCII 或含真实多字节字符（正常 UTF-8 标签）的字符串原样返回。
//
// auto 下用"非 ASCII 字节占比"区分 Latin-1 与中文：海外标签（如 iTunes 的硬空格
// 0xA0=U+00A0，如 "Brett\xa0Anderson"）几乎全是 ASCII，非 ASCII 占比极低，若按 GB18030
// 会把 0xA0 与相邻 ASCII 误组成汉字产生乱码，故非 ASCII 占比<30% 时按 Windows-1252
// （Latin-1 超集，即 dhowden/tag 展开的本真编码）解码；否则按中文 GB18030。
func fixTagEncoding(s string, forced string) string {
	if s == "" {
		return s
	}
	var b []byte
	hi := 0
	for _, r := range s {
		if r > 0xFF {
			return s // 含真实多字节字符，已是正常 UTF-8
		}
		b = append(b, byte(r))
		if r > 0x7F {
			hi++
		}
	}
	if hi == 0 {
		return s // 纯 ASCII，正常
	}
	// 用户手动指定编码：交由 decodeTextBytes（含 UTF-8 优先判断）处理
	if forced != "" && forced != "auto" {
		return decodeTextBytes(b, forced)
	}
	// auto：非 ASCII 占比低 → 更可能是 Latin-1/1252 文本（如 U+00A0 硬空格）
	if hi*10 < len(b)*3 {
		if out, err := charmap.Windows1252.NewDecoder().Bytes(b); err == nil {
			return string(out)
		}
	}
	if out, err := simplifiedchinese.GB18030.NewDecoder().Bytes(b); err == nil {
		return string(out)
	}
	return string(b)
}

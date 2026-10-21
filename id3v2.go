package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"strings"
	"unicode/utf16"
)

// ID3v2.3 标签写入器：编码完成后把标签头插到 MP3 文件最前面。
// 完全自写，不依赖 LAME 的 id3tag 机制，保证中文（UTF-16）与封面正确写入。

type id3v2Tags struct {
	Title, Artist, Album, Year, Track, Genre string
	Cover                                    []byte
}

// utf16leBOM 把 Go 字符串转为带 BOM 的 UTF-16LE 字节。
// ID3v2.3 的 $01 编码 = UTF-16 with BOM；foobar/Windows 对 LE + FF FE 兼容性最好。
// 缺 BOM 会被按错误字节序解析导致中文乱码。
func utf16leBOM(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 2+len(u)*2)
	b[0], b[1] = 0xFF, 0xFE // LE BOM
	for i, c := range u {
		binary.LittleEndian.PutUint16(b[2+i*2:], c)
	}
	return b
}

// syncsafe 转为 ID3 同步安全整数（每字节 7 位，避免与帧同步字 0xFF 冲突）。
func syncsafe(n uint32) []byte {
	return []byte{byte(n >> 21 & 0x7F), byte(n >> 14 & 0x7F), byte(n >> 7 & 0x7F), byte(n & 0x7F)}
}

// textFrame 构造一个文本帧：帧ID + 大小(4字节BE) + 标志(00 00) + 编码(01=UTF16BE) + BOM + 文本。
func textFrame(id, val string) []byte {
	if val == "" {
		return nil
	}
	body := append([]byte{0x01}, utf16leBOM(val)...)
	hdr := make([]byte, 10)
	copy(hdr[0:4], id)
	binary.BigEndian.PutUint32(hdr[4:8], uint32(len(body)))
	copy(hdr[8:10], []byte{0, 0})
	return append(hdr, body...)
}

// apicFrame 构造封面帧 APIC。
func apicFrame(cover []byte) []byte {
	if len(cover) == 0 {
		return nil
	}
	mime := "image/jpeg"
	// 简单嗅探 PNG
	if len(cover) > 8 && cover[0] == 0x89 && cover[1] == 0x50 {
		mime = "image/png"
	}
	var body bytes.Buffer
	body.WriteByte(0x01) // 文本编码 UTF16（描述字段用）
	body.WriteString(mime)
	body.WriteByte(0x00)
	body.WriteByte(0x03) // 图片类型：封面(正)
	body.WriteByte(0x00) // 描述（空，UTF16 空串终止符需 2 字节，但 0x01 后是 UTF16，空描述用 00 00）
	body.WriteByte(0x00)
	body.Write(cover)

	hdr := make([]byte, 10)
	copy(hdr[0:4], "APIC")
	binary.BigEndian.PutUint32(hdr[4:8], uint32(body.Len()))
	copy(hdr[8:10], []byte{0, 0})
	return append(hdr, body.Bytes()...)
}

// buildID3v2 组装完整 ID3v2.3 标签块（含 "ID3" 头）。
func buildID3v2(t *id3v2Tags) []byte {
	var frames bytes.Buffer
	frames.Write(textFrame("TIT2", t.Title))
	frames.Write(textFrame("TPE1", t.Artist))
	frames.Write(textFrame("TALB", t.Album))
	frames.Write(textFrame("TYER", t.Year))
	frames.Write(textFrame("TRCK", t.Track))
	frames.Write(textFrame("TCON", t.Genre))
	frames.Write(apicFrame(t.Cover))

	fb := frames.Bytes()
	if len(fb) == 0 {
		return nil
	}
	hdr := make([]byte, 10)
	copy(hdr[0:3], "ID3")
	hdr[3] = 0x03 // 版本 2.3
	hdr[4] = 0x00
	hdr[5] = 0x00 // 标志
	copy(hdr[6:10], syncsafe(uint32(len(fb))))
	return append(hdr, fb...)
}

// stripExistingID3 若音频数据开头已有 ID3v2 头则去掉，避免重复。
func stripExistingID3(data []byte) []byte {
	if len(data) >= 10 && string(data[0:3]) == "ID3" {
		size := int(data[6]&0x7F)<<21 | int(data[7]&0x7F)<<14 | int(data[8]&0x7F)<<7 | int(data[9]&0x7F)
		end := 10 + size
		if end <= len(data) {
			return data[end:]
		}
	}
	return data
}

// writeID3v2ToFile 读取 dest 的 MP3 数据，去掉已有 ID3，前置新 ID3v2.3 头后重写文件。
func writeID3v2ToFile(dest string, t *id3v2Tags) error {
	tag := buildID3v2(t)
	if tag == nil {
		return nil // 无标签可写
	}
	raw, err := os.ReadFile(dest)
	if err != nil {
		return err
	}
	raw = stripExistingID3(raw)
	out := append(tag, raw...)
	return os.WriteFile(dest, out, 0644)
}

// 防止未使用告警（strings 在某些路径未用到时保留）
var _ = strings.TrimSpace

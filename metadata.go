package main

import (
	"bufio"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/dhowden/tag"
	"orin-player/libav"
)

var audioExts = map[string]bool{
	".mp3": true, ".mp2": true, ".aac": true, ".m4a": true, ".mp4": true,
	".flac": true, ".wav": true, ".ape": true, ".ogg": true, ".opus": true,
	".wma": true, ".aiff": true, ".aif": true,
	".dsf": true, ".dff": true, // DSD（DSF / DFF），libav/FFmpeg 已编译 dsd 解码器与 dsf demuxer
}

// 目录封面候选名按优先级排序（不含与音乐文件同名的情况，同名最优先）。
var coverNames = []string{"cover", "album", "front", "folder", "default", "art"}

// coverExts 支持的目录封面图片扩展名（含 jpg/png/bmp）。
var coverExts = []string{".jpg", ".jpeg", ".png", ".webp", ".bmp"}

func isAudioFile(path string) bool {
	return audioExts[strings.ToLower(filepath.Ext(path))]
}

func trackID(path string, offset int64) string {
	sum := md5.Sum([]byte(fmt.Sprintf("%s:%d", path, offset)))
	return hex.EncodeToString(sum[:8])
}

// scanAudioFile reads tags + duration + cover presence + lyric path for a single file.
func scanAudioFile(path string) Track {
	t := Track{
		ID:     trackID(path, 0),
		Path:   path,
		Format: strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), "."),
	}
	f, err := os.Open(path)
	if err != nil {
		t.Title = filepath.Base(path)
		return t
	}
	defer f.Close()

	if m, err := tag.ReadFrom(f); err == nil && m != nil {
		// dhowden/tag 对 ID3 enc=0x00 (ISO-8859-1) 会把每个字节按 Latin-1 转成
		// 合法 UTF-8 字符串（如 0xCA → "Ê"(C3 8A)），中文若以 GBK 写入就会被展开成
		// 合法但混乱的 UTF-8，utf8.ValidString 判定为真、普通 GBK 兜底不会触发。
		// fixTagEncoding 先按 rune 还原原始字节，再交给 decodeTextBytes 按用户所选
		// 编码（"字符编码"设置，auto 时回退 GB18030）解码还原。
		encStr := loadConfig().CueLrcEncoding
		t.Title = fixTagEncoding(m.Title(), encStr)
		t.Artist = fixTagEncoding(m.Artist(), encStr)
		t.Album = fixTagEncoding(m.Album(), encStr)
		t.AlbumArtist = fixTagEncoding(m.AlbumArtist(), encStr)
		t.Genre = fixTagEncoding(m.Genre(), encStr)
		if tn, tot := m.Track(); tn > 0 {
			t.TrackNo, t.TrackTotal = tn, tot
		}
		if dn, _ := m.Disc(); dn > 0 {
			t.DiscNo = dn
		}
		t.Year = m.Year()
		if p := m.Picture(); p != nil && len(p.Data) > 0 {
			t.HasCover = true
		}
		if b, ok := m.(interface{ Bitrate() int }); ok {
			t.Bitrate = b.Bitrate()
		}
		if fi, ok := m.(interface {
			FileInfo() (int, int, int)
		}); ok {
			t.SampleRate, t.Channels, t.BitsPerSample = fi.FileInfo()
		}
		t.Duration = probeDuration(path, m)
	} else {
		t.Title = filepath.Base(path)
		t.Duration = probeDuration(path, nil)
	}

	// 标签库未提供采样率/声道/码率时，用 libav 精确探测补齐
	fillAudioParams(&t, path)

	if t.Title == "" {
		t.Title = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	// 内嵌封面没有时，再看同目录是否有 cover/folder 等封面图
	if !t.HasCover && hasDirCover(path) {
		t.HasCover = true
	}
	// look for a sibling .lrc file（同名优先，其次按 艺术家/标题 匹配目录下其它 .lrc）
	t.LyricPath = findLyricFile(path, t.Artist, t.Title)
	return t
}

// fillAudioParams 用 libav 精确探测补齐采样率/声道/码率/位深。
// 对 DSD（.dsf/.dff）文件，dhowden/tag 库从文件头读到的 SampleRate
// 是 byte-aligned 伪采样率（原生 DSD 速率 ÷ 8），必须强制用 libav
// 的值（Info() 已做 × 8 / × 32 还原覆盖）。
func fillAudioParams(t *Track, path string) {
	if !libav.Enabled() {
		return
	}
	ext := strings.ToLower(filepath.Ext(path))
	isDSD := ext == ".dsf" || ext == ".dff"
	if !isDSD {
		if t.SampleRate != 0 && t.Channels != 0 && t.Bitrate != 0 && t.BitsPerSample != 0 {
			return
		}
	}
	info, err := libav.Probe(path)
	if err != nil {
		return
	}
	if isDSD || t.SampleRate == 0 {
		t.SampleRate = info.SampleRate
	}
	if isDSD || t.Channels == 0 {
		t.Channels = info.Channels
	}
	if isDSD || t.BitsPerSample == 0 {
		t.BitsPerSample = info.BitsPerSample
	}
	if t.Bitrate == 0 && info.DurationSec > 0 {
		if fi, err := os.Stat(path); err == nil && fi.Size() > 0 {
			t.Bitrate = int(fi.Size() * 8 / int64(info.DurationSec) / 1000)
		}
	}
}

// findLyricFile 定位歌曲对应的本地歌词文件。
// 优先找同名 .lrc；找不到时扫描同目录所有 .lrc，用歌手/标题匹配文件名。
func findLyricFile(audioPath, artist, title string) string {
	base := strings.TrimSuffix(audioPath, filepath.Ext(audioPath))
	for _, lp := range []string{base + ".lrc", base + ".LRC"} {
		if info, err := os.Stat(lp); err == nil && !info.IsDir() {
			return lp
		}
	}
	if artist == "" && title == "" {
		return ""
	}
	// 扫描目录下其它 .lrc，文件名含歌手或标题任意命中即可
	dir := filepath.Dir(audioPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	needArtist := strings.ToLower(strings.TrimSpace(artist))
	needTitle := strings.ToLower(strings.TrimSpace(title))
	for _, e := range entries {
		if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".lrc") {
			continue
		}
		name := strings.ToLower(strings.TrimSuffix(e.Name(), filepath.Ext(e.Name())))
		// 命中条件：文件名包含歌手，或（不包含歌手关键词时）包含标题
		if strings.Contains(name, needArtist) ||
			(needArtist == "" && strings.Contains(name, needTitle)) {
			if fp, err := filepath.Abs(filepath.Join(dir, e.Name())); err == nil {
				return fp
			}
		}
	}
	return ""
}

// findDirCover 在同目录下查找封面图片，返回绝对路径；找不到返回 ""。
// 匹配优先级：
//  1. 与音乐文件同名（含 CUE 引用场景，basename 相同）的图片，按 jpg/png/bmp 等扩展名顺序
//  2. 依次按 coverNames 顺序（cover → album → front → folder → default → art）
func findDirCover(path string) string {
	dir := filepath.Dir(path)
	// 1) 同名优先：与音乐文件相同的 basename
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	for _, ext := range coverExts {
		p := filepath.Join(dir, base+ext)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	// 2) 常规候选名
	for _, name := range coverNames {
		for _, ext := range coverExts {
			p := filepath.Join(dir, name+ext)
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return p
			}
		}
	}
	return ""
}

// hasDirCover 判断同目录下是否存在封面图文件（与 extractCover 的 findDirCover 规则一致）。
func hasDirCover(path string) bool {
	return findDirCover(path) != ""
}

// embeddedCover 返回音频文件内嵌封面的 base64 data-url；无内嵌返回 "",false。
func embeddedCover(path string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	m, err := tag.ReadFrom(f)
	if err != nil || m == nil {
		return "", false
	}
	p := m.Picture()
	if p == nil || len(p.Data) == 0 {
		return "", false
	}
	mime := p.MIMEType
	if mime == "" {
		mime = "image/jpeg"
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(p.Data), true
}

// extractCover returns a base64 data-url of the embedded or directory album art.
func extractCover(path string) (string, bool) {
	// embedded cover —— 最优先
	if c, ok := embeddedCover(path); ok {
		return c, true
	}
	// directory cover —— 复用 findDirCover 的同名优先 + coverNames 顺序
	if p := findDirCover(path); p != "" {
		ext := strings.ToLower(filepath.Ext(p))
		if b, err := os.ReadFile(p); err == nil {
			mime := "image/" + strings.TrimPrefix(ext, ".")
			if mime == "image/jpg" {
				mime = "image/jpeg"
			}
			return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(b), true
		}
	}
	return "", false
}

// ---- CUE ----

type cueTrack struct {
	Index  int // track number
	Title  string
	Artist string
	Album  string
	Time   float64 // index start in seconds
}

func parseCUE(data string) ([]cueTrack, string) {
	var tracks []cueTrack
	var ref string // FILE "xxx.wav"
	var album string
	var gArtist string // 全局 PERFORMER（TRACK 之前），轨道未自带时继承
	sc := bufio.NewScanner(strings.NewReader(data))
	cur := &cueTrack{}
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		up := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(up, "FILE "):
			// FILE "name" WAVE
			ref = extractQuoted(line)
			ref = strings.TrimSpace(strings.Replace(ref, "\\", "/", -1))
		case strings.HasPrefix(up, "TRACK "):
			parts := strings.Fields(up)
			if len(parts) >= 2 {
				if n, err := strconv.Atoi(parts[1]); err == nil {
					tracks = append(tracks, cueTrack{Index: n})
					cur = &tracks[len(tracks)-1]
					cur.Album = album
					cur.Artist = gArtist // 先继承全局艺术家，TRACK 块内的 PERFORMER 会覆盖
				}
			}
		case strings.HasPrefix(up, "TITLE "):
			t := extractQuoted(line)
			// 尚未进入任何 TRACK：这是专辑标题
			if len(tracks) == 0 {
				album = t
			} else {
				cur.Title = t
			}
		case strings.HasPrefix(up, "PERFORMER "):
			t := extractQuoted(line)
			if len(tracks) == 0 {
				gArtist = t // 全局艺术家（TRACK 之前）
			} else {
				cur.Artist = t
			}
		case strings.HasPrefix(up, "INDEX 01 "):
			cur.Time = parseCueTime(strings.TrimSpace(line[len("INDEX 01"):]))
		}
	}
	return tracks, ref
}

func extractQuoted(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '"'); i >= 0 {
		s = s[i+1:]
		if j := strings.IndexByte(s, '"'); j >= 0 {
			return s[:j]
		}
	}
	return ""
}

// parseCueTime converts MM:SS:FF (frames, 75/s) to seconds.
func parseCueTime(s string) float64 {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 3 {
		return 0
	}
	m, _ := strconv.Atoi(parts[0])
	sec, _ := strconv.Atoi(parts[1])
	fr, _ := strconv.Atoi(parts[2])
	return float64(m*60+sec) + float64(fr)/75.0
}

// ---- LRC ----

// parseLRC parses LRC content into timed lines (ms).
func parseLRC(content string) []LyricLine {
	var out []LyricLine
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		// extract all [mm:ss.xx] or [mm:ss] tags with optional metadata like [ar:xxx]
		idx := 0
		var times []int64
		for {
			start := strings.Index(line[idx:], "[")
			if start < 0 {
				break
			}
			start += idx
			end := strings.Index(line[start:], "]")
			if end < 0 {
				break
			}
			end += start
			token := line[start+1 : end]
			idx = end + 1
			if ms, ok := parseLRCStamp(token); ok {
				times = append(times, ms)
			}
		}
		textStart := idx
		if textStart > len(line) {
			textStart = len(line)
		}
		text := strings.TrimSpace(line[textStart:])
		for _, t := range times {
			out = append(out, LyricLine{Time: t, Text: text})
		}
	}
	// stable sort by time, keep original order for equal times
	msort(out)
	return out
}

func parseLRCStamp(token string) (int64, bool) {
	lower := strings.ToLower(token)
	if len(lower) >= 2 && (lower[0] == 'a' || lower[0] == 't' || lower[0] == 'o' || lower[0] == 'l') {
		return 0, false // metadata tags like [ar:], [ti:], [offset:]
	}
	parts := strings.Split(token, ":")
	if len(parts) < 2 {
		return 0, false
	}
	m, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err1 != nil {
		return 0, false
	}
	secParts := parts[1]
	sec, err2 := strconv.ParseFloat(secParts, 64)
	if err2 != nil {
		return 0, false
	}
	return int64(float64(m*60)*1000 + sec*1000), true
}

// --- small helpers ---

func msort(lines []LyricLine) {
	// insertion sort (stable) by time
	for i := 1; i < len(lines); i++ {
		for j := i; j > 0 && lines[j].Time < lines[j-1].Time; j-- {
			lines[j], lines[j-1] = lines[j-1], lines[j]
		}
	}
}

// probeDuration 先尝试按格式轻量解析时长，失败时回退到 libav 精确探测。
func probeDuration(path string, m tag.Metadata) int64 {
	dur := probeDurationLight(path, m)
	if dur > 0 {
		return dur
	}
	// 轻量解析失败（如部分 APE / 非常规 MP3）时，回退到 libav 精确探测。
	if !libav.Enabled() {
		return 0
	}
	if info, err := libav.Probe(path); err == nil && info.DurationSec > 0 {
		return int64(info.DurationSec)
	}
	return 0
}

func probeDurationLight(path string, m tag.Metadata) int64 {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".wav":
		return wavDuration(path)
	case ".flac":
		return flacDuration(path)
	case ".mp3", ".mp2":
		return mp3Duration(path)
	case ".aac":
		return aacDuration(path)
	case ".m4a", ".mp4":
		return m4aDuration(path, m)
	case ".ape":
		return apeDuration(path)
	}
	return 0
}

func read4(r io.Reader) ([]byte, error) {
	b := make([]byte, 4)
	_, err := io.ReadFull(r, b)
	return b, err
}

func wavDuration(path string) int64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	// RIFF header
	hdr := make([]byte, 12)
	if _, err := io.ReadFull(f, hdr); err != nil {
		return 0
	}
	if string(hdr[0:4]) != "RIFF" {
		return 0
	}
	sampleRate, channels, bits := 0, 0, 0
	for {
		ck := make([]byte, 8)
		if _, err := io.ReadFull(f, ck); err != nil {
			break
		}
		size := int(binary.LittleEndian.Uint32(ck[4:8]))
		id := string(ck[0:4])
		switch id {
		case "fmt ":
			data := make([]byte, size)
			if _, err := io.ReadFull(f, data); err != nil {
				break
			}
			channels = int(binary.LittleEndian.Uint16(data[2:4]))
			sampleRate = int(binary.LittleEndian.Uint32(data[4:8]))
			bits = int(binary.LittleEndian.Uint16(data[14:16]))
		case "data":
			if sampleRate > 0 && channels > 0 && bits > 0 {
				return int64(size) / int64(sampleRate*channels*(bits/8))
			}
		default:
			if _, err := f.Seek(int64(size&^1), io.SeekCurrent); err != nil {
				break
			}
		}
	}
	return 0
}

func flacDuration(path string) int64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	// "fLaC" marker, then metadata blocks
	magic := make([]byte, 4)
	if _, err := io.ReadFull(f, magic); err != nil || string(magic) != "fLaC" {
		return 0
	}
	for {
		head := make([]byte, 4)
		if _, err := io.ReadFull(f, head); err != nil {
			return 0
		}
		last := head[0]&0x80 != 0
		btype := head[0] & 0x7f
		// 24-bit big-endian length field (bytes 1..3)
		length := int(head[1])<<16 | int(head[2])<<8 | int(head[3])
		if btype == 0 { // STREAMINFO
			if length < 18 {
				return 0
			}
			body := make([]byte, length)
			if _, err := io.ReadFull(f, body); err != nil {
				return 0
			}
			// sample rate (20 bits at bits 10..29), total samples (36 bits at bits 22..57)
			sr := uint32(body[10])<<12 | uint32(body[11])<<4 | uint32(body[12])>>4
			total := uint64(body[13]&0x0F)<<32 | uint64(body[14])<<24 | uint64(body[15])<<16 | uint64(body[16])<<8 | uint64(body[17])
			if sr > 0 {
				return int64(total / uint64(sr))
			}
			return 0
		}
		if _, err := f.Seek(int64(length), io.SeekCurrent); err != nil {
			return 0
		}
		if last {
			break
		}
	}
	return 0
}

// mp3Duration 返回 MP3 时长（秒）。
// 处理 ID3v2 头、"Xing/Info" VBR 头，以及 CBR 的按字节/码率估算；
// 传统实现因只扫前两帧就返回而导致时长≈0。
func mp3Duration(path string) int64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0
	}
	fileSize := fi.Size()

	// 1) 跳过 ID3v2 头，得到音频数据起始位置
	audioStart := int64(0)
	head := make([]byte, 10)
	if _, err := io.ReadFull(f, head); err == nil && string(head[0:3]) == "ID3" {
		size := int(head[6])<<21 | int(head[7])<<14 | int(head[8])<<7 | int(head[9])
		rest := int64(size)
		if head[5]&0x10 != 0 { // footer present
			rest += 10
		}
		audioStart = 10 + rest
		if _, err := f.Seek(audioStart, io.SeekStart); err != nil {
			return 0
		}
	} else {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return 0
		}
	}

	// 2) 尾部 ID3v1 标签（末尾 128 字节以 "TAG" 开头）应排除在音频数据之外
	audioEnd := fileSize
	if fileSize-audioStart >= 128 {
		tagv1 := make([]byte, 128)
		if _, err := f.ReadAt(tagv1, fileSize-128); err == nil && string(tagv1[0:3]) == "TAG" {
			audioEnd = fileSize - 128
		}
	}

	// 3) 定位第一个合法的 Layer III 帧头，取码率/采样率，并探测 Xing/Info 头
	br := bufio.NewReaderSize(f, 1<<16)
	var frameBitrate, frameSamplerate, spf int
	seen := 0
	xingFrames := int64(0)
	for {
		h := make([]byte, 4)
		if _, err := io.ReadFull(br, h); err != nil {
			break
		}
		if h[0] != 0xFF || h[1]&0xE0 != 0xE0 {
			seen++
			if seen > 3000000 {
				break
			}
			continue
		}
		ver := (h[1] >> 3) & 0x3
		layer := (h[1] >> 1) & 0x3
		bitrateIdx := (h[2] >> 4) & 0x0F
		srIdx := (h[2] >> 2) & 0x3
		if layer != 1 || bitrateIdx == 0 || bitrateIdx == 15 || srIdx == 3 {
			continue
		}
		vi := 0
		if ver == 0 { // MPEG 2.5
			vi = 1
		} else if ver == 2 { // MPEG 2
			vi = 1
		} else if ver == 3 { // MPEG 1
			vi = 0
		} else {
			continue
		}
		frameBitrate = mp3Bitrate[vi][bitrateIdx] * 1000
		frameSamplerate = mp3SampleRate[verIdxToLayer(ver)][srIdx]
		spf = 1152
		if ver == 3 {
			spf = 1152
		} else {
			spf = 576
		}
		if frameSamplerate <= 0 || frameBitrate <= 0 {
			continue
		}
		// 读取首帧剩余部分（含 side info / Xing 区），探测 Xing/Info
		flen := int(144*frameBitrate/frameSamplerate) + (int(h[2]>>1) & 1)
		if flen > 0 {
			payload := make([]byte, flen)
			payload[0], payload[1], payload[2], payload[3] = h[0], h[1], h[2], h[3]
			if _, err := io.ReadFull(br, payload[4:]); err == nil {
				// Xing/Info 位于 side info 之后：MPEG1 为 32 字节，MPEG2/2.5 为 17 字节
				off := 36
				if ver != 3 {
					off = 21
				}
				if len(payload) >= off+8 {
					label := string(payload[off : off+4])
					if label == "Xing" || label == "Info" {
						vbrFlag := payload[off+7]
						if vbrFlag&0x01 != 0 && len(payload) >= off+12 {
							xingFrames = int64(binary.BigEndian.Uint32(payload[off+8 : off+12]))
						}
					}
				}
			}
		}
		break
	}

	if frameBitrate <= 0 || frameSamplerate <= 0 {
		return 0
	}

	// 4) 有 Xing/Info 的帧数 → 精确时长
	if xingFrames > 0 {
		return int64(float64(xingFrames) * float64(spf) / float64(frameSamplerate))
	}

	// 5) CBR 兜底：(音频字节数) * 8 / 码率
	audioBytes := audioEnd - audioStart
	if audioBytes <= 0 {
		return 0
	}
	return int64(audioBytes) * 8 / int64(frameBitrate)
}

// verIdxToLayer maps the MPEG verification bits to the mp3SampleRate layer index.
func verIdxToLayer(ver byte) int {
	switch ver {
	case 0: // MPEG 2.5
		return 2
	case 2: // MPEG 2
		return 1
	default: // MPEG 1
		return 0
	}
}

var mp3Bitrate = [2][16]int{
	{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0}, // MPEG1
	{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0},     // MPEG2/2.5
}
var mp3SampleRate = [3][4]int{
	{44100, 48000, 32000, 0},
	{22050, 24000, 16000, 0},
	{11025, 12000, 8000, 0},
}

func aacDuration(path string) int64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	var sampleRate int
	var totalBytes int64
	br := bufio.NewReaderSize(f, 1<<20)
	buf := make([]byte, 2)
	for {
		if _, err := io.ReadFull(br, buf); err != nil {
			break
		}
		if buf[0] != 0xFF || buf[1]&0xF6 != 0xF0 {
			continue
		}
		// ADTS frame header: 7 or 9 bytes
		rest := make([]byte, 5)
		if _, err := io.ReadFull(br, rest); err != nil {
			break
		}
		full := append(append([]byte{}, buf...), rest...)
		srIdx := (full[2] >> 2) & 0x0F
		srs := []int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}
		if int(srIdx) < len(srs) {
			sampleRate = srs[int(srIdx)]
		}
		frameLen := int(full[3]&0x03)<<11 | int(full[4])<<3 | int(full[5]>>5)
		if frameLen < 7 {
			break
		}
		avail := frameLen - 7
		io.CopyN(io.Discard, br, int64(avail))
		totalBytes += int64(frameLen)
		if sampleRate != 0 && totalBytes >= int64(sampleRate/2) {
			break
		}
	}
	if sampleRate != 0 && totalBytes > 0 {
		// each AAC frame = 1024 samples
		frames := float64(totalBytes) / 100.0 // rough
		_ = frames
		return 0 // rough path not reliable; estimate via bitrate below
	}
	return 0
}

func m4aDuration(path string, m tag.Metadata) int64 {
	// return duration if tag interface provides it
	if dm, ok := m.(interface{ Duration() float64 }); ok {
		if d := dm.Duration(); d > 0 {
			return int64(d)
		}
	}
	return 0
}

func apeDuration(path string) int64 {
	// Monkey's Audio: parse APE tag / header for total frames
	return 0
}

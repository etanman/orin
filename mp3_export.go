package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"unsafe"

	"orin-player/libav"
)

// 包级导出取消状态：前端“中止”按钮通过 CancelMP3Export 置位，
// 转码循环每读一块后检查，命中则中止当前导出并返回 ErrMP3ExportCancelled。
var mp3ExportCancel atomic.Bool

// ErrMP3ExportCancelled 表示用户主动中止了 MP3 导出。
var ErrMP3ExportCancelled = errors.New("导出已取消")

// coverBytesFor 提取音频文件的封面图原始字节（嵌入封面优先，其次目录封面），
// 复用 extractCover 的查找规则，把返回的 base64 data-url 解码回原始图片字节。
func coverBytesFor(path string) []byte {
	dataURL, ok := extractCover(path)
	if !ok || dataURL == "" {
		return nil
	}
	i := strings.Index(dataURL, ";base64,")
	if i < 0 {
		return nil
	}
	b, err := base64.StdEncoding.DecodeString(dataURL[i+8:])
	if err != nil || len(b) == 0 {
		return nil
	}
	return b
}

// pcmBlock 是每次从解码器读取/送入编码器的 PCM 块大小（字节）。
// 44.1kHz/s16/立体声 = 176400 B/s；取 ~0.5s 一块，内存恒定且编码效率高。
const pcmBlock = 88200

// ExportTrackToMP3 将一条轨道（可为 CUE 子轨）转码为 MP3 写入 dest。
// 复用 libav.Decoder（已输出 44.1kHz/s16/立体声交错 PCM），与 LAME 输入
// 格式精确匹配，链路无任何二次重采样。
func ExportTrackToMP3(t Track, dest string) error {
	return ExportTrackToMP3Prog(t, dest, nil)
}

// ExportTrackToMP3Prog 与 ExportTrackToMP3 相同，但接受可选进度回调 prog，
// 在编码期间周期性上报 0.0~1.0（按已读/总字节估算），用于批量导出的进度条。
func ExportTrackToMP3Prog(t Track, dest string, prog func(float64)) error {
	if !lameAvailable() {
		appendLog("mp3: lame unavailable: %v", lameErr)
		return lameErrUnavailable
	}
	if !libav.Enabled() {
		return errors.New("音频解码器不可用")
	}
	if t.Path == "" || dest == "" {
		return errors.New("源文件或目标路径为空")
	}
	appendLog("mp3: opening %s", t.Path)
	dec, err := libav.Open(t.Path)
	if err != nil {
		return fmt.Errorf("打开源文件失败: %w", err)
	}
	defer dec.Close()
	// MP3 导出需要 s16 输入（LAME lame_encode_buffer_interleaved）。解码器默认
	// 改输出 float32 后，这里显式切回 s16，保证 LAME 接收 16bit 交错数据。
	dec.SetOutputInt16()

	// CUE 子轨：seek 到分段起点，并限定读取总长
	total := -1 // -1 = 读到文件末尾
	if t.CueOffset > 0 {
		if err := dec.Seek(float64(t.CueOffset)); err != nil {
			return fmt.Errorf("定位 CUE 分段失败: %w", err)
		}
		if t.CueEnd > t.CueOffset {
			sec := t.CueEnd - t.CueOffset
			total = int(sec) * 44100 * 4 // 秒 → 字节
		}
	} else if t.CueEnd > 0 {
		total = int(t.CueEnd) * 44100 * 4
	}

	// 组装 ID3v2.3 标签（标题/艺术家/专辑/年份/音轨/流派/封面）。
	// 不交给 LAME 写（其 char* 接口按 Latin-1 处理中文会乱码、UTF-16 接口不稳定），
	// 改为编码完成后用自写的 ID3v2.3 写入器插到文件头，保证中文/封面正确。
	year := ""
	if t.Year > 0 {
		year = strconv.Itoa(t.Year)
	}
	trackNo := ""
	if t.TrackNo > 0 {
		trackNo = strconv.Itoa(t.TrackNo)
		if t.TrackTotal > 0 {
			trackNo += "/" + strconv.Itoa(t.TrackTotal)
		}
	}
	artist := t.Artist
	if artist == "" {
		artist = t.AlbumArtist
	}
	tags := &id3v2Tags{
		Title: t.Title, Artist: artist, Album: t.Album,
		Year: year, Track: trackNo, Genre: t.Genre,
		Cover: coverBytesFor(t.Path),
	}

	enc, err := NewLameEncoder(320, nil) // CBR 320kbps，MP3 最高码率
	if err != nil {
		appendLog("mp3: lame init failed: %v", err)
		return err
	}
	defer enc.Close()
	appendLog("mp3: lame ready, encoding...")

	out, err := os.Create(dest)
	if err != nil {
		return fmt.Errorf("创建目标文件失败: %w", err)
	}
	// 失败时删除半成品，避免留下损坏的 mp3
	ok := false
	defer func() {
		out.Close()
		if !ok {
			os.Remove(dest)
		}
	}()

	buf := make([]byte, pcmBlock)
	read := 0
	// 非 CUE 且未限长时（total<0），借用库中时长估算总 PCM 字节用于读取上限
	// 与进度分母。优先级：Track.Duration → decoder 实测时长。
	infoDur := 0.0
	if total < 0 && t.Duration > 0 {
		total = int(t.Duration) * 44100 * 4
	}
	if total < 0 {
		if info := dec.Info(); info != nil && info.DurationSec > 0 {
			infoDur = info.DurationSec
			total = int(info.DurationSec) * 44100 * 4
		}
	}
	// 进度分母：优先用读取上限 total（精确，走到接近 1）。时长仍拿不到时，
	// 绝不阻塞进度条——用文件大小×64 估一个“偏大的安全分母”（对压缩格式，
	// s16/44.1k/立体声 PCM 字节也远小于此，绝不截断导出），让进度单调可走。
	progTotal := total
	progFallback := false
	if prog != nil && progTotal < 0 {
		progFallback = true
		if fi, err := os.Stat(t.Path); err == nil && fi.Size() > 0 {
			progTotal = int(fi.Size() * 4 * 16) // 64 = 16*4，偏大安全上界
		} else {
			progTotal = 1 << 30
		}
	}
	appendLog("mp3: total=%d t.Duration=%d info.DurationSec=%.3f progTotal=%d fallback=%v",
		total, t.Duration, infoDur, progTotal, progFallback)
	report := func() {
		if prog == nil {
			return
		}
		if progTotal <= 0 {
			appendLog("mp3: no progress denominator (progTotal=%d), skip", progTotal)
			return
		}
		f := float64(read) / float64(progTotal)
		if f > 1 {
			f = 1
		}
		prog(f)
	}
	for total < 0 || read < total {
		if mp3ExportCancel.Load() {
			return ErrMP3ExportCancelled // 用户中止，defer 会清理半成品
		}
		want := pcmBlock
		if total >= 0 && total-read < want {
			want = total - read
		}
		n, rerr := dec.ReadInto(unsafe.Pointer(&buf[0]), want)
		if n > 0 {
			// n 可能不是 4 的整数倍（CUE 边界处），截断到完整立体声帧
			n -= n % 4
			if n > 0 {
				frames, err := enc.Encode(buf[:n])
				if err != nil {
					return err
				}
				if len(frames) > 0 {
					if _, err := out.Write(frames); err != nil {
						return fmt.Errorf("写入失败: %w", err)
					}
				}
			}
			read += n
			report()
		}
		if rerr != nil {
			break // EOF 或读取结束
		}
	}

	tail, err := enc.Flush()
	if err != nil {
		return err
	}
	if len(tail) > 0 {
		if _, err := out.Write(tail); err != nil {
			return fmt.Errorf("写入失败: %w", err)
		}
	}
	if err := out.Sync(); err != nil {
		return fmt.Errorf("写入失败: %w", err)
	}
	// 关闭文件后再写 ID3 头（需要整体重读重写）
	if err := out.Close(); err != nil {
		return fmt.Errorf("写入失败: %w", err)
	}
	if err := writeID3v2ToFile(dest, tags); err != nil {
		appendLog("mp3: write ID3 failed: %v", err)
		return fmt.Errorf("写入 ID3 标签失败: %w", err)
	}
	ok = true
	return nil
}

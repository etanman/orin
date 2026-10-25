package main

// lame_enc.dll (libmp3lame 3.100) 的纯 syscall 封装：与 libav 解码链路同构，
// LoadLibrary + GetProcAddress 直接调用 C 函数，零外部进程、零临时文件。
// 编码输出 44.1kHz / 16bit / 立体声 MP3，输入与 libav.Decoder 输出的
// s16 交错立体声 PCM 完全匹配，无需再重采样。

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"
)

// lameDLLPath 返回 lame_enc.dll 的加载路径：优先 exe 同目录 plugins\ 子目录，否则回退标准加载（默认名）。
func lameDLLPath() (string, error) {
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), "plugins", "lame_enc.dll")
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "lame_enc.dll", nil
}

var (
	lameOnce sync.Once
	lameDLL  *syscall.DLL
	lameErr  error

	// 基础生命周期
	pLameInit            *syscall.Proc
	pLameInitParams      *syscall.Proc
	pLameClose           *syscall.Proc
	// 参数设置
	pLameSetInSampleRate  *syscall.Proc
	pLameSetOutSampleRate *syscall.Proc
	pLameSetNumChannels   *syscall.Proc
	pLameSetMode          *syscall.Proc
	pLameSetVBR           *syscall.Proc
	pLameSetVBRQuality    *syscall.Proc
	pLameSetBRate         *syscall.Proc
	pLameSetQuality       *syscall.Proc
	// 编码
	pLameEncodeBufferInterleaved *syscall.Proc
	pLameEncodeFlush             *syscall.Proc
	pLameGetLametagFrame         *syscall.Proc
	pLameGetFramesize            *syscall.Proc
	// ID3v2 标签（编码时自动写入文件头）
	pID3TagInit      *syscall.Proc
	pID3TagV2Only    *syscall.Proc
	pID3TagSetTitle  *syscall.Proc
	pID3TagSetArtist *syscall.Proc
	pID3TagSetAlbum  *syscall.Proc
	pID3TagSetYear   *syscall.Proc
	pID3TagSetTrack  *syscall.Proc
	pID3TagSetGenre  *syscall.Proc
	pID3TagSetArt    *syscall.Proc
	pID3TagSetFieldUTF16 *syscall.Proc
)

const (
	// LAME vbr_mode 枚举：0=vbr_off(CBR) 1=vbr_mt 2=vbr_rh 3=vbr_abr 4=vbr_default
	lameVBROff = 0
	lameStereo = 1 // MPEG_mode 枚举：0=stereo 1=joint_stereo ...（0 为真立体声）
)

// lameAvailable 惰性加载 lame_enc.dll，仅第一次调用真正执行加载。
func lameAvailable() bool {
	lameOnce.Do(func() {
		path, _ := lameDLLPath()
		dll, err := syscall.LoadDLL(path)
		if err != nil {
			lameErr = fmt.Errorf("lame_enc.dll not found: %w", err)
			return
		}
		find := func(name string) *syscall.Proc {
			p, err := dll.FindProc(name)
			if err != nil {
				lameErr = fmt.Errorf("lame proc %s: %w", name, err)
			}
			return p
		}
		pLameInit = find("lame_init")
		pLameInitParams = find("lame_init_params")
		pLameClose = find("lame_close")
		pLameSetInSampleRate = find("lame_set_in_samplerate")
		pLameSetOutSampleRate = find("lame_set_out_samplerate")
		pLameSetNumChannels = find("lame_set_num_channels")
		pLameSetMode = find("lame_set_mode")
		pLameSetVBR = find("lame_set_VBR")
		pLameSetVBRQuality = find("lame_set_VBR_q")
		pLameSetBRate = find("lame_set_brate")
		pLameSetQuality = find("lame_set_quality")
		pLameEncodeBufferInterleaved = find("lame_encode_buffer_interleaved")
		pLameEncodeFlush = find("lame_encode_flush")
		pLameGetLametagFrame = find("lame_get_lametag_frame")
		pLameGetFramesize = find("lame_get_framesize")
		// 标签函数为可选增强：缺失时仅不写入标签，不影响编码主体
		opt := func(name string) *syscall.Proc { p, _ := dll.FindProc(name); return p }
		pID3TagInit = opt("id3tag_init")
		pID3TagV2Only = opt("id3tag_v2_only")
		pID3TagSetTitle = opt("id3tag_set_title")
		pID3TagSetArtist = opt("id3tag_set_artist")
		pID3TagSetAlbum = opt("id3tag_set_album")
		pID3TagSetYear = opt("id3tag_set_year")
		pID3TagSetTrack = opt("id3tag_set_track")
		pID3TagSetGenre = opt("id3tag_set_genre")
		pID3TagSetArt = opt("id3tag_set_albumart")
		pID3TagSetFieldUTF16 = opt("id3tag_set_fieldvalue_utf16")
		if lameErr == nil {
			lameDLL = dll
		} else {
			dll.Release()
		}
	})
	return lameErr == nil
}

// lameErrUnavailable 在未加载时返回的错误。
var lameErrUnavailable = errors.New("MP3 编码器 lame_enc.dll 不可用")

// LameEncoder 持有单个 LAME 编码会话。
// gfp 是 lame_init 返回的原生指针句柄（lame_global_flags*），由 lame_close 释放；
// 存 uintptr 仅是透明句柄，所有使用都直接回传给 LAME，Go 侧永不解引用。
type LameEncoder struct {
	gfp uintptr
	// headRoom 是 ID3v2 标签（含封面）需要的额外输出缓冲。LAME 在首次
	// Encode/Flush 时会把整个 ID3 头连同封面一并吐出，缓冲若不够会返回 -1。
	headRoom int
}

// LameTags 是要写入 MP3 的 ID3v2 标签集合。空字段不写入。
type LameTags struct {
	Title, Artist, Album, Year, Track, Genre string
	Cover                                    []byte // 封面图片字节（JPEG/PNG），可为 nil
}

// applyTags 在 gfp 上设置 ID3v2 标签。必须在 lame_init_params 之前调用——
// LAME 在 init_params 时把当前 tag 锁定进内部状态，之后再 set 不会生效。
func applyTags(gfp uintptr, t *LameTags) {
	if gfp == 0 || pID3TagInit == nil || t == nil {
		return
	}
	pID3TagInit.Call(gfp)
	if pID3TagV2Only != nil {
		pID3TagV2Only.Call(gfp)
	}
	// 中文等含高位字节的文本必须走 UTF-16 接口：id3tag_set_* 的 char* 版本
	// 把输入按 Latin-1 逐字节处理，UTF-8 多字节会被拆散导致乱码。
	// id3tag_set_fieldvalue_utf16 接受 "帧名 文本" 的 UTF-16 串，原样写入。
	setUTF16 := func(frame, val string) {
		if pID3TagSetFieldUTF16 == nil || val == "" {
			return
		}
		u, err := syscall.UTF16FromString(frame + " " + val)
		if err != nil || len(u) == 0 {
			return
		}
		pID3TagSetFieldUTF16.Call(gfp, uintptr(unsafe.Pointer(&u[0])))
	}
	setUTF16("TIT2", t.Title)  // 标题
	setUTF16("TPE1", t.Artist) // 艺术家
	setUTF16("TALB", t.Album)  // 专辑
	setUTF16("TYER", t.Year)   // 年份
	setUTF16("TRCK", t.Track)  // 音轨
	setUTF16("TCON", t.Genre)  // 流派
	if pID3TagSetArt != nil && len(t.Cover) > 0 {
		pID3TagSetArt.Call(gfp,
			uintptr(unsafe.Pointer(&t.Cover[0])),
			uintptr(len(t.Cover)))
	}
}

// NewLameEncoder 创建编码器：输入 44.1kHz/s16/立体声，输出 CBR 320kbps MP3。
// 320 是 MP3 规范的最高码率，CBR 保证所有播放器码率/时长显示一致。
// tags 非 nil 时在 init_params 前写入 ID3v2 标签，可为 nil 表示不写标签。
func NewLameEncoder(bitrate int, tags *LameTags) (*LameEncoder, error) {
	if !lameAvailable() {
		return nil, lameErrUnavailable
	}
	if bitrate < 32 || bitrate > 320 {
		bitrate = 320
	}
	gfp, _, _ := pLameInit.Call()
	if gfp == 0 {
		return nil, errors.New("lame_init failed")
	}

	set := func(p *syscall.Proc, v int) {
		p.Call(gfp, uintptr(int32(v)))
	}
	set(pLameSetInSampleRate, 44100)
	set(pLameSetOutSampleRate, 44100)
	set(pLameSetNumChannels, 2)
	set(pLameSetMode, 0)        // 0 = stereo 真立体声
	set(pLameSetVBR, lameVBROff) // CBR 固定码率
	set(pLameSetBRate, bitrate)  // 目标码率 kbps
	set(pLameSetQuality, 2)      // 编码器内部质量：2 = 高质且速度可接受

	// 标签必须在 lame_init_params 之前设置，否则被忽略
	applyTags(gfp, tags)

	if r, _, _ := pLameInitParams.Call(gfp); int32(uint32(r)) < 0 {
		pLameClose.Call(gfp)
		return nil, fmt.Errorf("lame_init_params failed (%d)", int32(uint32(r)))
	}
	enc := &LameEncoder{gfp: gfp}
	if tags != nil && len(tags.Cover) > 0 {
		// ID3 头 = 文本帧(数十字节) + 封面帧，预留封面大小 + 充足余量
		enc.headRoom = len(tags.Cover) + 4096
	}
	return enc, nil
}

// Encode 编码一段 s16 交错立体声 PCM，返回 MP3 帧数据。
// pcm 长度必须是 4 的倍数（每帧 = 2 声道 × 2 字节）。
func (e *LameEncoder) Encode(pcm []byte) ([]byte, error) {
	if e.gfp == 0 {
		return nil, errors.New("encoder closed")
	}
	if len(pcm) == 0 {
		return nil, nil
	}
	numSamples := len(pcm) / 4 // 每声道样本数
	// LAME 文档：输出缓冲 ≥ 1.25×numSamples + 7200 即安全；
	// 另加 headRoom 容纳首次调用时吐出的 ID3 头（含封面）。
	outSize := numSamples*5/4 + 7200 + e.headRoom
	out := make([]byte, outSize)
	r, _, _ := pLameEncodeBufferInterleaved.Call(
		e.gfp,
		uintptr(unsafe.Pointer(&pcm[0])),
		uintptr(numSamples),
		uintptr(unsafe.Pointer(&out[0])),
		uintptr(outSize),
	)
	n := int(int32(uint32(r)))
	if n < 0 {
		return nil, fmt.Errorf("lame_encode_buffer_interleaved failed (%d)", n)
	}
	// ID3 头只在第一次调用吐出，之后不再重复
	e.headRoom = 0
	return out[:n], nil
}

// Flush 刷新编码器内部缓冲，返回尾部 MP3 数据（必须在最后调用一次）。
func (e *LameEncoder) Flush() ([]byte, error) {
	if e.gfp == 0 {
		return nil, errors.New("encoder closed")
	}
	// 同样加 headRoom：若 ID3 头推迟到 Flush 才吐出（极短音频可能无 Encode 调用）
	out := make([]byte, 7200+4096+e.headRoom)
	r, _, _ := pLameEncodeFlush.Call(
		e.gfp,
		uintptr(unsafe.Pointer(&out[0])),
		uintptr(len(out)),
	)
	n := int(int32(uint32(r)))
	if n < 0 {
		return nil, fmt.Errorf("lame_encode_flush failed (%d)", n)
	}
	e.headRoom = 0
	return out[:n], nil
}

// Close 释放编码器。可重复调用，安全。
func (e *LameEncoder) Close() {
	if e.gfp != 0 {
		pLameClose.Call(e.gfp)
		e.gfp = 0
	}
}

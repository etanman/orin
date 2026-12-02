package libav

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"
)

// iret converts a syscall return value into the signed 32-bit int that FFmpeg
// APIs actually return. On Windows x64 a negative FFmpeg error code (e.g.
// AVERROR_EOF = -541478725) comes back zero-extended in a uintptr, so a naive
// `int64(v) < 0` test would see a huge positive number and never trigger EOF.
func iret(v uintptr) int32 {
	return int32(uint32(v))
}

// ErrDisabled is returned when the libav DLLs could not be loaded.
var ErrDisabled = errors.New("libav DLLs are not available")

// OutSampleRate is the fixed output sample rate for all decoders.
// The audio engine uses a single global oto context (oto only allows one
// context per process), so every source is resampled to this rate.
const OutSampleRate = 44100

// Decoder decodes an arbitrary audio file through the embedded FFmpeg
// libraries and outputs interleaved little-endian PCM (stereo). The default
// output sample format is 32-bit float (AVSampleFmtFLT); SetOutputInt16 can
// switch a decoder instance back to 16-bit (used by MP3 export).
type Decoder struct {
	mu sync.Mutex

	// closed 表示 Close 已释放所有原生上下文。预读生产协程可能在
	// Close 之后仍持有 Decoder 指针（它每读一次都要重新取 d.mu），
	// 若不做检查就会把已释放的 avctx 传给 FFmpeg，触发 SIGSEGV
	// （Go 无法 recover，表现为进程静默退出）。所有入口都必须先看它。
	closed bool

	// IsDSD 标记这个 decoder 打开的文件是否 DSD（.dsf/.dff）。
	// 用于 Info() 里把 byte-aligned 伪采样率还原为原生 DSD 速率。
	IsDSD bool

	fmtCtx   unsafe.Pointer
	stream   unsafe.Pointer // AVStream* (audio)
	codecpar unsafe.Pointer // AVCodecParameters*
	codec    unsafe.Pointer // AVCodec*
	avctx    unsafe.Pointer // AVCodecContext*
	frame    unsafe.Pointer // AVFrame*
	pkt      unsafe.Pointer // AVPacket*

	audioIndex int

	timeNum int32 // stream time_base numerator
	timeDen int32 // stream time_base denominator

	swr        unsafe.Pointer // SwrContext*
	inFmt      int32          // input sample format in use
	eofSent    bool

	outSampleRate int  // target output sample rate; defaults to OutSampleRate
	outFormat     int32 // output sample format; defaults to AVSampleFmtFLT (float32)

	// output accumulation buffer
	outBuf []byte // interleaved stereo PCM accumulator (float32 by default, s16 when set to int16)
	readPos int   // read cursor into outBuf

	// 交给原生代码的暂存区。它们必须位于堆对象（Decoder 自身）内：
	// Go 栈增长时会复制整个栈，而转成 uintptr 的栈地址不会被运行时修正，
	// 原生代码随后就写到失效地址上。曾因此出现 avformat_open_input 返回成功
	// 但 fmtCtx 仍为 NULL，紧接着 avformat_find_stream_info 段错误、进程静默退出。
	pathBuf   []byte     // NUL 结尾的文件路径
	srcLayout [24]byte   // AVChannelLayout（输入）
	dstLayout [24]byte   // AVChannelLayout（输出）
	swrIn     [8]uintptr // swr_convert 输入平面指针数组
	swrOut    [1]uintptr // swr_convert 输出平面指针数组
}

// Probe opens the file and returns its audio parameters, closing afterwards.
func Probe(path string) (*AudioInfo, error) {
	if !Enabled() {
		return nil, ErrDisabled
	}
	d, err := Open(path)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return d.Info(), nil
}

// Open opens an audio file for decoding.
func Open(path string) (*Decoder, error) {
	if !Enabled() {
		return nil, ErrDisabled
	}
	d := &Decoder{audioIndex: -1, outSampleRate: OutSampleRate, outFormat: AVSampleFmtFLT}
	if err := d.open(path); err != nil {
		if d.fmtCtx != nil {
			api.avformatCloseInput.Call(uintptr(unsafe.Pointer(&d.fmtCtx)))
		}
		return nil, err
	}
	return d, nil
}

func (d *Decoder) open(path string) error {
	// avformat_open_input(&fmtCtx, url, nil, nil)
	// 输出参数直接落在 d 的字段上：d 在堆上不会移动。

	// 先看扩展名标记是否 DSD（.dsf/.dff），用于 Info() 里还原原生速率。
	ext := strings.ToLower(filepath.Ext(path))
	d.IsDSD = ext == ".dsf" || ext == ".dff" || ext == ".dsd" || ext == ".dft" || ext == ".sdi" || ext == ".sd2"
	d.pathBuf = append(d.pathBuf[:0], path...)
	d.pathBuf = append(d.pathBuf, 0)
	r0, _, _ := api.avformatOpenInput.Call(
		uintptr(unsafe.Pointer(&d.fmtCtx)),
		uintptr(unsafe.Pointer(&d.pathBuf[0])),
		0, 0,
	)
	if iret(r0) != 0 {
		return fmt.Errorf("avformat_open_input failed (%d)", iret(r0))
	}
	if d.fmtCtx == nil {
		return errors.New("avformat_open_input returned NULL context")
	}

	if r1, _, _ := api.avformatFindStreamInfo.Call(uintptr(d.fmtCtx), 0); iret(r1) < 0 {
		return fmt.Errorf("avformat_find_stream_info failed (%d)", iret(r1))
	}

	// av_find_best_stream(fmtCtx, AVMEDIA_TYPE_AUDIO, -1, -1, NULL, 0)
	r1, _, _ := api.avFindBestStream.Call(uintptr(d.fmtCtx), uintptr(AVMediaTypeAudio),
		^uintptr(0), ^uintptr(0), 0, 0)
	if iret(r1) < 0 {
		return fmt.Errorf("no audio stream (%d)", iret(r1))
	}
	d.audioIndex = int(iret(r1))

	// fmtCtx->streams[audioIndex]
	streamsP := readPtr(d.fmtCtx, offFmtStreams)
	if streamsP == nil {
		return errors.New("streams is nil")
	}
	elem := unsafe.Sizeof(uintptr(0))
	d.stream = *(*unsafe.Pointer)(unsafe.Add(streamsP, d.audioIndex*int(elem)))
	if d.stream == nil {
		return errors.New("audio stream is nil")
	}

	d.codecpar = readPtr(d.stream, offStreamCodecpar)
	if d.codecpar == nil {
		return errors.New("codecpar is nil")
	}

	// stream->time_base
	d.timeNum = readInt32(d.stream, offStreamTimeBase)
	d.timeDen = readInt32(d.stream, offStreamTimeBase+4)

	// avcodec_find_decoder(codec_id)
	codecID := readInt32(d.codecpar, offParCodecID)
	decR, _, _ := api.avcodecFindDecoder.Call(uintptr(codecID))
	dec := unsafe.Pointer(decR)
	if dec == nil {
		return fmt.Errorf("no decoder for codec id %d", codecID)
	}
	d.codec = dec

	ctxR, _, _ := api.avcodecAllocContext3.Call(uintptr(dec))
	ctx := unsafe.Pointer(ctxR)
	if ctx == nil {
		return errors.New("avcodec_alloc_context3 failed")
	}
	d.avctx = ctx

	if r1, _, _ := api.avcodecParametersToContext.Call(uintptr(ctx), uintptr(d.codecpar)); iret(r1) < 0 {
		return fmt.Errorf("avcodec_parameters_to_context failed (%d)", iret(r1))
	}
	if r1, _, _ := api.avcodecOpen2.Call(uintptr(ctx), uintptr(dec), 0); iret(r1) < 0 {
		return fmt.Errorf("avcodec_open2 failed (%d)", iret(r1))
	}

	fr, _, _ := api.avFrameAlloc.Call()
	d.frame = unsafe.Pointer(fr)
	pk, _, _ := api.avPacketAlloc.Call()
	d.pkt = unsafe.Pointer(pk)
	if d.frame == nil || d.pkt == nil {
		return errors.New("frame/packet alloc failed")
	}
	return nil
}

// ErrClosed 表示解码器已关闭，不能再读取或定位。
var ErrClosed = errors.New("decoder is closed")

// Info returns the audio parameters of the open decoder.
func (d *Decoder) Info() *AudioInfo {
	d.mu.Lock()
	defer d.mu.Unlock()
	info := &AudioInfo{}
	if d.closed {
		return info
	}
	// AVCodecParameters.sample_rate 对 DSD codec 是 byte-aligned 伪采样率
	// （原生 DSD 速率 ÷ 8 或 ÷ 32），还原回原生 DSD 速率与 foobar 等播放器保持一致。
	// swr_convert 仍用原始 codecpar.sample_rate（FFmpeg DSD decoder 实际吐的 PCM 速率），
	// 不在此处改。
	// 还原 DSD 原生速率：FFmpeg 不同版本的 DSD codecID 枚举位置一直在变
	// （FFmpeg 9.0 下 DSD_LSBF=86091，但旧值曾是 90368），所以我们改成靠
	// AVCodecParameters.sample_rate 自身特征判断：DSD byte-aligned 速率
	// 必然是 352800 的倍数。
	origSR := int(readInt32(d.codecpar, offParSampleRate))
	sampleRate := origSR
	scale := "×1"
	if d.IsDSD && origSR%352800 == 0 && origSR >= 352800 && origSR <= 11289600 {
		// DSD8（LSBF/MSBF）：FFmpeg 报告 byte-aligned = 原生速率 ÷ 8
		sampleRate *= 8
		scale = "×8(auto)"
	}
	// 直接追加到同目录的 orin-crash.log
	if ex, err := os.Executable(); err == nil {
		codecID := int32(readInt32(d.codecpar, offParCodecID))
		line := fmt.Sprintf("[dsd-info] codecID=%d origSR=%d %s -> finalSR=%d\n",
			codecID, origSR, scale, sampleRate)
		fp := filepath.Join(filepath.Dir(ex), "orin-crash.log")
		os.MkdirAll(filepath.Dir(fp), 0)
		f, err := os.OpenFile(fp, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
		if err == nil {
			f.WriteString(time.Now().Format("[2006-01-02 15:04:05] ") + line)
			f.Close()
		}
	}
	info.SampleRate = sampleRate
	info.Channels = int(readInt32(d.codecpar, offParChLayout+offChNbChannels))
	info.BitsPerSample = int(readInt32(d.codecpar, offParBitsPerSample))
	if info.Channels <= 0 {
		info.Channels = 2
	}
	info.DurationSec = float64(readInt64(d.fmtCtx, offFmtDuration)) / 1e6
	if info.DurationSec <= 0 && d.stream != nil && d.timeDen > 0 {
		// 容器时长未知（某些文件未播放/头部不含时长时 fmtCtx->duration 为 0），
		// 回退到音频流时长 stream->duration（以 time_base 为单位）换算秒。
		// 该来源对多数格式（MP3/FLAC/WAV/CUE 子轨等）更可靠，保证导出进度可算。
		if sDur := readInt64(d.stream, offStreamDuration); sDur > 0 {
			info.DurationSec = float64(sDur) * float64(d.timeNum) / float64(d.timeDen)
		}
	}
	return info
}

// SourceSampleRate returns the *actual input sample rate* of the stream as
// seen by swr_convert — i.e. the one from AVCodecParameters.sample_rate. For
// DSD codecs this is the byte-aligned "pseudo PCM" rate (native DSD rate ÷ 8
// or ÷ 32), which is what FFmpeg's DSD decoder actually emits per frame. The
// callers that set the resampler target (Load, SetOutputSampleRate,
// NewMaPlayer) must use this value — never Info().SampleRate, since that one
// has been multiplied back to the native DSD rate for UI display.
func (d *Decoder) SourceSampleRate() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0
	}
	return int(readInt32(d.codecpar, offParSampleRate))
}

// SetOutputSampleRate sets the target sample rate of the decoded PCM. Every
// source is resampled to this rate. Pass the source's own sample rate (from
// SourceSampleRate()) to avoid resampling. The change takes effect on the next
// decoded frame (the resampler is rebuilt lazily).
func (d *Decoder) SetOutputSampleRate(rate int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || rate <= 0 || rate == d.outSampleRate {
		return
	}
	d.outSampleRate = rate
	// Force the resampler to rebuild with the new rate on next use.
	if d.swr != nil {
		api.swrFree.Call(uintptr(unsafe.Pointer(&d.swr)))
		d.swr = nil
	}
	d.inFmt = 0
}

// SetOutputInt16 switches this decoder to 16-bit signed-int output. Used by
// consumers that require s16 (e.g. MP3 export via LAME). The resampler is
// rebuilt lazily on next use.
func (d *Decoder) SetOutputInt16() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.outFormat == AVSampleFmtS16 {
		return
	}
	d.outFormat = AVSampleFmtS16
	if d.swr != nil {
		api.swrFree.Call(uintptr(unsafe.Pointer(&d.swr)))
		d.swr = nil
	}
	d.inFmt = 0
}

// ensureSWR (re)creates the resampler to interleaved stereo matching the
// given input sample format / rate / channel layout, outputting in d.outFormat
// (float32 by default, s16 if SetOutputInt16 was called).
func (d *Decoder) ensureSWR(inFmt int32, rate int, channels int) error {
	if d.swr != nil && d.inFmt == inFmt {
		return nil
	}
	if d.swr != nil {
		api.swrFree.Call(uintptr(unsafe.Pointer(&d.swr)))
		d.swr = nil
	}

	// 布局与分配结果都放在 d 的字段里：原生调用期间 Go 栈可能被复制，
	// 以 uintptr 形式传入的栈地址不会被修正，原生代码会写到失效地址上。
	order := readInt32(d.codecpar, offParChLayout+offChOrder)
	writeInt32(unsafe.Pointer(&d.srcLayout[0]), offChOrder, order)
	writeInt32(unsafe.Pointer(&d.srcLayout[0]), offChNbChannels, int32(channels))
	if order == AVChannelOrderNative {
		writeUint64(unsafe.Pointer(&d.srcLayout[0]), offChUMask, readUint64(d.codecpar, offParChLayout+offChUMask))
	}

	// Output layout: stereo native.
	writeInt32(unsafe.Pointer(&d.dstLayout[0]), offChOrder, AVChannelOrderNative)
	writeInt32(unsafe.Pointer(&d.dstLayout[0]), offChNbChannels, 2)
	writeUint64(unsafe.Pointer(&d.dstLayout[0]), offChUMask, avChLayoutStereo)

	r0, _, _ := api.swrAllocSetOpts.Call(
		uintptr(unsafe.Pointer(&d.swr)),
		uintptr(unsafe.Pointer(&d.dstLayout[0])), uintptr(d.outFormat), uintptr(d.outSampleRate),
		uintptr(unsafe.Pointer(&d.srcLayout[0])), uintptr(inFmt), uintptr(rate),
		0, 0,
	)
	if iret(r0) != 0 {
		d.swr = nil
		return fmt.Errorf("swr_alloc_set_opts2 failed (%d)", iret(r0))
	}
	if ri, _, _ := api.swrInit.Call(uintptr(d.swr)); iret(ri) != 0 {
		return fmt.Errorf("swr_init failed (%d)", iret(ri))
	}
	d.inFmt = inFmt
	return nil
}

// resampleFrame converts the current decoded frame and appends PCM to outBuf.
// Returns false if the frame produced no output.
func (d *Decoder) resampleFrame() bool {
	nbSamples := int(readInt32(d.frame, offFrameNbSamples))
	if nbSamples <= 0 {
		return false
	}
	format := readInt32(d.frame, offFrameFormat)
	rate := int(readInt32(d.codecpar, offParSampleRate))
	channels := int(readInt32(d.codecpar, offParChLayout+offChNbChannels))
	if channels <= 0 {
		channels = 2
	}
	if err := d.ensureSWR(format, rate, channels); err != nil {
		return false
	}

	// swr_convert 的 out_count 是“每声道样本数”。缓冲必须能容纳
	// outCount 样本 × 声道数(2) × 样本字节(2 或 4)。此前按 outCount*2 分配，
	// 只有所需一半，写入越过缓冲造成堆溢出，长歌播放到约 55s 处触发
	// 原生访问冲突(0xc0000005)导致崩溃。
	outCount := int(int64(nbSamples)*int64(d.outSampleRate)/int64(rate)) + 16  // 每声道样本数 + margin
	sampleBytes := 4                                                          // 默认 float32(4B)
	if d.outFormat == AVSampleFmtS16 {
		sampleBytes = 2
	}
	need := outCount * 2 * sampleBytes // 2ch × 每样本字节

	// 直接把 outBuf 尾部当作转换输出区：这块内存位于堆上，地址在原生调用
	// 期间保持不变（栈局部变量取址会因栈复制而失效）。
	start := len(d.outBuf)
	d.outBuf = append(d.outBuf, make([]byte, need)...)
	d.swrOut[0] = uintptr(unsafe.Pointer(&d.outBuf[start]))

	isPlanar := format == AVSampleFmtU8P || format == AVSampleFmtS16P ||
		format == AVSampleFmtS32P || format == AVSampleFmtFLTP

	ptrSize := int(unsafe.Sizeof(uintptr(0)))
	if isPlanar {
		n := channels
		if n > len(d.swrIn) {
			n = len(d.swrIn)
		}
		for i := 0; i < n; i++ {
			d.swrIn[i] = uintptr(readPtr(d.frame, offFrameData+i*ptrSize))
		}
	} else {
		d.swrIn[0] = uintptr(readPtr(d.frame, offFrameData))
	}

	r, _, _ := api.swrConvert.Call(
		uintptr(d.swr),
		uintptr(unsafe.Pointer(&d.swrOut[0])),
		uintptr(outCount),
		uintptr(unsafe.Pointer(&d.swrIn[0])),
		uintptr(nbSamples),
	)
	converted := int(iret(r))
	if iret(r) < 0 || converted <= 0 || converted > outCount {
		d.outBuf = d.outBuf[:start]
		return false
	}
	d.outBuf = d.outBuf[:start+converted*2*sampleBytes]
	return true
}

// Read fills buf with decoded interleaved stereo PCM (float32 by default,
// s16 when SetOutputInt16 was called). Returns io.EOF when the stream is
// exhausted.
func (d *Decoder) ReadInto(base unsafe.Pointer, n int) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0, io.EOF
	}
	dst := unsafe.Slice((*byte)(base), n)
	if d.readPos >= len(d.outBuf) {
		d.outBuf = d.outBuf[:0]
		d.readPos = 0
	}
	total := 0
	for len(dst) > 0 {
		if d.readPos < len(d.outBuf) {
			m := copy(dst, d.outBuf[d.readPos:])
			dst = dst[m:]
			d.readPos += m
			total += m
			if len(dst) == 0 {
				return total, nil
			}
		}
		// Need more data: decode the next block.
		if err := d.readChunk(); err != nil {
			if total > 0 {
				return total, nil
			}
			return 0, err
		}
	}
	return total, nil
}

// readChunk decodes frames until outBuf gains data or the stream ends.
func (d *Decoder) readChunk() error {
	for {
		r, _, _ := api.avcodecReceiveFrame.Call(uintptr(d.avctx), uintptr(d.frame))
		if iret(r) == 0 {
			if d.resampleFrame() {
				return nil
			}
			continue
		}
		// Receive returned EAGAIN or EOF -> feed more input.
		pr, _, _ := api.avReadFrame.Call(uintptr(d.fmtCtx), uintptr(d.pkt))
		if iret(pr) < 0 {
			if !d.eofSent {
				d.eofSent = true
				api.avcodecSendPacket.Call(uintptr(d.avctx), 0) // flush
				continue
			}
			return io.EOF
		}
		if readInt32(d.pkt, 36) == int32(d.audioIndex) {
			api.avcodecSendPacket.Call(uintptr(d.avctx), uintptr(d.pkt))
		}
		api.avPacketUnref.Call(uintptr(d.pkt))
	}
}

// Seek positions the decoder to the given time in seconds.
func (d *Decoder) Seek(seconds float64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return ErrClosed
	}
	if seconds < 0 {
		seconds = 0
	}
	// timestamp in stream time_base units.
	var ts int64
	if d.timeDen != 0 {
		ts = int64(seconds * float64(d.timeDen) / float64(d.timeNum))
	} else {
		ts = int64(seconds * 1000)
	}
	// av_seek_frame(fmtCtx, audioIndex, ts, AVSEEK_FLAG_ANY)
	r, _, _ := api.avSeekFrame.Call(uintptr(d.fmtCtx), uintptr(d.audioIndex),
		uintptr(ts), uintptr(avSeekFlagAny))
	if iret(r) < 0 {
		return fmt.Errorf("av_seek_frame failed (%d)", iret(r))
	}
	// Flush decoder buffers: new packets are keyframes-independent now.
	api.avcodecFlushBuffers.Call(uintptr(d.avctx))
	// Reset output buffers.
	d.outBuf = d.outBuf[:0]
	d.readPos = 0
	d.eofSent = false
	return nil
}

// Close frees all resources held by the decoder. It is safe to call more than
// once; later calls are no-ops.
func (d *Decoder) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	d.closed = true
	if d.pkt != nil {
		api.avPacketFree.Call(uintptr(unsafe.Pointer(&d.pkt)))
		d.pkt = nil
	}
	if d.frame != nil {
		api.avFrameFree.Call(uintptr(unsafe.Pointer(&d.frame)))
		d.frame = nil
	}
	if d.avctx != nil {
		api.avcodecFreeContext.Call(uintptr(unsafe.Pointer(&d.avctx)))
		d.avctx = nil
	}
	if d.swr != nil {
		api.swrFree.Call(uintptr(unsafe.Pointer(&d.swr)))
		d.swr = nil
	}
	if d.fmtCtx != nil {
		api.avformatCloseInput.Call(uintptr(unsafe.Pointer(&d.fmtCtx)))
		d.fmtCtx = nil
	}
}

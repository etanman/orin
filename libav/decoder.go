package libav

import (
	"errors"
	"fmt"
	"io"
	"sync"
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
// libraries and outputs interleaved 16-bit little-endian PCM (stereo).
type Decoder struct {
	mu sync.Mutex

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

	// output accumulation buffer
	outBuf []byte // s16 interleaved stereo accumulator
	readPos int   // read cursor into outBuf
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
	d := &Decoder{audioIndex: -1}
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
	url := make([]byte, len(path)+1)
	copy(url, path)
	var slot uintptr
	r0, _, _ := api.avformatOpenInput.Call(
		uintptr(unsafe.Pointer(&slot)),
		uintptr(unsafe.Pointer(&url[0])),
		0, 0,
	)
	if iret(r0) != 0 {
		return fmt.Errorf("avformat_open_input failed (%d)", iret(r0))
	}
	d.fmtCtx = unsafe.Pointer(slot)

	if r1, _, _ := api.avformatFindStreamInfo.Call(uintptr(d.fmtCtx), 0); iret(r1) < 0 {
		return fmt.Errorf("avformat_find_stream_info failed (%d)", iret(r1))
	}

	// av_find_best_stream(fmtCtx, AVMEDIA_TYPE_AUDIO, -1, -1, NULL, 0)
	var codecSlot uintptr
	r1, _, _ := api.avFindBestStream.Call(uintptr(d.fmtCtx), uintptr(AVMediaTypeAudio),
		^uintptr(0), ^uintptr(0), uintptr(unsafe.Pointer(&codecSlot)), 0)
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

// Info returns the audio parameters of the open decoder.
func (d *Decoder) Info() *AudioInfo {
	d.mu.Lock()
	defer d.mu.Unlock()
	info := &AudioInfo{}
	info.SampleRate = int(readInt32(d.codecpar, offParSampleRate))
	info.Channels = int(readInt32(d.codecpar, offParChLayout+offChNbChannels))
	info.BitsPerSample = int(readInt32(d.codecpar, offParBitsPerSample))
	if info.Channels <= 0 {
		info.Channels = 2
	}
	info.DurationSec = float64(readInt64(d.fmtCtx, offFmtDuration)) / 1e6
	return info
}

// ensureSWR (re)creates the resampler to s16 interleaved stereo matching the
// given input sample format / rate / channel layout.
func (d *Decoder) ensureSWR(inFmt int32, rate int, channels int) error {
	if d.swr != nil && d.inFmt == inFmt {
		return nil
	}
	if d.swr != nil {
		api.swrFree.Call(uintptr(unsafe.Pointer(&d.swr)))
		d.swr = nil
	}

	// Input layout from codecpar.
	srcLayout := make([]byte, 24)
	order := readInt32(d.codecpar, offParChLayout+offChOrder)
	writeInt32(unsafe.Pointer(&srcLayout[0]), offChOrder, order)
	writeInt32(unsafe.Pointer(&srcLayout[0]), offChNbChannels, int32(channels))
	if order == AVChannelOrderNative {
		writeUint64(unsafe.Pointer(&srcLayout[0]), offChUMask, readUint64(d.codecpar, offParChLayout+offChUMask))
	}

	// Output layout: stereo native.
	dstLayout := make([]byte, 24)
	writeInt32(unsafe.Pointer(&dstLayout[0]), offChOrder, AVChannelOrderNative)
	writeInt32(unsafe.Pointer(&dstLayout[0]), offChNbChannels, 2)
	writeUint64(unsafe.Pointer(&dstLayout[0]), offChUMask, avChLayoutStereo)

	var swrSlot uintptr
	r0, _, _ := api.swrAllocSetOpts.Call(
		uintptr(unsafe.Pointer(&swrSlot)),
		uintptr(unsafe.Pointer(&dstLayout[0])), uintptr(AVSampleFmtS16), uintptr(OutSampleRate),
		uintptr(unsafe.Pointer(&srcLayout[0])), uintptr(inFmt), uintptr(rate),
		0, 0,
	)
	if iret(r0) != 0 {
		return fmt.Errorf("swr_alloc_set_opts2 failed (%d)", iret(r0))
	}
	d.swr = unsafe.Pointer(swrSlot)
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
	// outCount 样本 × 声道数(2) × 样本字节(2)。此前按 outCount*2 分配，
	// 只有所需一半，写入越过缓冲造成堆溢出，长歌播放到约 55s 处触发
	// 原生访问冲突(0xc0000005)导致崩溃。
	outCount := int(int64(nbSamples)*int64(OutSampleRate)/int64(rate)) + 16 // 每声道样本数 + margin
	outData := make([]byte, outCount*2*2)                                  // 2ch × s16(2B)

	isPlanar := format == AVSampleFmtU8P || format == AVSampleFmtS16P ||
		format == AVSampleFmtS32P || format == AVSampleFmtFLTP

	ptrSize := int(unsafe.Sizeof(uintptr(0)))
	var inArr []uintptr
	if isPlanar {
		n := channels
		if n > 8 {
			n = 8
		}
		inArr = make([]uintptr, n)
		for i := 0; i < n; i++ {
			inArr[i] = uintptr(readPtr(d.frame, offFrameData+i*ptrSize))
		}
	} else {
		inArr = []uintptr{uintptr(readPtr(d.frame, offFrameData))}
	}
	outArr := []uintptr{uintptr(unsafe.Pointer(&outData[0]))}

	r, _, _ := api.swrConvert.Call(
		uintptr(d.swr),
		uintptr(unsafe.Pointer(&outArr[0])),
		uintptr(outCount),
		uintptr(unsafe.Pointer(&inArr[0])),
		uintptr(nbSamples),
	)
	if iret(r) < 0 {
		return false
	}
	converted := int(iret(r))
	if converted <= 0 || converted > outCount {
		return false
	}
	if converted > 0 {
		d.outBuf = append(d.outBuf, outData[:converted*2*2]...)
		return true
	}
	return false
}

// Read fills buf with decoded s16 interleaved stereo PCM. Returns io.EOF when
// the stream is exhausted.
func (d *Decoder) ReadInto(base unsafe.Pointer, n int) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	dst := unsafe.Slice((*byte)(base), n)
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

// Close frees all resources held by the decoder.
func (d *Decoder) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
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

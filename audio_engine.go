package main

import (
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/oto/v3"

	"orin-player/libav"
)

// 固定输出采样率：oto 每个进程只允许一个 Context，故统一由 libav 重采样到 44100 立体声。
const engineSampleRate = libav.OutSampleRate

// s16Reader 把 libav 解码出的 s16 立体声 PCM 转成 float32 LE（oto 期望的格式），
// 并支持 CUE 片段时间上限（remainingFrames 计数）与进度统计（producedFrames）。
// 它作为 io.Reader 被 oto 的 NewPlayer 后台读取。
type s16Reader struct {
	dec *libav.Decoder
	s16 []byte // 一块 s16 输入缓冲
	f32 []byte // 一块 float32 输出缓冲
	blk int    // f32 中当前可读字节数
	pos int    // f32 读取游标

	remainingFrames atomic.Int64 // 剩余可输出样本帧（双声道）；<0 表示整曲无限制
	producedFrames  atomic.Int64 // 已输出样本帧数，用于进度
	eof             atomic.Bool  // 源已读完（Read 返回 io.EOF）

	spectrum *Spectrum // 频谱分析器（可为 nil）
}

// newS16Reader 构造读取器。limitSec<0 表示整曲无限制；否则为 CUE 片段时长（秒）。
func newS16Reader(dec *libav.Decoder, limitSec float64, sp *Spectrum) *s16Reader {
	block := 4096 * 2 * 2 // 4096 帧双声道 s16 -> 8192 字节
	r := &s16Reader{
		dec:      dec,
		s16:      make([]byte, block),
		f32:      make([]byte, block*2), // 每 s16 样本转 float32(4B)
		spectrum: sp,
	}
	if limitSec >= 0 {
		r.remainingFrames.Store(int64(limitSec * engineSampleRate))
	} else {
		r.remainingFrames.Store(-1)
	}
	return r
}

// Read 填充 float32 LE 交错立体声。数据耗尽后返回 io.EOF。
func (r *s16Reader) Read(p []byte) (int, error) {
	// 先消费已转换缓冲
	if r.blk > r.pos {
		n := copy(p, r.f32[r.pos:r.blk])
		r.pos += n
		return n, nil
	}

	// 需要从解码器读新的一批 s16
	for {
		n, err := r.dec.ReadInto(unsafe.Pointer(&r.s16[0]), len(r.s16))
		if n > 0 {
			frames := n / 2 / 2 // s16 字节 -> 帧(双声道)
			if remain := r.remainingFrames.Load(); remain >= 0 {
				if int64(frames) > remain {
					frames = int(remain) // 截断到片段末尾
				}
				r.remainingFrames.Add(-int64(frames))
				if frames <= 0 {
					r.eof.Store(true)
					return 0, io.EOF
				}
			}
			byteFrames := frames * 2 * 2 // 帧数 -> s16 字节数
			c := convertS16ToF32(r.s16[:byteFrames], r.f32)
			if sp := r.spectrum; sp != nil {
				sp.PushS16Frame(r.s16[:byteFrames])
			}
			r.producedFrames.Add(int64(frames))
			r.blk = c
			r.pos = copy(p, r.f32[:c])
			return r.pos, nil
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				r.eof.Store(true)
				return 0, io.EOF
			}
			return 0, err
		}
	}
}

// producedSeconds 返回已输出播放时长（相对片段起点）。
func (r *s16Reader) producedSeconds() float64 {
	return float64(r.producedFrames.Load()) / engineSampleRate
}

// AudioEngine 采用 foobar 式架构：libav 解码任意格式 -> s16 -> float32，经 oto 直送声卡。
// 完全不依赖浏览器 <audio> 与 ffmpeg.exe，实现无损播放。
type AudioEngine struct {
	mu sync.Mutex

	ctx *oto.Context // 全局单例上下文（进程级）

	dec      *libav.Decoder
	src      *s16Reader
	ply      *oto.Player
	cueOffset int64   // 片段在文件内的起始秒（未用 CUE 时为 0）
	limitSec  float64 // CUE 片段时长（秒），<0 表示整曲

	sp *Spectrum // 实时频谱（当前轨道）

	volume float64 // 音量 0..1（受 e.mu 保护）

	stopCh  chan struct{}
	stopped atomic.Bool
	onEnd   func()
}

func newAudioEngine(onEnd func()) *AudioEngine {
	e := &AudioEngine{onEnd: onEnd, volume: 0.8}
	return e
}

// ensureContext 惰性创建全局 oto 上下文（固定 44100 立体声 float32）。
func (e *AudioEngine) ensureContext() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctx != nil {
		return e.ctx.Err()
	}
	options := &oto.NewContextOptions{
		SampleRate:      engineSampleRate,
		ChannelCount:    2,
		Format:          oto.FormatFloat32LE,
		ApplicationName: "Orin",
	}
	ctx, ready, err := oto.NewContext(options)
	if err != nil {
		return err
	}
	<-ready
	if err := ctx.Err(); err != nil {
		return err
	}
	e.ctx = ctx
	return nil
}

// Load 打开文件为当前轨道并开始播放。cueOffset/cueEnd 为片段在文件内的起始/结束秒
// （未用 CUE 时均为 0），Limit 即片段时长。
func (e *AudioEngine) Load(path string, cueOffset, cueEnd int64) error {
	e.Stop()

	if !libav.Enabled() {
		return errors.New("libav 不可用：缺少 FFmpeg 动态库")
	}
	if err := e.ensureContext(); err != nil {
		return err
	}

	dec, err := libav.Open(path)
	if err != nil {
		return err
	}
	if cueOffset > 0 {
		if err := dec.Seek(float64(cueOffset)); err != nil {
			dec.Close()
			return err
		}
	}

	var limit float64 = -1
	if cueEnd > cueOffset {
		limit = float64(cueEnd - cueOffset)
	}
	if e.sp == nil {
		e.mu.Lock()
		if e.sp == nil {
			e.sp = NewSpectrum(64)
		}
		e.mu.Unlock()
	}
	src := newS16Reader(dec, limit, e.sp)

	e.mu.Lock()
	e.dec = dec
	e.src = src
	e.cueOffset = cueOffset
	e.limitSec = limit
	e.stopped.Store(false)
	e.stopCh = make(chan struct{})
	e.mu.Unlock()

	ply := e.ctx.NewPlayer(src)
	e.mu.Lock()
	e.ply = ply
	vol := e.volume
	e.mu.Unlock()
	ply.SetVolume(vol)
	ply.Play()

	go e.watch()
	return nil
}

// watch 监测播放结束：源读完（含 CUE 片段）且声卡缓冲排空后触发一次 onEnd。
func (e *AudioEngine) watch() {
	t := time.NewTicker(50 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-e.stopCh:
			return
		case <-t.C:
			e.mu.Lock()
			ply := e.ply
			src := e.src
			e.mu.Unlock()
			if ply == nil || src == nil {
				return
			}
			// 源读完（整曲 EOF 或 CUE 片段结束）且声卡缓冲排空后触发一次 onEnd。
			ended := src.eof.Load() || ply.Err() != nil || src.remainingFrames.Load() == 0
			if ended && !ply.IsPlaying() && ply.BufferedSize() == 0 {
				if e.onEnd != nil {
					e.onEnd()
				}
				return
			}
		}
	}
}

// Position 返回当前播放位置（秒，相对片段起点）。
func (e *AudioEngine) Position() float64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.src == nil {
		return 0
	}
	return e.src.producedSeconds()
}

// Duration 返回当前轨道总时长（秒，相对片段起点）。
func (e *AudioEngine) Duration() float64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.dec == nil {
		return 0
	}
	if e.limitSec >= 0 {
		return e.limitSec
	}
	info := e.dec.Info()
	if info.DurationSec > 0 {
		return info.DurationSec
	}
	return 0
}

// IsPlaying 返回是否正在播放（未暂停且未停止）。
func (e *AudioEngine) IsPlaying() bool {
	e.mu.Lock()
	ply := e.ply
	stopped := e.stopped.Load()
	e.mu.Unlock()
	return !stopped && ply != nil && ply.IsPlaying()
}

// Pause 暂停。
func (e *AudioEngine) Pause() {
	e.mu.Lock()
	ply := e.ply
	e.mu.Unlock()
	if ply != nil {
		ply.Pause()
	}
}

// Resume 继续播放。
func (e *AudioEngine) Resume() {
	e.mu.Lock()
	ply := e.ply
	e.mu.Unlock()
	if ply != nil {
		ply.Play()
	}
}

// TogglePlay 在播放/暂停间切换，返回切换后是否在播放。
func (e *AudioEngine) TogglePlay() bool {
	if e.IsPlaying() {
		e.Pause()
		return false
	}
	e.Resume()
	return true
}

// Seek 跳转到片段内相对秒。
func (e *AudioEngine) Seek(seconds float64) {
	e.mu.Lock()
	dec := e.dec
	src := e.src
	ply := e.ply
	off := e.cueOffset
	limit := e.limitSec
	e.mu.Unlock()
	if dec == nil || src == nil || ply == nil {
		return
	}
	if seconds < 0 {
		seconds = 0
	}

	ply.PauseAndStopReading()
	if err := dec.Seek(float64(off) + seconds); err != nil {
		return
	}
	src.eof.Store(false)
	src.blk, src.pos = 0, 0
	src.producedFrames.Store(int64(seconds * engineSampleRate))
	if limit >= 0 {
		src.remainingFrames.Store(int64((limit - seconds) * engineSampleRate))
	}
	ply.Reset()
	ply.Play()
}

// SetVolume 设置音量（0..1）。
func (e *AudioEngine) SetVolume(v float64) {
	if v < 0 {
		v = 0
	} else if v > 1 {
		v = 1
	}
	e.mu.Lock()
	e.volume = v
	ply := e.ply
	e.mu.Unlock()
	if ply != nil {
		ply.SetVolume(v)
	}
}

// Volume 返回当前音量（0..1）。
func (e *AudioEngine) Volume() float64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.volume
}

// Stop 停止并释放当前解码器。
func (e *AudioEngine) Stop() {
	e.mu.Lock()
	stopCh := e.stopCh
	e.stopCh = nil
	ply := e.ply
	dec := e.dec
	e.ply = nil
	e.dec = nil
	e.src = nil
	e.stopped.Store(true)
	e.mu.Unlock()

	if stopCh != nil {
		close(stopCh)
	}
	if ply != nil {
		ply.PauseAndStopReading()
	}
	if dec != nil {
		dec.Close()
	}
}

// WaveLevels 返回当前频谱各频段幅值（48 根，0..1）。未播放时返回全 0。
func (e *AudioEngine) WaveLevels() []float64 {
	e.mu.Lock()
	sp := e.sp
	e.mu.Unlock()
	if sp == nil {
		z := make([]float64, 48)
		return z
	}
	return sp.WaveLevels()
}

// convertS16ToF32 把 s16 LE 交错 PCM 转成 float32 LE 交错（音量由 oto 控制）。返回写入 f32 的字节数。
func convertS16ToF32(s16, f32 []byte) int {
	n := len(s16) / 2
	need := n * 4
	if len(f32) < need {
		n = len(f32) / 4
		need = n * 4
	}
	for i := 0; i < n; i++ {
		ui := uint16(s16[i*2]) | uint16(s16[i*2+1])<<8
		s := int16(ui)
		v := float32(s) / 32768.0
		u := *(*uint32)(unsafe.Pointer(&v))
		f32[i*4] = byte(u)
		f32[i*4+1] = byte(u >> 8)
		f32[i*4+2] = byte(u >> 16)
		f32[i*4+3] = byte(u >> 24)
	}
	return need
}

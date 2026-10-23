package main

import (
	"errors"
	"fmt"
	"io"
	"os"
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

	// DSP 输出缓冲：EQ 处理 + 速度重采样（可选，nil 时直接透传 f32）
	outF32    []float32 // 重采样输出缓冲
	outBytes  []byte    // outF32 的字节视图，供 Read 拷贝
	outBlk    int       // outBytes 中当前可读字节数
	outPos    int       // outBytes 读取游标
	dsp       *DSP      // 效果处理链（可为 nil）

	remainingFrames atomic.Int64 // 剩余可输出样本帧（双声道）；<0 表示整曲无限制
	producedFrames  atomic.Int64 // 已输出样本帧数，用于进度
	eof             atomic.Bool  // 源已读完（Read 返回 io.EOF）
	dspFlushed      bool         // 曲尾已对 DSP 做过一次 Flush（排空变速链残余）

	spectrum *Spectrum // 频谱分析器（可为 nil）
}

// newS16Reader 构造读取器。limitSec<0 表示整曲无限制；否则为 CUE 片段时长（秒）。
// dsp 可为 nil，表示不做 EQ/速度处理。
func newS16Reader(dec *libav.Decoder, limitSec float64, sp *Spectrum, dsp *DSP) *s16Reader {
	block := 4096 * 2 * 2 // 4096 帧双声道 s16 -> 8192 字节
	r := &s16Reader{
		dec:      dec,
		s16:      make([]byte, block),
		f32:      make([]byte, block*2), // 每 s16 样本转 float32(4B)
		spectrum: sp,
		dsp:      dsp,
	}
	if dsp != nil {
		r.outF32 = make([]float32, block)          // 每 s16 样本(2) -> 最多 1 个 float32
		r.outBytes = unsafe.Slice((*byte)(unsafe.Pointer(&r.outF32[0])), len(r.outF32)*4)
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
	// 先消费已转换缓冲（若有 DSP，先读 outBytes，否则读 f32）
	if r.dsp != nil {
		if r.outBlk > r.outPos {
			n := copy(p, r.outBytes[r.outPos:r.outBlk])
			r.outPos += n
			return n, nil
		}
	} else if r.blk > r.pos {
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
			r.pos = 0

			if r.dsp != nil {
				// 在 float32 域注入 DSP：EQ + 速度重采样
				inF32 := unsafe.Slice((*float32)(unsafe.Pointer(&r.f32[0])), c/4)
				outN := r.dsp.Process(inF32, r.outF32)
				r.outBlk = outN * 4
				r.outPos = 0
				if r.outBlk > 0 {
					n := copy(p, r.outBytes[:r.outBlk])
					r.outPos += n
					return n, nil
				}
				continue // 重采样输出为空（理论上不会），继续读下一块
			}

			r.pos = copy(p, r.f32[:c])
			return r.pos, nil
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				// 源读完：先排空 DSP 变速链内部残余（atempo/WSOLA 缓冲的尾部），再报 EOF
				if r.dsp != nil && !r.dspFlushed {
					r.dspFlushed = true
					if fn := r.dsp.Flush(r.outF32); fn > 0 {
						r.outBlk = fn * 4
						r.outPos = 0
						n := copy(p, r.outBytes[:r.outBlk])
						r.outPos += n
						return n, nil
					}
				}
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
	pf       *prefetcher // 后台预读缓冲（隔离磁盘/CPU 抖动）
	ply      *oto.Player
	cueOffset int64   // 片段在文件内的起始秒（未用 CUE 时为 0）
	limitSec  float64 // CUE 片段时长（秒），<0 表示整曲

	sp *Spectrum // 实时频谱（当前轨道）

	dsp *DSP // 音频效果处理链（EQ + 速度）

	volume float64 // 音量 0..1（受 e.mu 保护）

	stopCh  chan struct{}
	stopped atomic.Bool
	onEnd   func()

	tempFile string // 当前轨道的物化临时文件（压缩包条目）；播放结束/切换时清理
}

func newAudioEngine(onEnd func()) *AudioEngine {
	e := &AudioEngine{onEnd: onEnd, volume: 0.8, dsp: newDSP()}
	return e
}

// ensureContext 惰性创建全局 oto 上下文（固定 44100 立体声 float32）。
// 首次启动时 WASAPI 可能尚未就绪，带 3 次重试。
func (e *AudioEngine) ensureContext() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctx != nil {
		return e.ctx.Err()
	}
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		// 应用用户保存的输出设备偏好（空串 = 跟随系统默认）；指定设备不可用时 oto 内部回退默认设备
		oto.SetRenderDeviceID(loadConfig().AudioDeviceID)
		options := &oto.NewContextOptions{
			SampleRate:      engineSampleRate,
			ChannelCount:    2,
			Format:          oto.FormatFloat32LE,
			ApplicationName: "Orin",
		}
		ctx, ready, err := oto.NewContext(options)
		if err != nil {
			lastErr = fmt.Errorf("oto.NewContext (attempt %d): %w", attempt, err)
			appendLog("ensureContext %s", lastErr.Error())
			time.Sleep(300 * time.Millisecond)
			continue
		}
		// ready channel 带超时，避免 WASAPI 设备枚举卡死
		select {
		case <-ready:
		case <-time.After(2 * time.Second):
			lastErr = fmt.Errorf("oto context ready timeout (attempt %d)", attempt)
			appendLog("ensureContext %s", lastErr.Error())
			time.Sleep(300 * time.Millisecond)
			continue
		}
		if err := ctx.Err(); err != nil {
			lastErr = fmt.Errorf("oto context err after ready (attempt %d): %w", attempt, err)
			appendLog("ensureContext %s", lastErr.Error())
			time.Sleep(300 * time.Millisecond)
			continue
		}
		e.ctx = ctx
		appendLog("ensureContext OK (attempt %d)", attempt)
		return nil
	}
	return lastErr
}

// SetTempFile 登记当前轨道对应的物化临时文件路径（压缩包条目的解压产物）。
// 该文件会在下一次 Load 或 Stop（解码器关闭后）时被删除。
func (e *AudioEngine) SetTempFile(path string) {
	e.mu.Lock()
	e.tempFile = path
	e.mu.Unlock()
}

// Load 打开文件为当前轨道并开始播放。cueOffset/cueEnd 为片段在文件内的起始/结束秒
// （未用 CUE 时均为 0），Limit 即片段时长。
func (e *AudioEngine) Load(path string, cueOffset, cueEnd int64) error {
	e.Stop()

	if !libav.Enabled() {
		err := errors.New("libav 不可用：缺少 FFmpeg 动态库")
		appendLog("Load: %v (path=%s)", err, path)
		return err
	}
	if err := e.ensureContext(); err != nil {
		appendLog("Load ensureContext fail: %v (path=%s)", err, path)
		return err
	}

	dec, err := libav.Open(path)
	if err != nil {
		appendLog("Load libav.Open fail: %v (path=%s)", err, path)
		return err
	}
	if cueOffset > 0 {
		if err := dec.Seek(float64(cueOffset)); err != nil {
			dec.Close()
			appendLog("Load dec.Seek fail: %v (path=%s)", err, path)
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
	e.dsp.Reset() // 新轨道：清空滤波器与重采样状态
	src := newS16Reader(dec, limit, nil, e.dsp) // 频谱改由预读器消费侧喂入（与声音同步）

	e.mu.Lock()
	e.dec = dec
	e.src = src
	e.cueOffset = cueOffset
	e.limitSec = limit
	e.stopped.Store(false)
	e.stopCh = make(chan struct{})
	pf := newPrefetcher(src, e.sp, e.stopCh)
	e.pf = pf
	e.mu.Unlock()

	ply := e.ctx.NewPlayer(pf)
	e.mu.Lock()
	e.ply = ply
	vol := e.volume
	e.mu.Unlock()
	ply.SetVolume(vol)
	// oto 播放器默认有约 0.5s 的内部缓冲（mux 层）用于防破音，这会让以“已解码
	// 帧数”计的频谱/进度位置比实际听到的声音提前约 0.5s。这里把该内部缓冲压缩到
	// 约 100ms，使波形抢先量降到接近无感（同时保留足够余量避免破音）。
	// 44100Hz * 2ch * 4B(float32) * 0.1s = 35280 字节。
	ply.SetBufferSize(35280)
	ply.Play()
	UpdateThumbbarPlayState(true)

	goSafe(e.watch)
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
			pf := e.pf
			e.mu.Unlock()
			if ply == nil || pf == nil {
				return
			}
			// 源读完（整曲 EOF 或 CUE 片段结束）且声卡缓冲排空后触发一次 onEnd。
			ended := pf.eof.Load() || ply.Err() != nil
			if ended && !ply.IsPlaying() && ply.BufferedSize() == 0 {
				if e.onEnd != nil {
					e.onEnd()
				}
				return
			}
		}
	}
}

// Position 返回当前播放位置（秒，相对片段起点）。按消费侧统计，与听到的声音同步。
func (e *AudioEngine) Position() float64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.pf == nil {
		return 0
	}
	return e.pf.producedSeconds()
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
	UpdateThumbbarPlayState(false)
}

// Resume 继续播放。
func (e *AudioEngine) Resume() {
	e.mu.Lock()
	ply := e.ply
	e.mu.Unlock()
	if ply != nil {
		ply.Play()
	}
	UpdateThumbbarPlayState(true)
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
	pf := e.pf
	ply := e.ply
	off := e.cueOffset
	limit := e.limitSec
	e.mu.Unlock()
	if dec == nil || src == nil || pf == nil || ply == nil {
		return
	}
	if seconds < 0 {
		seconds = 0
	}

	ply.PauseAndStopReading()
	// 暂停预读生产（确认生产者不在解码器内），再动解码器，避免数据竞争
	pf.pause()
	src.eof.Store(false)
	src.blk, src.pos = 0, 0
	src.outBlk, src.outPos = 0, 0
	src.dspFlushed = false
	pf.drain() // 丢弃旧位置的预读数据
	if err := dec.Seek(float64(off) + seconds); err != nil {
		pf.resume()
		return
	}
	e.dsp.Reset() // Seek 后清空滤波器与重采样中间状态
	frames := int64(seconds * engineSampleRate)
	src.producedFrames.Store(frames)
	pf.resetConsumer(frames)
	if limit >= 0 {
		src.remainingFrames.Store(int64((limit - seconds) * engineSampleRate))
	}
	pf.resume()
	ply.Reset()
	ply.Play()
}

// SetEQ 设置 10 段图形均衡器增益（dB，-12..+12），作用于当前及后续播放。
func (e *AudioEngine) SetEQ(g [dspBandCount]float64) {
	e.dsp.SetEQ(g)
}

// SetTone 设置三段 tone 均衡器增益（dB，-12..+12），旋钮独立调节。
func (e *AudioEngine) SetTone(low, mid, high float64) {
	e.dsp.SetTone(low, mid, high)
}

// SetSpeed 设置播放速度/倍率（0.5x..2.0x，变速不变调）。
func (e *AudioEngine) SetSpeed(tempo float64) {
	e.dsp.SetTempo(tempo)
}

// SetPitch 设置变调（半音，-12..+12，变调不变速）。
func (e *AudioEngine) SetPitch(pitch int) {
	e.dsp.SetPitch(pitch)
}

// EQ 返回当前 10 段图形 EQ 增益（dB）。
func (e *AudioEngine) EQ() [dspBandCount]float64 {
	return e.dsp.EQ()
}

// Tone 返回当前三段 tone 增益（dB）。
func (e *AudioEngine) Tone() (lo, mo, hi float64) {
	return e.dsp.Tone()
}

// SetEQMode 设置 EQ 模式开关：true=图形EQ生效（tone 失效），false=tone 生效（图形EQ失效）。
func (e *AudioEngine) SetEQMode(on bool) {
	e.dsp.SetEQMode(on)
}

// EQMode 返回当前 EQ 模式开关状态。
func (e *AudioEngine) EQMode() bool {
	return e.dsp.EQMode()
}

// Tempo 返回当前速度倍率。
func (e *AudioEngine) Tempo() float64 {
	return e.dsp.Tempo()
}

// Pitch 返回当前变调半音数。
func (e *AudioEngine) Pitch() int {
	return e.dsp.Pitch()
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

// Stop 停止并释放当前解码器（同时清理物化的临时文件，若有）。
func (e *AudioEngine) Stop() {
	e.mu.Lock()
	stopCh := e.stopCh
	e.stopCh = nil
	ply := e.ply
	dec := e.dec
	tempFile := e.tempFile
	e.ply = nil
	e.dec = nil
	e.src = nil
	e.pf = nil
	e.tempFile = ""
	e.stopped.Store(true)
	e.mu.Unlock()

	if stopCh != nil {
		close(stopCh)
	}
	if ply != nil {
		ply.PauseAndStopReading()
	}
	if dec != nil {
		dec.Close() // 先关闭解码器，确保文件句柄释放，Windows 下删除临时文件才不会失败
	}
	if tempFile != "" {
		if err := os.Remove(tempFile); err != nil {
			appendLog("Stop: remove temp file %q: %v", tempFile, err)
		}
	}
	UpdateThumbbarPlayState(false)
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

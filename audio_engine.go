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

	"github.com/wailsapp/wails/v3/pkg/application"

	"orin-player/libav"
)

// 默认输出采样率；实际输出率由设置决定（0=原采样率，或固定重采样率）。
const defaultSampleRate = libav.OutSampleRate

// dsdPcmCeiling 是 DSD 转 PCM 时的输出采样率上限（业界普遍支持的标准档）。
// FFmpeg 的 DSD 解码器输出的是 byte-aligned 伪采样率（DSD64=352.8k、DSD128=705.6k、
// DSD256=1411.2k、DSD512=2822.4k），这些畸形速率绝大多数声卡/DAC 并不支持。
// 若直接拿它去开声音设备，WASAPI 会强行降级（往往一降到底到 44.1/48k）或触发驱动
// 欠载/抖动产生电流声。因此这里把所有"原采样率"模式下的 DSD 输出率钳制到标准档
// 384kHz（Almost all DACs support this），由声卡/独占直通或 WASAPI SRC 正常处理，
// 既保高采样率、又不爆音。DSD64（352.8k）本身低于/等于 384k，不受影响。
const dsdPcmCeiling = 384000

// targetSampleRate 决定当前轨道的输出采样率：设置 OutputSampleRate 为 0（原采样率）
// 时用源文件采样率，否则用设置的固定重采样率。原采样率模式下，DSD 的 byte-aligned
// 伪采样率会被钳制到 dsdPcmCeiling 以内的标准档，避免以畸形速率打开声音设备。
func targetSampleRate(srcRate int) int {
	if rate := loadConfig().OutputSampleRate; rate > 0 {
		return rate
	}
	if srcRate > dsdPcmCeiling {
		return dsdPcmCeiling
	}
	return srcRate
}

// f32Reader 直接透传 libav 解码出的 float32 LE 立体声 PCM（oto 期望的格式），
// 并支持 CUE 片段时间上限（remainingFrames 计数）。效果链（EQ/变调/变速）与频谱
// 统计都在预读器消费侧完成（见 prefetch.go），这里只负责解码数据的缓冲与帧计数。
// 它作为 io.Reader 被后台预读协程调用。
type f32Reader struct {
	dec *libav.Decoder
	buf []byte // 一块 float32 输入缓冲（decoder 已输出 float32）
	blk int    // buf 中当前可读字节数
	pos int    // buf 读取游标

	remainingFrames atomic.Int64 // 剩余可输出样本帧（双声道）；<0 表示整曲无限制
	producedFrames  atomic.Int64 // 已输出样本帧数（seek 复位用）
	eof             atomic.Bool  // 源已读完（Read 返回 io.EOF）
	sampleRate      int          // 输出采样率（用于帧数<->秒换算）
}

// newF32Reader 构造读取器。limitSec<0 表示整曲无限制；否则为 CUE 片段时长（秒）。
func newF32Reader(dec *libav.Decoder, limitSec float64, sampleRate int) *f32Reader {
	block := 4096 * 2 * 4 // 4096 帧双声道 float32 -> 32768 字节
	r := &f32Reader{
		dec:        dec,
		buf:        make([]byte, block),
		sampleRate: sampleRate,
	}
	if limitSec >= 0 {
		r.remainingFrames.Store(int64(limitSec * float64(sampleRate)))
	} else {
		r.remainingFrames.Store(-1)
	}
	return r
}

// Read 填充 float32 LE 交错立体声。数据耗尽后返回 io.EOF。
func (r *f32Reader) Read(p []byte) (int, error) {
	if r.blk > r.pos {
		n := copy(p, r.buf[r.pos:r.blk])
		r.pos += n
		return n, nil
	}

	// 需要从解码器读新的一批 float32
	for {
		n, err := r.dec.ReadInto(unsafe.Pointer(&r.buf[0]), len(r.buf))
		if n > 0 {
			frames := n / 2 / 4 // float32 字节 -> 帧(双声道)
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
			byteFrames := frames * 2 * 4 // 帧数 -> float32 字节数
			r.producedFrames.Add(int64(frames))
			r.blk = byteFrames
			r.pos = copy(p, r.buf[:byteFrames])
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

// AudioEngine 采用 foobar 式架构：libav 解码任意格式 -> float32，经 oto 直送声卡。
// 完全不依赖浏览器 <audio> 与 ffmpeg.exe，实现无损播放。
type AudioEngine struct {
	// opMu 串行化 Load/Stop/Seek 这类会重建解码器与播放器的操作。
	// 前端存在"Play 后立刻 Seek"（恢复上次播放）以及连点/双击造成的并发调用，
	// 若两个 Load 交错执行，会出现两条预读链同时读写同一 DSP/滤镜图、旧播放器
	// 未被真正停读等状态，属于闪退的高危路径。
	opMu sync.Mutex

	mu sync.Mutex

	// (ctx 字段已移除：改用 ply *maPlayer 承载输出设备)
	sampleRate int    // 当前输出采样率（对应 e.ply 的设备率；0 表示尚未创建）
	exclusive  bool   // 当前输出设备是否为 WASAPI 独占模式
	deviceID   string // 当前输出设备 ID（空串 = 系统默认）

	dec      *libav.Decoder
	src      *f32Reader
	pf       *prefetcher // 后台预读缓冲（隔离磁盘/CPU 抖动）
	ply      *maPlayer   // 基于 miniaudio 的 WASAPI 播放器（替代 oto.Player）
	cueOffset int64   // 片段在文件内的起始秒（未用 CUE 时为 0）
	cueEnd    int64   // 片段在文件内的结束秒（未用 CUE 时为 0）
	limitSec  float64 // CUE 片段时长（秒），<0 表示整曲
	curPath   string  // 当前加载的文件路径（供 Reload 复用）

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

// ensureContext 记录并校验本次播放所需的输出配置（采样率 + 设备 + 独占模式）。
// 实际设备创建延后到 loadLocked（maPlayer 与当前轨道的预读链绑定）。
//
// 输出模式按当前设备的 per-device 偏好决定（配置 audioExclusive[deviceID]）。
// 请求独占但设备初始化失败（被占用 / 采样率不支持）时，自动降级回共享模式，
// 置回持久化偏好并向前端发出 audio-mode-degraded 事件。实际生效的模式记录在
// e.exclusive（共享=false / 独占=true），由 ExclusiveActive 上报。
func (e *AudioEngine) ensureContext(sampleRate int) error {
	cfg := loadConfig()
	deviceID := cfg.AudioDeviceID
	wantExclusive := cfg.AudioExclusive[deviceID]
	fmt.Fprintf(os.Stderr, "[wasapi-dbg] ensureContext sr=%d device=%q wantExclusive=%t\n", sampleRate, deviceID, wantExclusive)

	e.mu.Lock()
	if e.ply != nil && e.sampleRate == sampleRate {
		e.exclusive = wantExclusive
		e.deviceID = deviceID
		e.mu.Unlock()
		// 已有活动设备且采样率一致：无需重建，交还上层校验。
		return nil
	}
	e.exclusive = wantExclusive
	e.deviceID = deviceID
	e.sampleRate = sampleRate
	e.mu.Unlock()

	// 无活动播放器：做一次临时探测，验证该设备/采样率/独占组合是否能真正打开。
	// 若独占不可用则本次降级回共享并向上抛 degraded 事件（便于 UI 提示）。注意
	// 绝不写盘翻转用户偏好——那会因一次瞬时失败（如设备正被别家独占）永久破坏
	// 「per-device 记忆独占」的设置，导致每次重开都回到共享。
	if wantExclusive {
		if err := probeDevice(deviceID, sampleRate, 1); err != nil {
			appendLog("ensureContext: WASAPI 独占探测失败(%v)，本次降级回共享", err)
			if application.Get() != nil {
				application.Get().Event.Emit("audio-mode-degraded", map[string]any{
					"deviceId": deviceID,
					"reason":   err.Error(),
				})
			}
			e.mu.Lock()
			e.exclusive = false
			e.mu.Unlock()
		}
	}
	return nil
}

// probeDevice 创建并立即释放一个最小 WASAPI 设备，验证目标设备/采样率/独占模式
// 能否真正打开（独占被占用或不支持时返回错误）。数据回调以 finiteEmptyReader
// 提供静音，只关心设备能否打开，不关心数据。
func probeDevice(deviceID string, sampleRate, exclusive int) error {
	p, err := NewMaPlayer(finiteEmptyReader{}, sampleRate, 2, 512, deviceID, exclusive != 0, false)
	if err != nil {
		return err
	}
	p.Close()
	return nil
}

// finiteEmptyReader 提供无限静音数据（probe 用，never EOF，回调读到即得静音样本）。
type finiteEmptyReader struct{}

func (finiteEmptyReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

// ExclusiveActive 返回当前输出上下文是否为 WASAPI 独占模式。
func (e *AudioEngine) ExclusiveActive() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.exclusive
}

// HasActiveContext 报告当前是否存在活动的播放设备（正在播放或已就绪）。
// 用于 SetAudioMode 分流：有活动设备走 Reload 重建，没有才走临时探测。
func (e *AudioEngine) HasActiveContext() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.ply != nil
}

// HasTrack 报告当前是否真正载入了曲目（dec != nil）。与 HasActiveContext 不同：
// 「记住播放状态」预加载时可能已有 oto 上下文但并无曲目（dec == nil）。
// SetAudioMode 需依据是否真有曲目来决定走 Reload（有曲目）还是强制重建（无曲目）。
func (e *AudioEngine) HasTrack() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.dec != nil
}

// RecreateForMode 在不依赖已载入曲目的前提下，强制以最新配置（采样率 + 独占偏好）
// 校验输出能力（用于设置面板切换共享/独占模式，即使处于「预加载但未播放」状态也真正生效）。
// 返回实际生效的独占状态与错误。ensureContext 内部已处理独占失败降级回共享并自愈持久化偏好。
func (e *AudioEngine) RecreateForMode() (bool, error) {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	e.mu.Lock()
	e.sampleRate = 0 // 强制 ensureContext 走重新校验，不受旧率缓存影响
	e.mu.Unlock()
	rate := targetSampleRate(0)
	if rate <= 0 {
		rate = defaultSampleRate
	}
	if err := e.ensureContext(rate); err != nil {
		return false, err
	}
	return e.ExclusiveActive(), nil
}

// ProbeExclusive 在不依赖播放状态的前提下，探测指定输出设备是否能以给定采样率
// 建立 WASAPI 独占上下文。用于设置面板「共享/独占」切换：即使当前没有曲目在放，
// 也能立刻返回真实可用性，避免误报「不支持」。
//
// 通过临时创建并立即释放一个独占播放设备检测（probeDevice）。若已有活动的播放设备
// （正在播放），则不再强行探测，直接返回当前实际状态。
func (e *AudioEngine) ProbeExclusive(deviceID string, sampleRate int) (bool, error) {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	e.mu.Lock()
	already := e.ply != nil
	e.mu.Unlock()
	if already {
		// 正在播放：独占可用性已在 ensureContext/Load 建立时确定
		return e.ExclusiveActive(), nil
	}

	fmt.Fprintf(os.Stderr, "[wasapi-dbg] ProbeExclusive enter sr=%d device=%q\n", sampleRate, deviceID)
	if err := probeDevice(deviceID, sampleRate, 1); err != nil {
		fmt.Fprintf(os.Stderr, "[wasapi-dbg] ProbeExclusive FAIL: %v\n", err)
		appendLog("ProbeExclusive: exclusive open failed (sr=%d): %v", sampleRate, err)
		return false, err
	}
	fmt.Fprintf(os.Stderr, "[wasapi-dbg] ProbeExclusive OK sr=%d\n", sampleRate)
	appendLog("ProbeExclusive: OK (sr=%d, device=%q)", sampleRate, deviceID)
	return true, nil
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
	e.opMu.Lock()
	defer e.opMu.Unlock()
	return e.loadLocked(path, cueOffset, cueEnd)
}

// loadLocked 与 Load 相同，但要求调用方已持有 opMu（Reload 内部复用）。
func (e *AudioEngine) loadLocked(path string, cueOffset, cueEnd int64) error {
	e.stopLocked()

	if !libav.Enabled() {
		err := errors.New("libav 不可用：缺少 FFmpeg 动态库")
		appendLog("Load: %v (path=%s)", err, path)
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

	// 决定输出采样率：原采样率模式用文件原始率，否则用设置的固定重采样率。
	// 注意必须用 SourceSampleRate（swr 实际输入的 byte-aligned 速率）而不是
	// Info().SampleRate——后者对 DSD 已乘 8/32 还原为原生速率，不能用作重采样目标。
	srcRate := dec.SourceSampleRate()
	if srcRate <= 0 {
		srcRate = defaultSampleRate
	}
	outRate := targetSampleRate(srcRate)
	dec.SetOutputSampleRate(outRate)
	if err := e.ensureContext(outRate); err != nil {
		dec.Close()
		appendLog("Load ensureContext fail: %v (path=%s)", err, path)
		return err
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
	e.dsp.SetSampleRate(outRate)
	e.dsp.Reset() // 新轨道：清空滤波器与重采样状态
	if e.sp != nil {
		e.sp.SetSampleRate(outRate)
	}
	src := newF32Reader(dec, limit, outRate) // 效果链与频谱都在预读器消费侧处理

	e.mu.Lock()
	e.dec = dec
	e.src = src
	e.cueOffset = cueOffset
	e.cueEnd = cueEnd
	e.limitSec = limit
	e.curPath = path
	e.stopped.Store(false)
	stopCh := make(chan struct{})
	e.stopCh = stopCh
	pf := newPrefetcher(src, e.sp, stopCh, e.dsp)
	e.pf = pf
	e.mu.Unlock()

	// 创建基于 miniaudio 的 WASAPI 播放器（与当前轨道的预读链绑定）。
	// 内部缓冲按用户设置的缓冲毫秒数计算（样本数 = 采样率*2ch*sec）。默认 300ms，兼顾
	// 频谱/进度抢先量与防破音；大缓冲对驱动不稳的声卡（如板载 Realtek 独占）防欠载。
	cfg2 := loadConfig()
	bufferMs := cfg2.AudioBufferMs
	if bufferMs <= 0 {
		bufferMs = 300
	}
	bufSamples := outRate * 2 * bufferMs / 1000
	// 大缓冲（>=200ms）时用保守 WASAPI 性能配置，缓解独占模式下的“速度慢/颤抖”。
	conservative := bufferMs >= 200 && e.exclusive
	ply, err := NewMaPlayer(pf, outRate, 2, bufSamples, cfg2.AudioDeviceID, e.exclusive, conservative)
	if err != nil {
		// 设备创建失败（可能被其他程序独占 / 采样率不支持）：清理已建立的预读链并转错误。
		if stopCh != nil {
			close(stopCh)
		}
		dec.Close()
		e.mu.Lock()
		e.dec = nil
		e.src = nil
		e.pf = nil
		e.ply = nil
		e.stopCh = nil // 已 close，必须清空，否则下次 stopLocked 会对同一 channel 再次 close 而 panic
		e.mu.Unlock()
		appendLog("Load NewMaPlayer fail: %v (path=%s)", err, path)
		return fmt.Errorf("打开音频设备失败: %v", err)
	}
	e.mu.Lock()
	e.ply = ply
	vol := e.volume
	e.mu.Unlock()
	ply.SetVolume(vol)
	ply.Play()
	UpdateThumbbarPlayState(true)

	// 每个播放器只监视自己这一条轨道：stopCh/ply/pf 全部按值捕获。
	// 否则换轨后旧 watch 会读到引擎里新轨道的字段，导致同一曲终触发两次 onEnd
	// （前端于是连发两个 Load，两条预读链同时操作同一 DSP/滤镜图）。
	goSafe(func() { e.watch(stopCh, pf, ply) })
	return nil
}

// watch 监测播放结束：源读完（含 CUE 片段）且声卡缓冲排空后触发一次 onEnd。
func (e *AudioEngine) watch(stopCh <-chan struct{}, pf *prefetcher, ply *maPlayer) {
	t := time.NewTicker(50 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-t.C:
			// 引擎已经换到别的轨道：本 watch 使命结束，避免误判与重复触发。
			e.mu.Lock()
			same := e.pf == pf && e.ply == ply
			e.mu.Unlock()
			if !same {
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
	e.opMu.Lock()
	defer e.opMu.Unlock()
	e.seekLocked(seconds)
}

// seekLocked 与 Seek 相同，但要求调用方已持有 opMu（Reload 内部复用）。
func (e *AudioEngine) seekLocked(seconds float64) {
	e.mu.Lock()
	dec := e.dec
	src := e.src
	pf := e.pf
	ply := e.ply
	off := e.cueOffset
	limit := e.limitSec
	sr := e.sampleRate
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
	pf.drain() // 丢弃旧位置的预读数据
	if err := dec.Seek(float64(off) + seconds); err != nil {
		pf.resume()
		return
	}
	e.dsp.Reset() // Seek 后清空滤波器与重采样中间状态
	if sr <= 0 {
		sr = defaultSampleRate
	}
	frames := int64(seconds * float64(sr))
	src.producedFrames.Store(frames)
	pf.resetConsumer(frames)
	if limit >= 0 {
		src.remainingFrames.Store(int64((limit - seconds) * float64(sr)))
	}
	if pf.finished() {
		// 预读协程已经读到底（曲终，或预读已越过末尾）：它的队列已关闭、不再产出，
		// 必须重建队列并从这个新位置重新开始生产，否则跳回去会变成静音。
		pf.restart()
	} else {
		pf.resume()
	}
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
	e.opMu.Lock()
	defer e.opMu.Unlock()
	e.stopLocked()
}

// stopLocked 与 Stop 相同，但要求调用方已持有 opMu（Load 内部复用）。
func (e *AudioEngine) stopLocked() {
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
		// 必须完整释放设备（maPlayer.Close 会 Stop+Uninit 并释放 WASAPI 独占端点）。
		// 若只 PauseAndStopReading,旧独占会话仍占着设备,下一首的 ensureContext 探测
		// 打开独占会失败而被降级回共享(表现为"独占只能播放一首,之后无法播放")。
		ply.Close()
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

// Reload 用最新设置（如输出采样率）重载当前轨道并从当前进度续播，使设置立即生效。
// 压缩包条目（物化临时文件）无法原地重载，直接跳过（下次切歌生效）。
func (e *AudioEngine) Reload() error {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	if e.dec == nil || e.curPath == "" || e.tempFile != "" {
		return nil
	}
	pos := e.Position()
	playing := e.IsPlaying()
	cueOffset := e.cueOffset
	cueEnd := e.cueEnd
	path := e.curPath
	e.stopLocked()
	// 强制按最新设置重建输出上下文（含共享/独占模式切换）。否则 ensureContext 会因
	// 「同采样率已有上下文」的缓存短路直接复用旧的共享上下文，导致切独占不生效
	// （表现为正在播放时选独占永远提示"不支持"）。
	e.mu.Lock()
	e.sampleRate = 0
	e.mu.Unlock()
	if err := e.loadLocked(path, cueOffset, cueEnd); err != nil {
		return err
	}
	if pos > 0 {
		e.seekLocked(pos)
	}
	if !playing {
		// loadLocked 末尾已 ply.Play()；原状态为暂停则恢复暂停
		e.mu.Lock()
		ply := e.ply
		e.mu.Unlock()
		if ply != nil {
			ply.Pause()
		}
		UpdateThumbbarPlayState(false)
	}
	return nil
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

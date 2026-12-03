//go:build cgo

package main

// ma_player.go — miniaudio (malgo) WASAPI 输出驱动，替代 oto 输出层。
//
// 与旧 oto 输出的差异：
//   - 成熟库 miniaudio 内置对 WASAPI 共享/独占、两阶段初始化、事件渲染、
//     设备枚举、原生位深/采样率直通（NoAutoConvertSRC）的完整处理，
//     避免手写 WASAPI 补丁时反复出现的共性异常。
//   - 采用回调式（ma_data_callback）拉取音频：回调线程从 src(io.Reader)
//     拉取 float32 LE 立体声，填充分段缓冲后拷入设备输出，应用音量。
//
// 本类型提供与 audio_engine 所需一致的拉取式播放器方法面。

import (
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"
	"unicode/utf16"

	"github.com/gen2brain/malgo"
)

// maEndError 表示播放到达源末尾且缓冲排空（与 oto 停止语义一致）。
var maEndError = errors.New("ma: end of stream")

// maPlayer 是一个基于 miniaudio 的拉取式播放器。
type maPlayer struct {
	mu sync.Mutex

	ctx *malgo.AllocatedContext
	dev *malgo.Device

	src io.Reader // float32 LE 交错立体声源（prefetcher）

	// pending 保存已从 src 拉出、尚未送入设备缓冲的 float32 样本（交错）。
	// miniaudio 回调以硬件节奏消费；src.Read 可能整块返回，靠 pending 解耦。
	pending    []float32
	pendingPos int
	maxPending int // 内部缓冲样本数上限
	ended      bool
	sawEOF     bool
	stopped    bool

	volume float64 // 0..1，回调中应用（帧级）

	// consuming 表示设备数据回调是否应从 src 拉取。PauseAndStopReading 置 false
	// （此时回调填静音并停止消费 src）；Play/Reset 后置 true。
	paused    atomic.Bool // 暂停：输出静音，不拉 src
	consuming atomic.Bool // 是否允许从 src 拉取
}

// boundBuf 计算缓冲样本数上限：rate * ch * sec。
func boundBuf(sampleCount int) int {
	return sampleCount
}

// NewMaPlayer 打开一个 WASAPI 播放设备。
//
//	src            音频源（float32 LE 交错立体声）
//	sampleRate     目标采样率
//	channels       声道数（2）
//	maxBufSamples  内部缓冲样本数上限（= rate*ch*sec）
//	deviceID       目标设备端点 ID（UTF-8）；空串 = 系统默认设备（仅 Windows 有效）
//	exclusive      true=Windows WASAPI 独占模式（绕过系统混音器，原生采样率直通）；
//	               非 Windows 平台无 WASAPI 独占概念，此参数被忽略（始终用系统默认后端）
//	conservative   true=保守性能配置（更大设备周期，驱动不稳的声卡如板载 Realtek
//	               独占时易欠载“速度慢/颤抖”，保守配置可明显缓解）
func NewMaPlayer(src io.Reader, sampleRate, channels, maxBufSamples int, deviceID string, exclusive bool, conservative bool) (*maPlayer, error) {
	// 按平台选择后端列表：Windows 用 WASAPI；macOS 用 CoreAudio；
	// Linux 依次尝试 PulseAudio → ALSA（任一可用即被选中，真实输出，绝非 Null 静音后端）。
	backends := backendsForOS()
	ctx, err := malgo.InitContext(backends, malgo.ContextConfig{}, nil)
	if err != nil {
		return nil, fmt.Errorf("ma: InitContext (backends=%v): %w", backends, err)
	}

	cfg := malgo.DefaultDeviceConfig(malgo.Playback)
	cfg.Playback.Format = malgo.FormatF32
	cfg.Playback.Channels = uint32(channels)
	cfg.SampleRate = uint32(sampleRate)
	if conservative {
		// 保守配置：请求更大的 WASAPI 设备周期，给慢/抖动的驱动留余量，减少 underrun。
		cfg.PerformanceProfile = malgo.Conservative
	} else {
		cfg.PerformanceProfile = malgo.LowLatency
	}

	// 设备 ID 指定与 WASAPI 共享/独占直通仅在 Windows 有效；其他平台用系统默认设备。
	if runtime.GOOS == "windows" && deviceID != "" {
		id, ierr := endpointIDToDeviceID(deviceID)
		if ierr != nil {
			ctx.Uninit()
			ctx.Free()
			return nil, ierr
		}
		cfg.Playback.DeviceID = unsafe.Pointer(&id)

		if exclusive {
			cfg.Playback.ShareMode = malgo.Exclusive
			// 关键：禁止 miniaudio/WASAPI 自动重采样，实现 bit-exact 直通（foobar2000 WASAPI 同款）。
			cfg.Wasapi.NoAutoConvertSRC = 1
			cfg.Wasapi.NoDefaultQualitySRC = 1
		}
	}

	p := &maPlayer{
		ctx:        ctx,
		src:        src,
		volume:     1.0,
		maxPending: maxBufSamples,
	}
	p.consuming.Store(true)

	var initErr error
	callbacks := malgo.DeviceCallbacks{
		Data: func(pOutputSample, _ []byte, framecount uint32) {
			initErr = p.onData(pOutputSample, framecount, channels)
		},
	}

	dev, err := malgo.InitDevice(ctx.Context, cfg, callbacks)
	if err != nil {
		ctx.Uninit()
		ctx.Free()
		return nil, fmt.Errorf("ma: InitDevice (exclusive=%t, sr=%d): %w", exclusive, sampleRate, err)
	}
	p.dev = dev

	if err := dev.Start(); err != nil {
		dev.Uninit()
		ctx.Uninit()
		ctx.Free()
		return nil, fmt.Errorf("ma: device.Start (exclusive=%t, sr=%d): %w", exclusive, sampleRate, err)
	}
	_ = initErr
	// 输出链路监测：打印设备初始化后真正协商的采样率/声道。
	// 即使请求 sampleRate，若底层/WASAPI 因不支持而 fallback，这里会如实反映实际输出率。
	// PlaybackInternalSampleRate 是与 WASAPI 后端真正协商、送往设备的采样率（区别于
	// SampleRate() 的请求值，后者在独占 NoAutoConvertSRC 下才严格等于实际输出率）。
	appendLog("[wasapi-out] requested sr=%d exclusive=%t -> dev.SampleRate=%d internal=%d ch=%d",
		sampleRate, exclusive, dev.SampleRate(), dev.PlaybackInternalSampleRate(), dev.PlaybackChannels())
	return p, nil
}

// backendsForOS 返回当前平台应使用的 miniaudio 后端候选列表。
// Windows 用 WASAPI；macOS 用 CoreAudio；Linux 传 [PulseAudio, ALSA]（注意：不能传
// BackendNull——那是静音虚拟后端，设备能启动、进度照走但不产生任何声音，会表现为
// "能播放但听不到声音"）。miniaudio 会按列表先后顺序选第一个可用的后端。
func backendsForOS() []malgo.Backend {
	switch runtime.GOOS {
	case "windows":
		return []malgo.Backend{malgo.BackendWasapi}
	case "darwin":
		return []malgo.Backend{malgo.BackendCoreaudio}
	default: // Linux 等
		return []malgo.Backend{malgo.BackendPulseaudio, malgo.BackendAlsa}
	}
}

// endpointIDToDeviceID 把 WASAPI 端点 ID 字符串（UTF-8，如 "{0.0.0.00000000}.{...}"）
// 转换为 malgo 的 ma_device_id（WASAPI 下为 wchar_t[64] UTF-16 字符串）。
func endpointIDToDeviceID(id string) (malgo.DeviceID, error) {
	var out malgo.DeviceID
	u16 := utf16.Encode([]rune(id)) // WASAPI 设备 ID：UTF-16 存储于 ma_device_id.wasapi(wchar_t[64])
	if len(u16)*2 >= len(out) {
		return out, fmt.Errorf("ma: device id too long: %q", id)
	}
	for i, c := range u16 {
		out[i*2] = byte(c)
		out[i*2+1] = byte(c >> 8)
	}
	// 以空终止符结尾（UTF-16 NUL）
	out[len(u16)*2] = 0
	out[len(u16)*2+1] = 0
	return out, nil
}

// onData 是 miniaudio 数据回调（运行在 miniaudio 内部线程）。
func (p *maPlayer) onData(pOut []byte, framecount uint32, channels int) error {
	total := int(framecount) * channels
	outF := asFloat32(pOut)
	if len(outF) < total {
		total = len(outF)
	}
	// 默认静音
	for i := 0; i < total; i++ {
		outF[i] = 0
	}

	if !p.consuming.Load() || p.paused.Load() {
		return nil
	}

	filled := 0
	for filled < total {
		p.mu.Lock()
		avail := len(p.pending) - p.pendingPos
		if avail <= 0 {
			p.mu.Unlock()
			if err := p.fill(); err != nil {
				break // 源结束/出错：剩余静音
			}
			continue
		}
		n := copy(outF[filled:], p.pending[p.pendingPos:p.pendingPos+avail])
		p.pendingPos += n
		p.mu.Unlock()
		filled += n
	}

	// 滑动窗口：消费后压缩 pending
	p.mu.Lock()
	if p.pendingPos > 0 {
		remain := p.pending[p.pendingPos:]
		p.pending = append(p.pending[:0], remain...)
		p.pendingPos = 0
	}
	// 结束判定：源已 EOF 且 pending 耗尽，本次未能填满 -> 播放到达末尾
	if filled < total && p.sawEOF && len(p.pending) == 0 {
		p.ended = true
	}
	p.mu.Unlock()

	// 应用音量
	if p.volume != 1.0 {
		for i := 0; i < filled; i++ {
			outF[i] *= float32(p.volume)
		}
	}
	return nil
}

// fill 从 src 读取一批样本进入 pending。
func (p *maPlayer) fill() error {
	scratchBytes := make([]byte, 4096*2*4) // 4096 帧双声道 f32 = 32768 B
	n, err := p.src.Read(scratchBytes)
	if n > 0 {
		f := asFloat32(scratchBytes[:n])
		p.mu.Lock()
		p.pending = append(p.pending, f...)
		p.mu.Unlock()
	}
	if err != nil {
		if errors.Is(err, io.EOF) {
			p.sawEOF = true
		}
		return err
	}
	return nil
}

func asFloat32(b []byte) []float32 {
	if len(b) == 0 {
		return nil
	}
	return unsafe.Slice((*float32)(unsafe.Pointer(&b[0])), len(b)/4)
}

// --- 与 audio_engine 对接的方法面 ---

// SetVolume 设置音量 0..1。
func (p *maPlayer) SetVolume(v float64) {
	p.mu.Lock()
	p.volume = v
	p.mu.Unlock()
}

// SetBufferSize 设置内部缓冲样本数上限。
func (p *maPlayer) SetBufferSize(n int) {
	p.mu.Lock()
	p.maxPending = n
	p.mu.Unlock()
}

// Play 开始/继续播放。
func (p *maPlayer) Play() {
	p.paused.Store(false)
	p.consuming.Store(true)
}

// Pause 暂停播放（输出静音，停止拉取）。
func (p *maPlayer) Pause() {
	p.paused.Store(true)
	p.consuming.Store(false)
}

// PauseAndStopReading 停止从源拉取（不再消费 src），输出静音。用于 seek/stop 前同步。
func (p *maPlayer) PauseAndStopReading() {
	p.paused.Store(true)
	p.consuming.Store(false)
}

// Reset 清空内部缓冲，为 seek 到新位置做准备。
func (p *maPlayer) Reset() {
	p.mu.Lock()
	p.pending = p.pending[:0]
	p.pendingPos = 0
	p.sawEOF = false
	p.ended = false
	p.mu.Unlock()
	p.paused.Store(false)
	p.consuming.Store(true)
}

// IsPlaying 返回是否正在播放。
func (p *maPlayer) IsPlaying() bool {
	if p.paused.Load() {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ended || p.stopped {
		return false
	}
	if p.dev == nil {
		return false
	}
	return p.dev.IsStarted()
}

// BufferedSize 返回当前缓冲中的样本帧数（双声道帧 = 样本数/2）。
func (p *maPlayer) BufferedSize() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return (len(p.pending) - p.pendingPos) / 2
}

// Err 返回播放状态错误。到达末尾返回 maEndError。
func (p *maPlayer) Err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ended && p.sawEOF {
		return maEndError
	}
	return nil
}

// Close 停止并释放设备。
func (p *maPlayer) Close() {
	p.mu.Lock()
	p.stopped = true
	p.consuming.Store(false)
	p.paused.Store(true)
	dev := p.dev
	ctx := p.ctx
	p.dev = nil
	p.ctx = nil
	p.mu.Unlock()

	if dev != nil {
		_ = dev.Stop()
		dev.Uninit()
	}
	if ctx != nil {
		_ = ctx.Uninit()
		ctx.Free()
	}
}

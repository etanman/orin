package main

import (
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// audioEngine 全局唯一播放引擎（单例）。由 AudioService 驱动，事件回推前端。
var audioEngine = newAudioEngine(func() {
	application.Get().Event.Emit("playback-ended", map[string]any{})
})

// statePollerOnce 确保状态回推轮询只启动一次。
var statePollerOnce sync.Once

// emitState 把当前位置/时长/播放状态回推给前端。
func emitState() {
	application.Get().Event.Emit("playback-state", map[string]any{
		"playing": audioEngine.IsPlaying(),
		"pos":     audioEngine.Position(),
		"dur":     audioEngine.Duration(),
		"wave":    audioEngine.WaveLevels(),
	})
}

// startStatePoller 每 200ms 回推一次播放状态。
func startStatePoller() {
	statePollerOnce.Do(func() {
		goSafe(func() {
			t := time.NewTicker(200 * time.Millisecond)
			defer t.Stop()
			for range t.C {
				emitState()
			}
		})
	})
}

// AudioService 把播放引擎的控制方法暴露给前端（MID 绑定的 Wails Service）。
// 前端通过 Call.ByID 调用这些方法，引擎状态经事件回推（playback-state / playback-ended）。
type AudioService struct{}

// Play 播放指定轨道。path 为文件/压缩包绝对路径；cueOffset/cueEnd 为 CUE 片段在文件内的
// 起止秒（非 CUE 均为 0）。archive/entry 非空时表示该曲目来自压缩包：先把条目物化到
// 临时文件再交给解码器，播放结束后由引擎清理。返回错误信息（空串表示成功）。
func (s *AudioService) Play(path string, cueOffset int, cueEnd int, archive string, entry string) string {
	startStatePoller()
	realPath := path
	var cleanup func()
	if archive != "" {
		tmp, cf, err := materializeEntry(archive, entry)
		if err != nil {
			return err.Error()
		}
		realPath, cleanup = tmp, cf
	}
	if err := audioEngine.Load(realPath, int64(cueOffset), int64(cueEnd)); err != nil {
		if cleanup != nil {
			cleanup()
		}
		return err.Error()
	}
	if cleanup != nil {
		audioEngine.SetTempFile(realPath)
	}
	return ""
}

// Pause 暂停当前轨道。
func (s *AudioService) Pause() {
	audioEngine.Pause()
}

// Resume 继续播放当前轨道。
func (s *AudioService) Resume() {
	audioEngine.Resume()
}

// TogglePlay 在播放/暂停间切换，返回切换后是否在播放。
func (s *AudioService) TogglePlay() bool {
	return audioEngine.TogglePlay()
}

// Stop 停止播放并释放解码器。
func (s *AudioService) Stop() {
	audioEngine.Stop()
}

// Seek 跳转到当前轨道片段内相对秒。
func (s *AudioService) Seek(seconds float64) {
	audioEngine.Seek(seconds)
}

// SetVolume 设置音量（0..1）。
func (s *AudioService) SetVolume(v float64) {
	audioEngine.SetVolume(v)
}

// GetVolume 返回当前音量（0..1）。
func (s *AudioService) GetVolume() float64 {
	return audioEngine.Volume()
}

// SetEQ 设置 10 段图形均衡器增益（dB，-12..+12）。
func (s *AudioService) SetEQ(g0, g1, g2, g3, g4, g5, g6, g7, g8, g9 float64) {
	g := [dspBandCount]float64{g0, g1, g2, g3, g4, g5, g6, g7, g8, g9}
	audioEngine.SetEQ(g)
}

// SetTone 设置三段 tone 均衡器增益（dB，-12..+12），旋钮独立调节。
func (s *AudioService) SetTone(low, mid, high float64) {
	audioEngine.SetTone(low, mid, high)
}

// SetEQMode 设置 EQ 模式开关（true=图形EQ生效，tone 失效；false=反之）。
func (s *AudioService) SetEQMode(on bool) {
	audioEngine.SetEQMode(on)
}

// EQMode 返回当前 EQ 模式开关状态。
func (s *AudioService) EQMode() bool {
	return audioEngine.EQMode()
}

// SetSpeed 设置播放速度（0.5x..2.0x，变速不变调）。
func (s *AudioService) SetSpeed(speed float64) {
	audioEngine.SetSpeed(speed)
}

// SetPitch 设置变调（半音，-12..+12，变调不变速）。
func (s *AudioService) SetPitch(pitch int) {
	audioEngine.SetPitch(pitch)
}

// ApplyOutputSampleRate 用最新输出采样率设置重载当前轨道（设置变更后立即生效）。
func (s *AudioService) ApplyOutputSampleRate() {
	audioEngine.Reload()
}

// GetAudioMode 返回当前输出设备的独占偏好（per-device 记忆）。未播放时也
// 如实返回用户选择的模式，供设置面板回显。
func (s *AudioService) GetAudioMode() bool {
	cur := loadConfig()
	if cur.AudioDeviceID != "" && cur.AudioExclusive[cur.AudioDeviceID] {
		return true
	}
	return audioEngine.ExclusiveActive()
}

// 独占探测候选采样率：按优先级依次尝试，命中第一个设备原生支持的采样率。
// foobar 式「自动对齐设备原生格式」——独占必须精确匹配设备，不允许系统重采样。
var exclusiveProbeRates = []int{352800, 192000, 176400, 96000, 88200, 48000, 44100}

// SetAudioMode 设置当前输出设备是否使用 WASAPI 独占输出（per-device 记忆）。
// 与播放状态解耦：即使当前没有曲目在放（Reload 空操作），也会主动探测该设备
// 能否建立独占上下文，返回真实可用性，避免误报「不支持」。
// 返回 (实际生效独占状态, 提示信息)。
func (s *AudioService) SetAudioMode(exclusive bool) (bool, string) {
	cur := loadConfig()
	if cur.AudioExclusive == nil {
		cur.AudioExclusive = map[string]bool{}
	}
	deviceID := cur.AudioDeviceID

	if !exclusive {
		cur.AudioExclusive[deviceID] = false
		_ = saveConfig(cur)
		appendLog("SetAudioMode: device=%q exclusive=false", deviceID)
		// 与独占分支对称：有曲目走 Reload（已强制重建上下文），无曲目/仅预加载走
		// 强制重建，确保从独占切回共享时上下文真正被替换（否则 Reload 空操作会让
		// 独占上下文残留，表现为"切不回共享"）。
		if audioEngine.HasTrack() {
			audioEngine.Reload()
		} else {
			if _, err := audioEngine.RecreateForMode(); err != nil {
				appendLog("SetAudioMode: shared recreate failed: %v", err)
			}
		}
		// 若正在播放，Reload 会重建为共享上下文；读取实际状态返回
		return audioEngine.ExclusiveActive(), ""
	}

	// 统一先保存偏好，再依据「是否真有曲目」重建上下文。ensureContext 内部会
	// 处理独占失败降级回共享并自愈持久化，因此最终以实际生效状态回报为准。
	cur.AudioExclusive[deviceID] = true
	_ = saveConfig(cur)

	if audioEngine.HasTrack() {
		// 真正有曲目（可能在播放）：在现有播放链路上重建（保留位置/暂停态）。
		appendLog("SetAudioMode: device=%q exclusive=true (reload with track)", deviceID)
		audioEngine.Reload()
	} else {
		// 无曲目或「预加载但未播放」：强制重建上下文（不依赖 dec）。
		appendLog("SetAudioMode: device=%q exclusive=true (force recreate)", deviceID)
		if _, err := audioEngine.RecreateForMode(); err != nil {
			appendLog("SetAudioMode: exclusive recreate failed: %v", err)
		}
	}

	if audioEngine.ExclusiveActive() {
		return true, "已启用独占输出（直通 DAC，绕过系统混音器）。"
	}
	// 独占未成立：ensureContext 已把偏好纠正回共享，如实回报原因
	return false, "该设备不支持所选格式的独占输出，已自动降级为共享模式。"
}

// processRatesForProbe 构造独占探测的候选采样率列表：优先用户设置的分辨率，
// 再去重合并到候选默认列表。
func processRatesForProbe(configured int) []int {
	if configured > 0 {
		// 用户显式设置了分辨率：把它放最前，若设备不支持再回退到常见原生率
		if containsRate(exclusiveProbeRates, configured) {
			reordered := []int{configured}
			for _, r := range exclusiveProbeRates {
				if r != configured {
					reordered = append(reordered, r)
				}
			}
			return reordered
		}
		return append([]int{configured}, exclusiveProbeRates...)
	}
	return exclusiveProbeRates
}

func containsRate(rates []int, r int) bool {
	for _, x := range rates {
		if x == r {
			return true
		}
	}
	return false
}

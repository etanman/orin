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

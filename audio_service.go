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
		go func() {
			t := time.NewTicker(200 * time.Millisecond)
			defer t.Stop()
			for range t.C {
				emitState()
			}
		}()
	})
}

// AudioService 把播放引擎的控制方法暴露给前端（MID 绑定的 Wails Service）。
// 前端通过 Call.ByID 调用这些方法，引擎状态经事件回推（playback-state / playback-ended）。
type AudioService struct{}

// Play 播放指定文件。path 为文件绝对路径，cueOffset/cueEnd 为 CUE 片段在文件内的起止秒
// （非 CUE 均为 0）。返回错误信息（空串表示成功）。
func (s *AudioService) Play(path string, cueOffset int, cueEnd int) string {
	startStatePoller()
	if err := audioEngine.Load(path, int64(cueOffset), int64(cueEnd)); err != nil {
		return err.Error()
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

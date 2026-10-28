//go:build !windows

package main

import "errors"

// 音频 CD 播放依赖 Windows MCI cdaudio 设备，Linux 当前不支持。
// 提供与 Windows 端 CDService 一致方法签名的存根，保证 wails 前端绑定
// 与编译均可通过；所有操作返回"当前平台不支持"。

// CDInfo 描述一张音频 CD（Linux 存根，恒为无 CD 状态）。
type CDInfo struct {
	Drive      string `json:"drive"`
	TrackCount int    `json:"trackCount"`
	Media      bool   `json:"media"`
}

// CDStatus 返回给前端用于刷新 CD 播放 UI 的实时状态（Linux 恒为未激活）。
type CDStatus struct {
	Active     bool    `json:"active"`
	Playing    bool    `json:"playing"`
	Track      int     `json:"track"`
	TrackTotal int     `json:"trackTotal"`
	Pos        float64 `json:"pos"`
	Dur        float64 `json:"dur"`
}

// errCDUnsupported 是 Linux 上所有 CD 操作返回的固定错误。
var errCDUnsupported = errors.New("当前平台不支持 CD 播放")

// CDService 向前端暴露音频 CD 播放控制（仅 Windows 实现）。
type CDService struct{}

func (s *CDService) OpenCD() ([]Track, error) {
	return nil, errCDUnsupported
}

func (s *CDService) Play(_ int) string {
	return errCDUnsupported.Error()
}

func (s *CDService) Pause() string {
	return errCDUnsupported.Error()
}

func (s *CDService) Resume() string {
	return errCDUnsupported.Error()
}

func (s *CDService) TogglePlay() bool {
	return false
}

func (s *CDService) Stop() string {
	return errCDUnsupported.Error()
}

func (s *CDService) Seek(_ float64) string {
	return errCDUnsupported.Error()
}

func (s *CDService) CDState() CDStatus {
	return CDStatus{}
}

func (s *CDService) Eject() string {
	return errCDUnsupported.Error()
}

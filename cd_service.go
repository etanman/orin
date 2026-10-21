//go:build windows

package main

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// CD 播放：通过 Windows MCI cdaudio 设备播放音频 CD（红皮书）。
// 与文件播放（libav+oto）不同，CD 由光驱硬件直接播放；本服务仅负责
// 枚举轨道、启动/暂停/恢复/停止/定位，并把状态经事件回推前端。

var (
	winmm                 = syscall.NewLazyDLL("winmm.dll")
	procmciSendString     = winmm.NewProc("mciSendStringW")
	procmciGetErrorString = winmm.NewProc("mciGetErrorStringW")
)

// cdaudio 设备名常量
const mciDevice = "cdaudio"

// mciSend 发送一条 MCI 字符串命令，返回 (错误码, 输出字符串, 错误描述)。
// rbuf 非 nil 时用于接收命令的输出（如 status 查询结果）。
func mciSend(cmd string, rbuf []uint16) (uintptr, string, string) {
	var out uintptr
	if len(rbuf) > 0 {
		out = uintptr(unsafe.Pointer(&rbuf[0]))
	}
	sz := uintptr(len(rbuf))
	c, _, _ := procmciSendString.Call(
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(cmd))),
		out, sz, 0,
	)
	if c != 0 {
		buf := make([]uint16, 512)
		procmciGetErrorString.Call(c, uintptr(unsafe.Pointer(&buf[0])), 512)
		return c, "", syscall.UTF16ToString(buf)
	}
	res := ""
	if len(rbuf) > 0 {
		res = syscall.UTF16ToString(rbuf[:findNul(rbuf)])
	}
	return 0, res, ""
}

func findNul(b []uint16) int {
	for i, v := range b {
		if v == 0 {
			return i
		}
	}
	return len(b)
}

// mciOk 执行命令并返回错误信息（空串表示成功）。
func mciOk(cmd string) string {
	c, _, errStr := mciSend(cmd, nil)
	if c != 0 {
		return errStr
	}
	return ""
}

// mciQuery 执行 status 类查询，返回去掉首尾空白的结果字符串。
func mciQuery(cmd string) string {
	rbuf := make([]uint16, 512)
	_, res, _ := mciSend(cmd, rbuf)
	return strings.TrimSpace(res)
}

func mciToInt(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}

// CDService 向前端暴露音频 CD 播放控制（MCI cdaudio）。
type CDService struct{}

// cdOpen 打开 cdaudio 设备并设为毫秒时间格式。已打开始终成功。
func cdOpen() error {
	if s := mciOk("open " + mciDevice); s != "" {
		return fmt.Errorf("打开CD失败: %s", s)
	}
	mciOk("set " + mciDevice + " time format milliseconds")
	return nil
}

// CDInfo 描述一张音频 CD。
type CDInfo struct {
	Drive      string `json:"drive"`      // 光驱盘符，如 D:
	TrackCount int    `json:"trackCount"` // 音轨数量
	Media      bool   `json:"media"`      // 是否装有音频 CD
}

// DetectCD 检测光驱中是否装有音频 CD，返回轨道总数等信息。
// 返回 (info, err)；err 非空表示无可用 CD 设备或无音频 CD。
func (s *CDService) DetectCD() (CDInfo, error) {
	var info CDInfo
	if err := cdOpen(); err != nil {
		return info, err
	}
	info.Media = mciQuery("status "+mciDevice+" media present") == "true"
	if !info.Media {
		// 无盘：关闭设备，避免残留句柄
		mciOk("close " + mciDevice)
		return info, fmt.Errorf("CD光驱中无光盘")
	}
	info.TrackCount = mciToInt(mciQuery("status " + mciDevice + " number of tracks"))
	return info, nil
}

// TrackLengthMS 返回某音轨长度（毫秒），获取失败返回 0。
func (s *CDService) TrackLengthMS(trackNo int) int {
	return mciToInt(mciQuery(fmt.Sprintf("status %s length track %d", mciDevice, trackNo)))
}

// OpenCD 检测音频 CD 并返回可加入播放列表的轨道列表。
// 每首轨道 IsCD=true，Path 记为 "cd://<trackNo>" 供前端识别；不自动播放。
// 无可用 CD 设备或无音频 CD 时返回错误。
func (s *CDService) OpenCD() ([]Track, error) {
	info, err := s.DetectCD()
	if err != nil {
		return nil, err
	}
	if info.TrackCount <= 0 {
		return nil, fmt.Errorf("CD光驱中没有可播放的音轨")
	}
	out := make([]Track, 0, info.TrackCount)
	for i := 1; i <= info.TrackCount; i++ {
		dur := s.TrackLengthMS(i) / 1000
		tr := Track{
			ID:         trackID(fmt.Sprintf("cd://%d", i), 0),
			Path:       fmt.Sprintf("cd://%d", i),
			Title:      fmt.Sprintf("轨道 %02d", i),
			Artist:     info.Drive,
			Album:      "音频 CD",
			TrackNo:    i,
			TrackTotal: info.TrackCount,
			Duration:   int64(dur),
			Format:     "cd",
			IsCD:       true,
		}
		out = append(out, tr)
	}
	cdSetActive(false, 0, info.TrackCount)
	return out, nil
}

// Play 从指定音轨（1-based）开头播放到该轨结束（不串轨，便于逐轨进度管理）。
func (s *CDService) Play(trackNo int) string {
	if err := cdOpen(); err != nil {
		return err.Error()
	}
	start := trackStartMS(trackNo)
	end := start + s.TrackLengthMS(trackNo)
	cdSetActive(true, trackNo, mciToInt(mciQuery("status "+mciDevice+" number of tracks")))
	return mciOk(fmt.Sprintf("play %s from %d to %d", mciDevice, start, end))
}

// trackStartMS 返回第 trackNo 音的起始毫秒（用于 from 定位）。
// 逐轨累加 length track n 得到起始偏移。
func trackStartMS(trackNo int) int {
	total := 0
	for i := 1; i < trackNo; i++ {
		total += mciToInt(mciQuery(fmt.Sprintf("status %s length track %d", mciDevice, i)))
	}
	return total
}

// Pause 暂停当前播放。返回错误信息（空串成功）。
func (s *CDService) Pause() string {
	return mciOk("pause " + mciDevice)
}

// Resume 恢复暂停的播放。
func (s *CDService) Resume() string {
	return mciOk("resume " + mciDevice)
}

// TogglePlay 在播放/暂停间切换（按 MCI 当前模式），返回切换后是否播放中。
func (s *CDService) TogglePlay() bool {
	mode := mciQuery("status " + mciDevice + " mode")
	if mode == "playing" {
		mciOk("pause " + mciDevice)
		cdEmitPlaying()
		return false
	}
	if mode == "paused" {
		mciOk("resume " + mciDevice)
		cdEmitPlaying()
		return true
	}
	// stopped 或未知：重播当前/第一首
	track := mciToInt(mciQuery("status " + mciDevice + " current track"))
	if track <= 0 {
		track = 1
	}
	s.Play(track)
	return true
}

// Stop 停止播放（回到磁头开头）。
func (s *CDService) Stop() string {
	return mciOk("stop " + mciDevice)
}

// Seek 在当前音轨内定位到第 seconds 秒（0-based）。
func (s *CDService) Seek(seconds float64) string {
	if err := cdOpen(); err != nil {
		return err.Error()
	}
	track := mciToInt(mciQuery("status " + mciDevice + " current track"))
	if track <= 0 {
		track = 1
	}
	base := trackStartMS(track)
	ms := base + int(seconds*1000)
	if ms > base+s.TrackLengthMS(track) {
		ms = base + s.TrackLengthMS(track)
	}
	_ = mciOk("stop " + mciDevice)
	return mciOk(fmt.Sprintf("play %s from %d to %d", mciDevice, ms, base+s.TrackLengthMS(track)))
}

// PositionMS 返回当前播放位置（毫秒，相对所在音轨）。
func (s *CDService) PositionMS() int {
	ms := mciToInt(mciQuery("status " + mciDevice + " position"))
	return ms
}

// CurrentTrack 返回当前轨道号（1-based）。
func (s *CDService) CurrentTrack() int {
	return mciToInt(mciQuery("status " + mciDevice + " current track"))
}

// IsPlaying 返回是否正在播放中。
func (s *CDService) IsPlaying() bool {
	return mciQuery("status " + mciDevice + " mode") == "playing"
}

// Eject 弹出/收回光盘（按当前门状态切换）。
func (s *CDService) Eject() string {
	door := mciQuery("status " + mciDevice + " door open")
	if door == "true" {
		return mciOk("set " + mciDevice + " door closed")
	}
	return mciOk("set " + mciDevice + " door open")
}

// ==== CD 状态回推 ====
// CD 播放不经 oto 引擎，故不进入 audioEngine 的 playback-state 轮询；
// 由前端在播放 CD 轨道时以固定间隔调用 CDState()，这里返回结构化状态供其刷新 UI。

// cdStateMu 保护 CD 播放会话状态（当前轨道号与是否 CD 模式）。
var (
	cdStateMu   sync.Mutex
	cdActive    bool // 当前是否为 CD 会话
	cdCurTrack  int  // CD 当前轨道号（1-based）
	cdCurTrackN int  // CD 轨道总数（用于轨道切换判断）
)

func cdSetActive(active bool, track, total int) {
	cdStateMu.Lock()
	cdActive = active
	if active {
		cdCurTrack = track
		cdCurTrackN = total
	}
	cdStateMu.Unlock()
}

// CDStatus 返回给前端用于刷新 CD 播放 UI 的实时状态。
type CDStatus struct {
	Active    bool    `json:"active"`
	Playing   bool    `json:"playing"`
	Track     int     `json:"track"`     // 当前轨道号（1-based）
	TrackTotal int    `json:"trackTotal"`
	Pos       float64 `json:"pos"`       // 当前轨道内位置（秒）
	Dur       float64 `json:"dur"`       // 当前轨道总时长（秒）
}

// CDState 返回 CD 播放当前状态（前端周期性轮询）。
func (s *CDService) CDState() CDStatus {
	var st CDStatus
	cdStateMu.Lock()
	st.Active = cdActive
	st.Track = cdCurTrack
	st.TrackTotal = cdCurTrackN
	cdStateMu.Unlock()
	if !st.Active {
		return st
	}
	ms := s.PositionMS()
	curTrack := s.CurrentTrack()
	if curTrack > 0 && curTrack != st.Track {
		st.Track = curTrack
		cdSetActive(true, curTrack, st.TrackTotal)
	}
	st.Playing = s.IsPlaying()
	st.Pos = float64(ms) / 1000.0
	dur := s.TrackLengthMS(st.Track)
	st.Dur = float64(dur) / 1000.0
	return st
}

// cdEmitPlaying 在播放/暂停切换后通知前端刷新播放状态。
func cdEmitPlaying() {
	st := new(CDService).CDState()
	application.Get().Event.Emit("cd-state", map[string]any{
		"playing": st.Playing,
	})
}

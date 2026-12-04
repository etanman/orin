package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// 窗口尺寸档位（逻辑 DIP 尺寸，Wails 会自动按系统 DPI 缩放物理像素）。
// 六档对应界面的整体缩放比例：小=0.7 / 较小=0.8 / 标准=0.9 / 较大=1.0 / 大=1.1 / 超大=1.2，
// 窗口尺寸与前端 CSS zoom 联动，使界面所有元素（图片/字体/控件/间距）等比缩放。
var windowSizes = map[string][2]int{
	"xxsmall": {826, 532},
	"xsmall":  {944, 608},
	"small":   {1062, 684},
	"medium":  {1180, 760},
	"large":   {1298, 836},
	"xlarge":  {1416, 912},
}

// 各档位对应的前端整体缩放系数（--ui-scale，与窗口尺寸联动）
var windowScales = map[string]float64{
	"xxsmall": 0.7,
	"xsmall":  0.8,
	"small":   0.9,
	"medium":  1.0,
	"large":   1.1,
	"xlarge":  1.2,
}

// 默认档位：界面上显示为"标准"的档（small，缩放 0.9，1062×684）。
// 注意：代码内部档位键 small 对应界面中文名"标准"，而非同名 medium。
const defaultWindowSize = "small"

// ---------- 播放统计（近 12 个月） ----------

// playSongMeta 记录一首歌在统计时的元数据，用于生成排行榜的名称/副信息。
type playSongMeta struct {
	Title  string `json:"title"`
	Artist string `json:"artist"`
	Album  string `json:"album"`
}

// playStats 持久化近 12 个月的"完成播放"统计。
//   - BySong   : songKey -> 完成次数（songKey = "标题\u000b艺术家"，用于同一首歌精确去重）
//   - ByArtist : 艺术家 -> 次数
//   - ByAlbum  : 专辑 -> 次数
//   - Monthly  : "YYYY-MM" -> 当月完成播放总次数
//   - SongMeta : songKey -> 标题/艺术家/专辑（供榜单展示）
//   - LastAt   : songKey -> 最后一次完成播放的时间戳(ms)，用于 12 个月过期清理
type playStats struct {
	BySong   map[string]int          `json:"bySong"`
	ByArtist map[string]int          `json:"byArtist"`
	ByAlbum  map[string]int          `json:"byAlbum"`
	Monthly  map[string]int          `json:"monthly"`
	SongMeta map[string]playSongMeta `json:"songMeta"`
	LastAt   map[string]int64        `json:"lastAt"`
}

func statsFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir, _ = os.UserHomeDir()
	}
	config := filepath.Join(dir, "orin")
	_ = os.MkdirAll(config, 0o755)
	return filepath.Join(config, "stats.json")
}

// loadStats 读取播放统计，并顺带清理超过 12 个月的旧数据（保证只保留近一年）。
func loadStats() playStats {
	s := emptyStats()
	b, err := os.ReadFile(statsFile())
	if err != nil {
		return s
	}
	_ = json.Unmarshal(b, &s)
	if s.BySong == nil { s.BySong = map[string]int{} }
	if s.ByArtist == nil { s.ByArtist = map[string]int{} }
	if s.ByAlbum == nil { s.ByAlbum = map[string]int{} }
	if s.Monthly == nil { s.Monthly = map[string]int{} }
	if s.SongMeta == nil { s.SongMeta = map[string]playSongMeta{} }
	if s.LastAt == nil { s.LastAt = map[string]int64{} }
	pruneStats(&s)
	return s
}

func emptyStats() playStats {
	return playStats{
		BySong:   map[string]int{},
		ByArtist: map[string]int{},
		ByAlbum:  map[string]int{},
		Monthly:  map[string]int{},
		SongMeta: map[string]playSongMeta{},
		LastAt:   map[string]int64{},
	}
}

// pruneStats 移除超过 12 个月的统计：按月键与按曲最后播放时间双路清理。
func pruneStats(s *playStats) {
	cutMs := time.Now().AddDate(0, -12, 0).UnixMilli()
	// 1) 按曲：最后播放时间早于 12 个月前则整条剔除，并回填艺术家/专辑计数
	for key, last := range s.LastAt {
		if last < cutMs {
			if meta, ok := s.SongMeta[key]; ok {
				if n, ok := s.BySong[key]; ok {
					s.ByArtist[meta.Artist] -= n
					if s.ByArtist[meta.Artist] <= 0 { delete(s.ByArtist, meta.Artist) }
					s.ByAlbum[meta.Album] -= n
					if s.ByAlbum[meta.Album] <= 0 { delete(s.ByAlbum, meta.Album) }
				}
			}
			delete(s.BySong, key)
			delete(s.SongMeta, key)
			delete(s.LastAt, key)
		}
	}
	// 2) 按月：只保留最近 12 个月份
	months := make([]string, 0, len(s.Monthly))
	for m := range s.Monthly { months = append(months, m) }
	now := time.Now()
	keep := map[string]bool{}
	for i := 11; i >= 0; i-- {
		keep[now.AddDate(0, -i, 0).Format("2006-01")] = true
	}
	for _, m := range months {
		if !keep[m] { delete(s.Monthly, m) }
	}
}

func saveStats(s playStats) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp := statsFile() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, statsFile())
}

type appSettings struct {
	WindowSize    string     `json:"windowSize"`
	CloseToTray   bool       `json:"closeToTray"`
	AutoPlay      bool       `json:"autoPlay"`
	WaveStyle     string     `json:"waveStyle"`
	LeftWidth     int        `json:"leftWidth"`
	FxEQ          []int      `json:"fxEQ"`
	FxTone        toneSet    `json:"fxTone"`
	FxEQMode      bool       `json:"fxEqMode"`
	RememberPlay  bool       `json:"rememberPlay"`
	Theme         string     `json:"theme"` // 界面主题：dark|light
	CoverStyle    string     `json:"coverStyle"` // 唱片封面样式：static（静态，当前效果）|dynamic（动态，黑胶+圆形封面共同旋转）
	LastPlay      *playState `json:"lastPlay,omitempty"`
	AudioDeviceID string     `json:"audioDeviceId"` // 用户选定的声卡输出设备 ID，空串表示跟随系统默认
	AudioExclusive map[string]bool `json:"audioExclusive,omitempty"` // 设备 ID -> 是否 WASAPI 独占输出（foobar 式 per-device 记忆）
	Volume        float64    `json:"volume"`        // 用户音量 0..1，0 表示未初始化（前端回退默认 0.8）
	WindowX       int        `json:"windowX"`       // 窗口位置 X（逻辑坐标），HasWindowPos 为 true 时启用
	WindowY       int        `json:"windowY"`       // 窗口位置 Y（逻辑坐标）
	HasWindowPos  bool       `json:"hasWindowPos"`  // 是否已保存过窗口位置（分辨 0,0 合法位与未保存）
	OutputSampleRate int     `json:"outputSampleRate"` // 输出采样率：0=原采样率（不重采样）；44100/48000/96000/192000=固定重采样
	AudioBufferMs    int     `json:"audioBufferMs"`    // 音频输出缓冲（毫秒）：100 低延迟 / 300 标准 / 600 高容错（驱动不稳的声卡用大缓冲防欠载）
	CueLrcEncoding   string  `json:"cueLrcEncoding"`   // CUE/LRC 文本编码：auto=自动(UTF-8优先+GB18030兜底)；手动=GB18030/Big5/Shift_JIS/EUC-KR/Windows-1251/Windows-1252
}

// playState 记录上次播放的曲目与进度（仅 RememberPlay 开启时维护）。
type playState struct {
	Path      string  `json:"path"`
	CueOffset int     `json:"cueOffset"`
	CueEnd    int     `json:"cueEnd"`
	Pos       float64 `json:"pos"`
	Archive   string  `json:"archive,omitempty"`
	Entry     string  `json:"entry,omitempty"`
}

type toneSet struct {
	Bass   int     `json:"bass"`
	Mid    int     `json:"mid"`
	Treble int     `json:"treble"`
	Speed  float64 `json:"speed"`
	Pitch  int     `json:"pitch"`
}

func defaultSettings() appSettings {
	return appSettings{
		WindowSize:     defaultWindowSize,
		LeftWidth:      40,
		FxEQ:           []int{0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		FxTone:         toneSet{Speed: 1.0},
		CoverStyle:     "static",
		AudioExclusive: map[string]bool{},
		AudioBufferMs:  300,
		CueLrcEncoding: "auto",
	}
}

func configFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir, _ = os.UserHomeDir()
	}
	config := filepath.Join(dir, "orin")
	_ = os.MkdirAll(config, 0o755)
	return filepath.Join(config, "config.json")
}

// loadConfig 读取持久化设置（不存在或异常时返回默认值）。
func loadConfig() appSettings {
	s := defaultSettings()
	b, err := os.ReadFile(configFile())
	if err != nil {
		return s
	}
	_ = json.Unmarshal(b, &s)
	if _, ok := windowSizes[s.WindowSize]; !ok {
		s.WindowSize = defaultWindowSize
	}
	if len(s.FxEQ) != 10 {
		s.FxEQ = []int{0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	}
	if s.FxTone.Speed == 0 {
		s.FxTone.Speed = 1.0
	}
	if s.AudioExclusive == nil {
		s.AudioExclusive = map[string]bool{}
	}
	switch s.AudioBufferMs {
	case 0, 100, 300, 600:
	default:
		s.AudioBufferMs = 300
	}
	switch s.OutputSampleRate {
	case 0, 44100, 48000, 96000, 192000:
	default:
		s.OutputSampleRate = 0
	}
	switch s.CueLrcEncoding {
	case "", "auto", "GB18030", "Big5", "Shift_JIS", "EUC-KR", "Windows-1251", "Windows-1252":
	default:
		s.CueLrcEncoding = "auto"
	}
	return s
}

// saveConfig 写入持久化设置（原子写：先写临时文件再改名）。
func saveConfig(s appSettings) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp := configFile() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, configFile())
}

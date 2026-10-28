package main

import (
	"encoding/json"
	"os"
	"path/filepath"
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
	Volume        float64    `json:"volume"`        // 用户音量 0..1，0 表示未初始化（前端回退默认 0.8）
	WindowX       int        `json:"windowX"`       // 窗口位置 X（逻辑坐标），HasWindowPos 为 true 时启用
	WindowY       int        `json:"windowY"`       // 窗口位置 Y（逻辑坐标）
	HasWindowPos  bool       `json:"hasWindowPos"`  // 是否已保存过窗口位置（分辨 0,0 合法位与未保存）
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
		WindowSize: defaultWindowSize,
		LeftWidth:  40,
		FxEQ:       []int{0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		FxTone:     toneSet{Speed: 1.0},
		CoverStyle: "static",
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

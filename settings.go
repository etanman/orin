package main

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// 窗口尺寸档位（逻辑 DIP 尺寸，Wails 会自动按系统 DPI 缩放物理像素）。
// 以当前的 1180x760 为“中档”，三档之间跨度适中、比例保持一致。
var windowSizes = map[string][2]int{
	"small":  {1100, 700},
	"medium": {1180, 760},
	"large":  {1260, 820},
}

// 默认档位
const defaultWindowSize = "medium"

type appSettings struct {
	WindowSize string `json:"windowSize"`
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
	var s appSettings
	b, err := os.ReadFile(configFile())
	if err != nil {
		return appSettings{WindowSize: defaultWindowSize}
	}
	_ = json.Unmarshal(b, &s)
	if _, ok := windowSizes[s.WindowSize]; !ok {
		s.WindowSize = defaultWindowSize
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

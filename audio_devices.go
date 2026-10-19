package main

// AudioDevice 描述一个可用的音频渲染（输出）设备
type AudioDevice struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	IsDefault bool   `json:"isDefault"` // 是否为 Windows 系统默认输出设备
}

//go:build windows

package oto

// SetRenderDeviceID 设置 WASAPI 渲染（输出）设备 ID。
// id 为空字符串时恢复跟随系统默认输出设备。
// 设备 ID 可通过 IMMDeviceEnumerator 枚举获得（形如 "{0.0.0.00000000}.{xxxxxxxx-xxxx-...}"）。
// 若当前已有活动的音频上下文，将在约 500ms 内无缝重启切换到新设备，播放不中断。
// 该函数线程安全，可随时调用。
func SetRenderDeviceID(id string) {
	setRenderDeviceID(id)
}

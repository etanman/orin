//go:build !windows

package main

// Windows 任务栏缩略图工具栏（InitThumbbar / UpdateThumbbarPlayState）在
// Linux 无对应概念，提供空实现以保持共享调用方（main.go / audio_engine.go）
// 可编译。后续如需在 Linux 桌面环境（GNOME/KDE）显示播放状态，可在此扩展。

func InitThumbbar(_ uintptr) {}

func UpdateThumbbarPlayState(_ bool) {}

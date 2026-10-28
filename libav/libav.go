package libav

import (
	"fmt"
	"os"
	"sync"
)

// libav 持有 libav 各共享库（FFmpeg）懒解析的函数指针（纯 Go 动态加载，无 cgo）。
// 库加载/符号解析由 dl_windows.go / dl_linux.go 提供（Handle/Fn 抽象），
// 本文件与 decoder.go / fxgraph.go 为跨平台共享逻辑。
//
// 加载时机（重要）：不能放在本包 init()——package main 的 main() 里
// setupPluginDir() 会设置 PluginDir（Linux 下 exe 同目录 plugins），而 init()
// 早于 main() 执行，那时 PluginDir 为空，裸名 dlopen 在系统路径找不到库，
// 导致离线插件目录失效。因此改为首次实际使用前懒加载（EnsureLoaded），
// 确保 PluginDir 已被设置后再解析符号。

// apiT 持有 FFmpeg 四个库的句柄及全部解码/重采样函数。
// 类型命名为 apiT 以避免与包级变量 api 同名（Go 禁止同一块内类型与变量重名）。
type apiT struct {
	avcodec    *Handle
	avformat   *Handle
	avutil     *Handle
	swresample *Handle

	avformatOpenInput      *Fn
	avformatFindStreamInfo *Fn
	avformatCloseInput     *Fn
	avformatFreeContext    *Fn
	avReadFrame            *Fn
	avSeekFrame            *Fn
	avFindBestStream       *Fn

	avcodecAllocContext3       *Fn
	avcodecParametersToContext *Fn
	avcodecOpen2               *Fn
	avcodecFreeContext         *Fn
	avcodecSendPacket          *Fn
	avcodecReceiveFrame        *Fn
	avcodecFindDecoder         *Fn
	avcodecParametersAlloc     *Fn
	avcodecFlushBuffers        *Fn

	avFrameAlloc  *Fn
	avFrameFree   *Fn
	avPacketAlloc *Fn
	avPacketFree  *Fn
	avPacketUnref *Fn

	swrAllocSetOpts *Fn
	swrInit         *Fn
	swrConvert      *Fn
	swrFree         *Fn
}

var api apiT

// Enabled 报告 FFmpeg 四个库是否成功加载。
// 首次调用会触发懒加载（见 EnsureLoaded）。
func Enabled() bool {
	EnsureLoaded()
	return api.avcodec != nil && api.avformat != nil && api.avutil != nil && api.swresample != nil
}

// proc 从句柄解析一个函数，返回 nil 表示不可用。
func proc(h *Handle, name string) *Fn {
	if h == nil {
		return nil
	}
	return h.Sym(name)
}

// loadLibs 加载四个核心库并解析全部解码/重采样函数。任一库缺失即整体失败。
func loadLibs() bool {
	// 兜底：若启动代码尚未设置 PluginDir（懒加载可能早于 setupPluginDir 触发），
	// 这里直接用 os.Executable() 计算 exe 同目录的 plugins，避免依赖调用时序。
	resolvePluginDir()
	fmt.Fprintf(os.Stderr, "[libav] PluginDir=%q\n", PluginDir)
	utilDll, errU := LoadLibs(utilNames()...)
	if errU != nil {
		fmt.Fprintf(os.Stderr, "[libav] load avutil FAILED: %v\n", errU)
		return false
	}
	codecDll, errC := LoadLibs(codecNames()...)
	if errC != nil {
		fmt.Fprintf(os.Stderr, "[libav] load avcodec FAILED: %v\n", errC)
		return false
	}
	formatDll, errF := LoadLibs(formatNames()...)
	if errF != nil {
		fmt.Fprintf(os.Stderr, "[libav] load avformat FAILED: %v\n", errF)
		return false
	}
	resampleDll, errR := LoadLibs(resampleNames()...)
	if errR != nil {
		fmt.Fprintf(os.Stderr, "[libav] load swresample FAILED: %v\n", errR)
		return false
	}
	fmt.Fprintf(os.Stderr, "[libav] all 4 core libs loaded OK\n")

	api.avutil = utilDll
	api.avcodec = codecDll
	api.avformat = formatDll
	api.swresample = resampleDll

	api.avformatOpenInput = proc(formatDll, "avformat_open_input")
	api.avformatFindStreamInfo = proc(formatDll, "avformat_find_stream_info")
	api.avformatCloseInput = proc(formatDll, "avformat_close_input")
	api.avformatFreeContext = proc(formatDll, "avformat_free_context")
	api.avReadFrame = proc(formatDll, "av_read_frame")
	api.avSeekFrame = proc(formatDll, "av_seek_frame")
	api.avFindBestStream = proc(formatDll, "av_find_best_stream")

	api.avcodecAllocContext3 = proc(codecDll, "avcodec_alloc_context3")
	api.avcodecParametersToContext = proc(codecDll, "avcodec_parameters_to_context")
	api.avcodecOpen2 = proc(codecDll, "avcodec_open2")
	api.avcodecFreeContext = proc(codecDll, "avcodec_free_context")
	api.avcodecSendPacket = proc(codecDll, "avcodec_send_packet")
	api.avcodecReceiveFrame = proc(codecDll, "avcodec_receive_frame")
	api.avcodecFindDecoder = proc(codecDll, "avcodec_find_decoder")
	api.avcodecParametersAlloc = proc(codecDll, "avcodec_parameters_alloc")
	api.avcodecFlushBuffers = proc(codecDll, "avcodec_flush_buffers")

	api.avFrameAlloc = proc(utilDll, "av_frame_alloc")
	api.avFrameFree = proc(utilDll, "av_frame_free")
	// AVPacket 自 FFmpeg 5.x 起位于 libavcodec。
	api.avPacketAlloc = proc(codecDll, "av_packet_alloc")
	api.avPacketFree = proc(codecDll, "av_packet_free")
	api.avPacketUnref = proc(codecDll, "av_packet_unref")

	api.swrAllocSetOpts = proc(resampleDll, "swr_alloc_set_opts2")
	if api.swrAllocSetOpts == nil {
		api.swrAllocSetOpts = proc(resampleDll, "swr_alloc_set_opts")
	}
	api.swrInit = proc(resampleDll, "swr_init")
	api.swrConvert = proc(resampleDll, "swr_convert")
	api.swrFree = proc(resampleDll, "swr_free")
	return true
}

// loadOnce 保证 FFmpeg 库与 FX 链路只尝试加载一次（线程安全、幂等）。
var loadOnce sync.Once

// EnsureLoaded 确保 FFmpeg 库已加载。必须在首次解码/探测之前、且
// setupPluginDir()（package main 的 main() 中）设置 PluginDir 之后调用，
// 以保证 Linux 下能按绝对路径 dlopen 到 exe 同目录 plugins/ 的 .so。
func EnsureLoaded() {
	loadOnce.Do(func() {
		if loadLibs() {
			loadFX()
		}
	})
}

// init 不再自动加载——由 EnsureLoaded 在首次实际使用前懒加载。
// 原因：init() 早于 main() 的 setupPluginDir() 执行，此时 PluginDir 为空，
// 裸名 dlopen 在系统路径找不到库，会导致离线 plugins 目录失效。
func init() {}

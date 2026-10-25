package libav

import (
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"
)

// lib holds lazily-resolved functions from the bundled FFmpeg shared libraries
// loaded with pure Go syscall — no cgo involved. The DLLs sit next to the
// executable and are loaded by their ABI-versioned names (e.g. avcodec-63.dll
// for FFmpeg 9.0). A set of candidate suffixes is tried so the build keeps
// working across FFmpeg ABI bumps.
type lib struct {
	avcodec    *syscall.DLL
	avformat   *syscall.DLL
	avutil     *syscall.DLL
	swresample *syscall.DLL

	avformatOpenInput      *syscall.Proc
	avformatFindStreamInfo *syscall.Proc
	avformatCloseInput     *syscall.Proc
	avformatFreeContext    *syscall.Proc
	avReadFrame            *syscall.Proc
	avSeekFrame            *syscall.Proc
	avFindBestStream       *syscall.Proc

	avcodecAllocContext3       *syscall.Proc
	avcodecParametersToContext *syscall.Proc
	avcodecOpen2               *syscall.Proc
	avcodecFreeContext         *syscall.Proc
	avcodecSendPacket          *syscall.Proc
	avcodecReceiveFrame        *syscall.Proc
	avcodecFindDecoder         *syscall.Proc
	avcodecParametersAlloc     *syscall.Proc
	avcodecFlushBuffers        *syscall.Proc

	avFrameAlloc   *syscall.Proc
	avFrameFree    *syscall.Proc
	avPacketAlloc  *syscall.Proc
	avPacketFree   *syscall.Proc
	avPacketUnref  *syscall.Proc

	swrAllocSetOpts *syscall.Proc
	swrInit         *syscall.Proc
	swrConvert      *syscall.Proc
	swrFree         *syscall.Proc
}

var api lib

// Enabled reports whether the libav DLLs loaded successfully.
func Enabled() bool {
	return api.avcodec != nil && api.avformat != nil && api.avutil != nil && api.swresample != nil
}

// loadLibraryExW calls the classic LoadLibraryExW with flags=0, so the standard
// DLL search order applies. The bundled DLLs live in a plugins\ folder next to
// the executable which we register via AddDllDirectory (see ensurePluginDir)
// before loading; loading by plain name then resolves both this DLL and its
// cross-library dependencies (api-ms-win-crt-*.dll, libwinpthread-1.dll).
var (
	kernel32DLL           = syscall.NewLazyDLL("kernel32.dll")
	loadLibraryExW        = kernel32DLL.NewProc("LoadLibraryExW")
	procSetDefaultDllDirs = kernel32DLL.NewProc("SetDefaultDllDirectories")
	procAddDllDirectory   = kernel32DLL.NewProc("AddDllDirectory")
	pluginDirOnce         sync.Once
)

// ensurePluginDir 把 exe 同目录的 plugins\ 加入全局 DLL 搜索路径（只执行一次）。
// 必须在本包 init() 真正加载 DLL 前调用，否则纯文件名找不到 FFmpeg 动态库。
func ensurePluginDir() {
	pluginDirOnce.Do(func() {
		exe, err := os.Executable()
		if err != nil {
			return
		}
		dir := filepath.Join(filepath.Dir(exe), "plugins")
		// flags=0 的 LoadLibraryEx 会沿用标准顺序，其中已包含通过
		// SetDefaultDllDirectories(DEFAULT_DIRS|USER_DIRS)+AddDllDirectory
		// 注册的 user 搜索目录。
		procSetDefaultDllDirs.Call(0x1000|0x400)
		pu, _ := syscall.UTF16PtrFromString(dir)
		procAddDllDirectory.Call(uintptr(unsafe.Pointer(pu)))
	})
}

func loadLibrary(name string) (*syscall.DLL, error) {
	p, _ := syscall.UTF16PtrFromString(name)
	h, _, e := loadLibraryExW.Call(uintptr(unsafe.Pointer(p)), 0, 0)
	if h == 0 {
		return nil, e
	}
	return &syscall.DLL{Name: name, Handle: syscall.Handle(h)}, nil
}

// loadDLL loads the first available DLL from a list of candidate names using
// the standard search path (which includes the plugins\ folder registered at
// startup and the system directories for the UCRT runtime).
func loadDLL(names ...string) (*syscall.DLL, error) {
	ensurePluginDir()
	var lastErr error
	for _, n := range names {
		if d, err := loadLibrary(n); err == nil {
			return d, nil
		} else {
			lastErr = err
		}
	}
	return nil, lastErr
}

// proc resolves a function from a DLL, returning nil if unavailable.
func proc(d *syscall.DLL, name string) *syscall.Proc {
	if d == nil {
		return nil
	}
	p, err := d.FindProc(name)
	if err != nil {
		return nil
	}
	return p
}

// init loads all four libav DLLs and resolves every function we need.
func init() {
	// FFmpeg 9.0 names first; fall back to older ABI suffixes.
	codecNames := []string{"avcodec-63.dll", "libavcodec-63.dll", "libavcodec-61.dll", "avcodec.dll"}
	formatNames := []string{"avformat-63.dll", "libavformat-63.dll", "libavformat-61.dll", "avformat.dll"}
	utilNames := []string{"avutil-61.dll", "libavutil-61.dll", "libavutil-59.dll", "avutil.dll"}
	resampleNames := []string{"swresample-7.dll", "libswresample-7.dll", "libswresample-5.dll", "swresample.dll"}

	utilDll, errU := loadDLL(utilNames...)
	if errU != nil {
		return
	}
	codecDll, errC := loadDLL(codecNames...)
	if errC != nil {
		return
	}
	formatDll, errF := loadDLL(formatNames...)
	if errF != nil {
		return
	}
	resampleDll, errR := loadDLL(resampleNames...)
	if errR != nil {
		return
	}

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
	// AVPacket lives in libavcodec since FFmpeg 5.x.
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

	// 可选：avfilter FX 链路（变速/变调），DLL 缺失时静默跳过（回退 Go 实现）
	loadFX()
}

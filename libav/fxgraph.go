package libav

import (
	"fmt"
	"math"
	"sync"
	"syscall"
	"unsafe"
)

// ============================================================================
// FX — 基于 avfilter 的专业变速/变调处理器（替代手写 WSOLA）。
// 链路：abuffer -> [asetrate -> aresample(变调时)] -> atempo -> aformat -> abuffersink
//   - 变速不变调：atempo=T（ffmpeg 成熟的 WSOLA 实现，0.5..2.0 单段覆盖）
//   - 变调不变速：asetrate=44100*R 改调（同时改时长），aresample 回 44100，
//     atempo=T/R 还原时长（R=2^(pitch/12)）
// atempo 单段仅接受 [0.5,100]，T/R 可能低至 0.125，超出 [0.5,2] 时拆多段串联。
// 依赖 avfilter DLL（gyan 同包 avfilter-12.dll + swscale-10.dll）。
// DLL 缺失时 FXAvailable()=false，调用方回退到内置 Go WSOLA，不影响播放。
// ============================================================================

// avfilter 相关函数指针（可选加载）
var fxAPI struct {
	dll *Handle

	graphAlloc         *Fn
	graphFree          *Fn
	graphCreateFilter  *Fn
	graphParsePtr      *Fn
	graphConfig        *Fn
	getByName          *Fn
	inoutAlloc         *Fn
	inoutFree          *Fn
	buffersrcAddFrame  *Fn
	buffersinkGetFrame *Fn

	avStrdup         *Fn // avutil
	avFrameGetBuffer *Fn // avutil
	avFrameUnref     *Fn // avutil
}

// loadFX 在首次 EnsureLoaded 时调用；avfilter 不存在时全部保持 nil（静默跳过）。
func loadFX() {
	d, err := LoadLibs(filterNames()...)
	if err != nil {
		return
	}
	fxAPI.dll = d
	fxAPI.graphAlloc = proc(d, "avfilter_graph_alloc")
	fxAPI.graphFree = proc(d, "avfilter_graph_free")
	fxAPI.graphCreateFilter = proc(d, "avfilter_graph_create_filter")
	fxAPI.graphParsePtr = proc(d, "avfilter_graph_parse_ptr")
	fxAPI.graphConfig = proc(d, "avfilter_graph_config")
	fxAPI.getByName = proc(d, "avfilter_get_by_name")
	fxAPI.inoutAlloc = proc(d, "avfilter_inout_alloc")
	fxAPI.inoutFree = proc(d, "avfilter_inout_free")
	fxAPI.buffersrcAddFrame = proc(d, "av_buffersrc_add_frame_flags")
	fxAPI.buffersinkGetFrame = proc(d, "av_buffersink_get_frame")

	fxAPI.avStrdup = proc(api.avutil, "av_strdup")
	fxAPI.avFrameGetBuffer = proc(api.avutil, "av_frame_get_buffer")
	fxAPI.avFrameUnref = proc(api.avutil, "av_frame_unref")

	// 探测 AVFrame 字段偏移；探测失败则禁用 FX（回退 Go 实现），绝不带错偏移运行
	if FXAvailable() && !probeFrameOffsets() {
		fxAPI.dll = nil
	}
}

// FXAvailable 报告 avfilter FX 链路是否可用（DLL 齐全且自检通过）。
func FXAvailable() bool {
	return fxAPI.dll != nil && fxAPI.graphAlloc != nil && fxAPI.graphCreateFilter != nil &&
		fxAPI.graphParsePtr != nil && fxAPI.graphConfig != nil && fxAPI.getByName != nil &&
		fxAPI.inoutAlloc != nil && fxAPI.inoutFree != nil && fxAPI.buffersrcAddFrame != nil &&
		fxAPI.buffersinkGetFrame != nil && fxAPI.avStrdup != nil && fxAPI.avFrameGetBuffer != nil &&
		fxAPI.avFrameUnref != nil && api.avFrameAlloc != nil && api.avFrameFree != nil
}

// AVFrame 音频字段偏移：FFmpeg 各版本布局差异极大——实测 avutil-61(FFmpeg 9)
// 为 sample_rate@180 / ch_layout@384（ch_layout 已远移到结构体尾部，靠理论推导
// 必然写错，推帧即崩）。采用候选偏移对 + 运行时端到端验证：对每对候选构建
// abuffer(mono)->abuffersink 验证图并真实推一帧，只有 sample_rate 与 ch_layout
// 两个偏移同时正确才会被 buffersrc 接受（不匹配时安全返回 EINVAL，不会崩溃）。
var frameOff struct {
	once       sync.Once
	sampleRate int
	chLayout   int // 0 = 探测失败（禁用 FX，回退 Go 实现）
}

// frameOffCandidates 候选 (sample_rate, ch_layout) 偏移对，按可能性排序。
var frameOffCandidates = [][2]int{
	{180, 384}, // avutil 61 (FFmpeg 9.0)：实测自解码帧内存 dump
	{184, 192}, // avutil 59/60 (FFmpeg 7/8)
	{172, 176}, // avutil 58 (FFmpeg 6)
}

// probeFrameOffsets 端到端验证候选偏移对，命中即缓存；全部失败返回 false。
func probeFrameOffsets() bool {
	frameOff.once.Do(func() {
		g, src, ok := buildVerifyGraph()
		if !ok {
			return
		}
		defer func() {
			gg := g
			fxAPI.graphFree.Call(uintptr(unsafe.Pointer(&gg)))
		}()
		for _, c := range frameOffCandidates {
			if verifyFramePair(src, c[0], c[1]) {
				frameOff.sampleRate, frameOff.chLayout = c[0], c[1]
				return
			}
		}
	})
	return frameOff.chLayout != 0
}

// buildVerifyGraph 构建 abuffer(mono,flt,44100) -> anull -> abuffersink 验证图。
func buildVerifyGraph() (g, src unsafe.Pointer, ok bool) {
	gr, _, _ := fxAPI.graphAlloc.Call()
	if gr == 0 {
		return nil, nil, false
	}
	fail := func() (unsafe.Pointer, unsafe.Pointer, bool) {
		gg := unsafe.Pointer(gr)
		fxAPI.graphFree.Call(uintptr(unsafe.Pointer(&gg)))
		return nil, nil, false
	}
	srcFilt, _, _ := fxAPI.getByName.Call(uintptr(unsafe.Pointer(cstr("abuffer"))))
	args := cstr("time_base=1/44100:sample_rate=44100:sample_fmt=flt:channel_layout=mono")
	var srcCtx uintptr
	r, _, _ := fxAPI.graphCreateFilter.Call(
		uintptr(unsafe.Pointer(&srcCtx)), srcFilt,
		uintptr(unsafe.Pointer(cstr("in"))), uintptr(unsafe.Pointer(args)), 0, gr)
	if int32(r) < 0 {
		return fail()
	}
	sinkFilt, _, _ := fxAPI.getByName.Call(uintptr(unsafe.Pointer(cstr("abuffersink"))))
	var sinkCtx uintptr
	r, _, _ = fxAPI.graphCreateFilter.Call(
		uintptr(unsafe.Pointer(&sinkCtx)), sinkFilt,
		uintptr(unsafe.Pointer(cstr("out"))), 0, 0, gr)
	if int32(r) < 0 {
		return fail()
	}
	outs, _, _ := fxAPI.inoutAlloc.Call()
	ins, _, _ := fxAPI.inoutAlloc.Call()
	if outs == 0 || ins == 0 {
		return fail()
	}
	writePtr(unsafe.Pointer(outs), 0, avstrdup("in"))
	writePtr(unsafe.Pointer(outs), 8, unsafe.Pointer(srcCtx))
	writeInt32(unsafe.Pointer(outs), 16, 0)
	writePtr(unsafe.Pointer(outs), 24, nil)
	writePtr(unsafe.Pointer(ins), 0, avstrdup("out"))
	writePtr(unsafe.Pointer(ins), 8, unsafe.Pointer(sinkCtx))
	writeInt32(unsafe.Pointer(ins), 16, 0)
	writePtr(unsafe.Pointer(ins), 24, nil)
	insH, outsH := ins, outs
	r, _, _ = fxAPI.graphParsePtr.Call(gr, uintptr(unsafe.Pointer(cstr("anull"))),
		uintptr(unsafe.Pointer(&insH)), uintptr(unsafe.Pointer(&outsH)), 0)
	fxAPI.inoutFree.Call(uintptr(unsafe.Pointer(&insH)))
	fxAPI.inoutFree.Call(uintptr(unsafe.Pointer(&outsH)))
	if int32(r) < 0 {
		return fail()
	}
	r, _, _ = fxAPI.graphConfig.Call(gr, 0)
	if int32(r) < 0 {
		return fail()
	}
	return unsafe.Pointer(gr), unsafe.Pointer(srcCtx), true
}

// verifyFramePair 用一对候选偏移向验证图推一个 mono 帧，被接受才算命中。
func verifyFramePair(src unsafe.Pointer, offSR, offCL int) bool {
	frp, _, _ := api.avFrameAlloc.Call()
	if frp == 0 {
		return false
	}
	fr := unsafe.Pointer(frp)
	writeInt32(fr, offFrameNbSamples, 1024)
	writeInt32(fr, offFrameFormat, AVSampleFmtFLT)
	writeInt32(fr, offSR, int32(OutSampleRate))
	writeInt32(fr, offCL+offChOrder, AVChannelOrderNative)
	writeInt32(fr, offCL+offChNbChannels, 1)
	writeUint64(fr, offCL+offChUMask, avChLayoutMono)
	r, _, _ := fxAPI.avFrameGetBuffer.Call(frp, 0)
	if int32(r) < 0 {
		// get_buffer 失败：未分配 buf，帧也未被消耗；回写清零探测字段
		//（写入可能污染了 buf 等指针区域），再安全释放
		writeInt32(fr, offSR, 0)
		writeInt32(fr, offCL+offChOrder, 0)
		writeInt32(fr, offCL+offChNbChannels, 0)
		writeUint64(fr, offCL+offChUMask, 0)
		api.avFrameFree.Call(uintptr(unsafe.Pointer(&frp)))
		return false
	}
	r, _, _ = fxAPI.buffersrcAddFrame.Call(uintptr(src), frp, 0)
	if int32(r) == 0 {
		return true // 成功：帧所有权已移交滤镜图
	}
	// 失败时 buffersrc 是否已消耗帧不明确，为避免双重释放此处选择泄漏一帧
	//（一次性探测，代价可忽略）
	return false
}

const avErrEAGAIN = -11 // AVERROR(EAGAIN)

// FX 一个变速/变调滤镜图实例。仅由播放线程使用（外部 DSP 锁保证不并发 Configure）。
type FX struct {
	graph unsafe.Pointer
	src   unsafe.Pointer // abuffer 上下文
	sink  unsafe.Pointer // abuffersink 上下文

	outFrame unsafe.Pointer // 复用的接收帧
	pending  []float32      // 已拉取未消费的输出样本队列
	pts      int64          // 输入帧递增 pts（time_base=1/sampleRate）

	sampleRate int     // 输入/输出采样率，影响 asetrate/aresample/abuffer/帧元数据，默认 OutSampleRate
	cfgTempo   float64 // 缓存最后配置的速度，供采样率变化时重建图
	cfgPitch   int     // 缓存最后配置的变调
}

// atempoChain 把倍率 x 拆成若干段 [0.5,2] 内的 atempo 串联。
func atempoChain(x float64) string {
	s := ""
	for x > 2.0 {
		s += "atempo=2.0,"
		x /= 2.0
	}
	for x < 0.5 {
		s += "atempo=0.5,"
		x /= 0.5
	}
	return s + fmt.Sprintf("atempo=%.6f", x)
}

// cstr 分配一个调用期间有效的 C 字符串。
func cstr(s string) *byte {
	p, err := syscall.BytePtrFromString(s)
	if err != nil {
		return nil
	}
	return p
}

// avstrdup 通过 av_strdup 复制字符串（与 avfilter_inout_free 的 av_free 配对）。
func avstrdup(s string) unsafe.Pointer {
	r, _, _ := fxAPI.avStrdup.Call(uintptr(unsafe.Pointer(cstr(s))))
	return unsafe.Pointer(r)
}

// formatSuffix 返回链尾的格式归一化滤镜（aformat）。
// macOS 版 FFmpeg 只编入了 atempo/asetrate/aresample/anull（见 scripts/build-ffmpeg-macos.sh），
// 没有 aformat——此时必须省略，否则整条链解析失败（FILTER_NOT_FOUND），
// 会退回手写 WSOLA 并在块边界产生爆音。本链路的输入输出本来都是 flt 交错立体声 44100，
// 省略后格式仍一致，不需要额外归一化。
func (f *FX) formatSuffix() string {
	r, _, _ := fxAPI.getByName.Call(uintptr(unsafe.Pointer(cstr("aformat"))))
	if r == 0 {
		return ""
	}
	return fmt.Sprintf(",aformat=sample_fmts=flt:channel_layouts=stereo:sample_rates=%d", f.sampleRate)
}

// SetSampleRate 设置输入/输出采样率。若滤镜图已配置则用缓存的 tempo/pitch 重建；
// 否则仅记录，下次 Configure 时生效。
func (f *FX) SetSampleRate(rate int) {
	if rate <= 0 || rate == f.sampleRate {
		return
	}
	f.sampleRate = rate
	if f.graph != nil {
		f.Configure(f.cfgTempo, f.cfgPitch)
	}
}

// Configure 以给定速度/变调重建滤镜图（重建即清状态，与旧 Go 实现的 reset 语义一致）。
func (f *FX) Configure(tempo float64, pitch int) error {
	f.cfgTempo, f.cfgPitch = tempo, pitch
	f.Close()
	if !FXAvailable() {
		return fmt.Errorf("avfilter 不可用")
	}
	sr := f.sampleRate
	if sr <= 0 {
		sr = OutSampleRate
		f.sampleRate = sr
	}
	R := math.Pow(2, float64(pitch)/12.0)
	chain := atempoChain(tempo)
	if pitch != 0 {
		// asetrate 变调（时长随之变化）→ aresample 回原采样率 → atempo 还原时长并变速
		chain = fmt.Sprintf("asetrate=%d*%.8f,aresample=%d,", sr, R, sr) + atempoChain(tempo/R)
	}
	chain += f.formatSuffix()

	g, _, _ := fxAPI.graphAlloc.Call()
	if g == 0 {
		return fmt.Errorf("avfilter_graph_alloc 失败")
	}
	f.graph = unsafe.Pointer(g)

	// abuffer 源
	srcFilt, _, _ := fxAPI.getByName.Call(uintptr(unsafe.Pointer(cstr("abuffer"))))
	srcArgs := cstr(fmt.Sprintf("time_base=1/%d:sample_rate=%d:sample_fmt=flt:channel_layout=stereo", sr, sr))
	var srcCtx uintptr
	r, _, _ := fxAPI.graphCreateFilter.Call(
		uintptr(unsafe.Pointer(&srcCtx)), srcFilt,
		uintptr(unsafe.Pointer(cstr("in"))), uintptr(unsafe.Pointer(srcArgs)), 0, g)
	if int32(r) < 0 {
		f.Close()
		return fmt.Errorf("创建 abuffer 失败: %d", int32(r))
	}
	f.src = unsafe.Pointer(srcCtx)

	// abuffersink 宿
	sinkFilt, _, _ := fxAPI.getByName.Call(uintptr(unsafe.Pointer(cstr("abuffersink"))))
	var sinkCtx uintptr
	r, _, _ = fxAPI.graphCreateFilter.Call(
		uintptr(unsafe.Pointer(&sinkCtx)), sinkFilt,
		uintptr(unsafe.Pointer(cstr("out"))), 0, 0, g)
	if int32(r) < 0 {
		f.Close()
		return fmt.Errorf("创建 abuffersink 失败: %d", int32(r))
	}
	f.sink = unsafe.Pointer(sinkCtx)

	// inout 链表：outputs 接源（作为链起点），inputs 接宿（作为链终点）
	outs, _, _ := fxAPI.inoutAlloc.Call()
	ins, _, _ := fxAPI.inoutAlloc.Call()
	if outs == 0 || ins == 0 {
		f.Close()
		return fmt.Errorf("avfilter_inout_alloc 失败")
	}
	// AVFilterInOut 布局：name@0, filter_ctx@8, pad_idx@16, next@24
	writePtr(unsafe.Pointer(outs), 0, avstrdup("in"))
	writePtr(unsafe.Pointer(outs), 8, f.src)
	writeInt32(unsafe.Pointer(outs), 16, 0)
	writePtr(unsafe.Pointer(outs), 24, nil)
	writePtr(unsafe.Pointer(ins), 0, avstrdup("out"))
	writePtr(unsafe.Pointer(ins), 8, f.sink)
	writeInt32(unsafe.Pointer(ins), 16, 0)
	writePtr(unsafe.Pointer(ins), 24, nil)

	insH, outsH := ins, outs // parse_ptr 会改写指针为链表剩余部分
	r, _, _ = fxAPI.graphParsePtr.Call(g, uintptr(unsafe.Pointer(cstr(chain))),
		uintptr(unsafe.Pointer(&insH)), uintptr(unsafe.Pointer(&outsH)), 0)
	// 释放 inout（无论成败）
	fxAPI.inoutFree.Call(uintptr(unsafe.Pointer(&insH)))
	fxAPI.inoutFree.Call(uintptr(unsafe.Pointer(&outsH)))
	if int32(r) < 0 {
		f.Close()
		return fmt.Errorf("解析滤镜链失败: %d (%s)", int32(r), chain)
	}
	r, _, _ = fxAPI.graphConfig.Call(g, 0)
	if int32(r) < 0 {
		f.Close()
		return fmt.Errorf("配置滤镜图失败: %d", int32(r))
	}

	fr, _, _ := api.avFrameAlloc.Call()
	if fr == 0 {
		f.Close()
		return fmt.Errorf("av_frame_alloc 失败")
	}
	f.outFrame = unsafe.Pointer(fr)
	f.pending = f.pending[:0]
	f.pts = 0
	return nil
}

// push 把一帧交错 float32 立体声送入滤镜图源（帧所有权移交 ffmpeg）。
func (f *FX) push(in []float32) error {
	nb := len(in) / 2
	frp, _, _ := api.avFrameAlloc.Call()
	if frp == 0 {
		return fmt.Errorf("av_frame_alloc 失败")
	}
	fr := unsafe.Pointer(frp)
	offCL := frameOff.chLayout
	writeInt32(fr, offFrameNbSamples, int32(nb))
	writeInt32(fr, offFrameFormat, AVSampleFmtFLT)
	writeInt32(fr, frameOff.sampleRate, int32(f.sampleRate))
	writeInt32(fr, offCL+offChOrder, AVChannelOrderNative)
	writeInt32(fr, offCL+offChNbChannels, 2)
	writeUint64(fr, offCL+offChUMask, avChLayoutStereo)
	r, _, _ := fxAPI.avFrameGetBuffer.Call(frp, 0)
	if int32(r) < 0 {
		api.avFrameFree.Call(uintptr(unsafe.Pointer(&frp)))
		return fmt.Errorf("av_frame_get_buffer 失败: %d", int32(r))
	}
	dst := unsafe.Slice((*float32)(readPtr(fr, offFrameData)), nb*2)
	copy(dst, in)
	// flags=0：所有权移交，ffmpeg 用完后自行释放（无泄漏、无生命周期问题）
	// 注意 av_buffersrc_add_frame_flags 是三参函数，flags 必须显式传 0——
	// 少传参数会让 flags 读到寄存器残留垃圾，可能绕过格式校验把非法帧送进图而崩溃
	r, _, _ = fxAPI.buffersrcAddFrame.Call(uintptr(f.src), frp, 0)
	if int32(r) < 0 {
		api.avFrameFree.Call(uintptr(unsafe.Pointer(&frp)))
		return fmt.Errorf("buffersrc_add_frame 失败: %d", int32(r))
	}
	f.pts += int64(nb)
	return nil
}

// drain 从滤镜图宿端拉取所有已就绪帧，追加到 pending。
func (f *FX) drain() {
	frp := uintptr(f.outFrame)
	for {
		r, _, _ := fxAPI.buffersinkGetFrame.Call(uintptr(f.sink), frp)
		if int32(r) < 0 {
			return // EAGAIN（暂无更多）或 EOF
		}
		nb := int(readInt32(f.outFrame, offFrameNbSamples))
		if nb > 0 {
			src := unsafe.Slice((*float32)(readPtr(f.outFrame, offFrameData)), nb*2)
			f.pending = append(f.pending, src...)
		}
		fxAPI.avFrameUnref.Call(frp)
	}
}

// Process 送入一块交错 float32 立体声，从 out 返回滤波输出（样本数）。
// 输出可能比输入多（慢速）或少（快速），由 atempo 内部缓冲调节。
func (f *FX) Process(in, out []float32) int {
	if f.graph == nil {
		return 0
	}
	if len(in) > 0 {
		if err := f.push(in); err != nil {
			fxLastErr = err
			return 0
		}
	}
	f.drain()
	n := len(out)
	if len(f.pending) < n {
		n = len(f.pending)
	}
	copy(out, f.pending[:n])
	copy(f.pending, f.pending[n:])
	f.pending = f.pending[:len(f.pending)-n]
	return n
}

// Flush 送 EOF 并排空内部残余（曲尾调用），返回残余样本数。
func (f *FX) Flush(out []float32) int {
	if f.graph == nil {
		return 0
	}
	fxAPI.buffersrcAddFrame.Call(uintptr(f.src), 0, 0) // NULL 帧 = EOF
	f.drain()
	n := len(out)
	if len(f.pending) < n {
		n = len(f.pending)
	}
	copy(out, f.pending[:n])
	f.pending = f.pending[:0]
	return n
}

// Close 释放滤镜图（保留 outFrame 复用）。
func (f *FX) Close() {
	if f.graph != nil {
		g := f.graph
		fxAPI.graphFree.Call(uintptr(unsafe.Pointer(&g)))
		f.graph = nil
		f.src, f.sink = nil, nil
	}
	f.pending = f.pending[:0]
}

// Destroy 释放全部资源（换轨道时由引擎调用）。
func (f *FX) Destroy() {
	f.Close()
	if f.outFrame != nil {
		frp := uintptr(f.outFrame)
		api.avFrameFree.Call(uintptr(unsafe.Pointer(&frp)))
		f.outFrame = nil
	}
}

// fxLastErr 记录最近一次 FX 自检失败原因（诊断用）。
var fxLastErr error

// FXLastErr 返回最近一次 NewFX 失败的原因（nil 表示成功）。
func FXLastErr() error { return fxLastErr }

// FXDiagInfo 返回 FX 加载/偏移探测状态（诊断用）。
func FXDiagInfo() string {
	return fmt.Sprintf("dll=%v available=%v sampleRateOff=%d chLayoutOff=%d",
		fxAPI.dll != nil, FXAvailable(), frameOff.sampleRate, frameOff.chLayout)
}

// NewFX 创建并自检一个 FX（tempo=1, pitch=0 直通，推 1024 帧应能取出输出）。
// 自检失败（DLL 版本不符、ABI 偏移错位等）返回 nil，调用方回退 Go 实现。
func NewFX() *FX {
	fxLastErr = nil
	if !FXAvailable() {
		fxLastErr = fmt.Errorf("avfilter 不可用")
		return nil
	}
	f := &FX{sampleRate: OutSampleRate}
	if err := f.Configure(1.0, 0); err != nil {
		fxLastErr = err
		return nil
	}
	test := make([]float32, 1024*2)
	out := make([]float32, 4096*2)
	got := 0
	for i := 0; i < 4 && got == 0; i++ {
		got = f.Process(test, out)
	}
	if got <= 0 {
		fxLastErr = fmt.Errorf("自检无输出")
		f.Destroy()
		return nil
	}
	return f
}

// fxOnce 全局只自检一次（NewFX 每次重建图即可，但可用性判断一次足够）。
var fxOnce = sync.OnceValue(func() bool { return NewFX() != nil })

// FXUsable 报告 avfilter FX 经自检后是否真正可用（进程内只测一次）。
func FXUsable() bool {
	EnsureLoaded() // 确保 avfilter 已被 loadFX 尝试加载
	return fxOnce()
}

package main

import (
	"math"
	"sync"

	"orin-player/libav"
)

// dsp.go：音频效果处理链（10 段图形均衡器 + 三段 tone 均衡器 + 播放速度），
// 作用于 s16Reader 输出的 float32 立体声。
// 均衡器用 RBJ 双二阶滤波器（peaking / shelving），Gain 范围 -12..+12 dB；
// 播放速度用线性插值重采样实现（改变速度与音调），范围 0.5x..2.0x，默认 1.0x。
// 处理顺序：图形 EQ -> tone EQ -> 重采样。

// DSP 频段频率（Hz）
const (
	dspSR          = 44100 // 处理采样率（与 engineSampleRate 一致）
	dspBandCount   = 10    // 图形 EQ 频段数
	dspToneLowFreq = 100   // tone 低音 shelving 转折频率
	dspToneMidFreq = 1000  // tone 中音 peaking 中心频率
	dspToneHiFreq  = 8000  // tone 高音 shelving 转折频率
)

// dspBandFreqs 图形 EQ 各频段中心频率（Hz）
var dspBandFreqs = [dspBandCount]float64{31, 62, 125, 250, 500, 1000, 2000, 4000, 8000, 16000}

// biquad 一个 RBJ 双二阶滤波器（直接 I 型），支持每声道独立状态。
type biquad struct {
	b0, b1, b2 float64
	a1, a2     float64
	x1L, x2L, y1L, y2L float64
	x1R, x2R, y1R, y2R float64
}

// setPeaking 配置 peaking（钟形）滤波器。
func (q *biquad) setPeaking(f, gainDB, qfactor, sr float64) {
	A := math.Pow(10, gainDB/40)
	omega := 2 * math.Pi * f / sr
	alpha := math.Sin(omega) / (2 * qfactor)
	cosw := math.Cos(omega)
	a0 := 1 + alpha/A
	q.b0 = (1 + alpha*A) / a0
	q.b1 = (-2 * cosw) / a0
	q.b2 = (1 - alpha*A) / a0
	q.a1 = (-2 * cosw) / a0
	q.a2 = (1 - alpha/A) / a0
}

// setLoShelf 配置低音 shelving 滤波器（固定 Q≈0.707）。
func (q *biquad) setLoShelf(f, gainDB, sr float64) {
	A := math.Pow(10, gainDB/40)
	omega := 2 * math.Pi * f / sr
	alpha := math.Sin(omega) / 2 * math.Sqrt2
	cosw := math.Cos(omega)
	sm := 2 * math.Sqrt2 * alpha
	a0 := (A + 1) + (A-1)*cosw + sm*math.Sqrt(A)
	q.b0 = A * ((A + 1) - (A-1)*cosw + sm*math.Sqrt(A)) / a0
	q.b1 = 2 * A * ((A - 1) - (A+1)*cosw) / a0
	q.b2 = A * ((A + 1) - (A-1)*cosw - sm*math.Sqrt(A)) / a0
	q.a1 = -2 * ((A - 1) + (A+1)*cosw) / a0
	q.a2 = ((A + 1) + (A-1)*cosw - sm*math.Sqrt(A)) / a0
}

// setHiShelf 配置高音 shelving 滤波器（固定 Q≈0.707）。
func (q *biquad) setHiShelf(f, gainDB, sr float64) {
	A := math.Pow(10, gainDB/40)
	omega := 2 * math.Pi * f / sr
	alpha := math.Sin(omega) / 2 * math.Sqrt2
	cosw := math.Cos(omega)
	sm := 2 * math.Sqrt2 * alpha
	a0 := (A + 1) - (A-1)*cosw + sm*math.Sqrt(A)
	q.b0 = A * ((A + 1) + (A-1)*cosw + sm*math.Sqrt(A)) / a0
	q.b1 = -2 * A * ((A - 1) + (A+1)*cosw) / a0
	q.b2 = A * ((A + 1) + (A-1)*cosw - sm*math.Sqrt(A)) / a0
	q.a1 = 2 * ((A - 1) - (A+1)*cosw) / a0
	q.a2 = ((A + 1) - (A-1)*cosw - sm*math.Sqrt(A)) / a0
}

// processS 处理一段交错立体声 float32（长度必须为偶数）。
func (q *biquad) processS(data []float32) {
	n := len(data) / 2
	for i := 0; i < n; i++ {
		xl := float64(data[i*2])
		xr := float64(data[i*2+1])
		// 左声道
		yl := q.b0*xl + q.b1*q.x1L + q.b2*q.x2L - q.a1*q.y1L - q.a2*q.y2L
		q.x2L, q.x1L = q.x1L, xl
		q.y2L, q.y1L = q.y1L, yl
		// 右声道
		yr := q.b0*xr + q.b1*q.x1R + q.b2*q.x2R - q.a1*q.y1R - q.a2*q.y2R
		q.x2R, q.x1R = q.x1R, xr
		q.y2R, q.y1R = q.y1R, yr
		data[i*2] = float32(yl)
		data[i*2+1] = float32(yr)
	}
}

// reset 清空滤波器延迟状态（新轨道 / Seek 时调用）。
func (q *biquad) reset() {
	q.x1L, q.x2L, q.y1L, q.y2L = 0, 0, 0, 0
	q.x1R, q.x2R, q.y1R, q.y2R = 0, 0, 0, 0
}

// GraphEQ 10 段图形均衡器（每个频段一个 peaking 滤波器，Q=1.0）。
type GraphEQ struct {
	q    [dspBandCount]biquad
	gain [dspBandCount]float64 // 缓存当前各段增益（dB）
	sr   float64               // 缓存当前采样率（变化时强制重算）
}

func newGraphEQ() *GraphEQ {
	e := &GraphEQ{}
	var g [dspBandCount]float64
	e.setGains(g, dspSR)
	return e
}

// setGains 更新各频段增益（dB），仅在增益或采样率变化时重算系数。
func (e *GraphEQ) setGains(g [dspBandCount]float64, sr float64) {
	changed := sr != e.sr
	if !changed {
		for i := 0; i < dspBandCount; i++ {
			if g[i] != e.gain[i] {
				changed = true
				break
			}
		}
	}
	if !changed {
		return
	}
	e.sr = sr
	for i := 0; i < dspBandCount; i++ {
		e.q[i].setPeaking(dspBandFreqs[i], g[i], 1.0, sr)
		e.gain[i] = g[i]
	}
}

// apply 就地处理。
func (e *GraphEQ) apply(data []float32) {
	for i := 0; i < dspBandCount; i++ {
		e.q[i].processS(data)
	}
}

// ToneEQ 三段 tone 均衡器（低音 shelving / 中音 peaking / 高音 shelving），供旋钮独立调节。
type ToneEQ struct {
	low, mid, high biquad
	lo, mo, hi     float64 // 缓存当前增益（dB）
	sr             float64 // 缓存当前采样率（变化时强制重算）
}

func newToneEQ() *ToneEQ {
	e := &ToneEQ{}
	e.setGains(0, 0, 0, dspSR)
	return e
}

// setGains 更新三频增益（dB），仅在增益或采样率变化时重算系数。
func (e *ToneEQ) setGains(low, mid, high, sr float64) {
	if low == e.lo && mid == e.mo && high == e.hi && sr == e.sr {
		return
	}
	e.low.setLoShelf(dspToneLowFreq, low, sr)
	e.mid.setPeaking(dspToneMidFreq, mid, 0.9, sr)
	e.high.setHiShelf(dspToneHiFreq, high, sr)
	e.lo, e.mo, e.hi, e.sr = low, mid, high, sr
}

// apply 就地处理。
func (e *ToneEQ) apply(data []float32) {
	e.low.processS(data)
	e.mid.processS(data)
	e.high.processS(data)
}

// SpeedResampler Catmull-Rom 三次插值重采样，用于变调（ratio=2^(pitch/12)）。
// 相比线性插值，三次插值的高频镜像（aliasing）低约 20dB+，消除变调时的金属感杂音。
type SpeedResampler struct {
	speed float64
	// 跨块状态
	frac  float64 // 下一个应输出的源位置（相对当前块首；-1<=frac<0 表示落在上块尾帧与首帧之间）
	prevL float32  // 上一输入块最后一帧样本
	prevR float32
}

// process 把输入块 in 重采样到 out，返回写入 out 的元素数（交错 float32）。
// 输出帧数 ≈ 输入帧数 / speed。块边界处对缺失邻点做边缘钳制（每 4096 帧最多 1 样本近似，不可闻）。
func (r *SpeedResampler) process(in []float32, out []float32) int {
	n := len(in) / 2
	if n == 0 {
		return 0
	}
	speed := r.speed
	pos := r.frac
	oi := 0
	last := n - 1
	// get 取第 j 帧（支持 j=-1 取上块尾帧；j>last 钳制到块尾）
	getL := func(j int) float64 {
		if j < 0 {
			return float64(r.prevL)
		}
		if j > last {
			return float64(in[last*2])
		}
		return float64(in[j*2])
	}
	getR := func(j int) float64 {
		if j < 0 {
			return float64(r.prevR)
		}
		if j > last {
			return float64(in[last*2+1])
		}
		return float64(in[j*2+1])
	}
	for pos < float64(last) {
		i := int(math.Floor(pos))
		f := pos - float64(i)
		// Catmull-Rom：p(f)=p1+0.5f((p2-p0)+f(2p0-5p1+4p2-p3+f(3(p1-p2)+p3-p0)))
		l0, l1, l2, l3 := getL(i-1), getL(i), getL(i+1), getL(i+2)
		r0, r1, r2, r3 := getR(i-1), getR(i), getR(i+1), getR(i+2)
		out[oi*2] = float32(l1 + 0.5*f*((l2-l0)+f*(2*l0-5*l1+4*l2-l3+f*(3*(l1-l2)+l3-l0))))
		out[oi*2+1] = float32(r1 + 0.5*f*((r2-r0)+f*(2*r0-5*r1+4*r2-r3+f*(3*(r1-r2)+r3-r0))))
		oi++
		pos += speed
	}
	r.frac = pos - float64(n)
	r.prevL = in[last*2]
	r.prevR = in[last*2+1]
	return oi * 2
}

// reset 重置重采样器（新轨道开始时调用）。
func (r *SpeedResampler) reset() {
	r.frac = 0
	r.prevL, r.prevR = 0, 0
}

// ============================================================================
// TimeStretcher — 真 WSOLA（波形相似重叠相加）流式时间拉伸。
// 作用：改变时长而不改变音调（变速不变调），或配合重采样还原时长（变调不变速）。
// 原理：输出按固定“合成跳”hopS 前进；每个合成窗从输入取一段“分析窗”（win 帧），
//   用 Hann 加权重叠相加到输出。分析跳 hopAf=hopS/ratio 随 ratio 变化，
//   从而输出时长 = 输入时长 × ratio。
// 关键（此前缺失导致嗞嗞声）：每个分析窗的落点不是机械固定的，而是在 ±maxDev
//   范围内搜索与“上一窗尾部”波形相似度（归一化互相关）最高的位置——
//   使相邻窗在重叠区相位连续，消除周期性的相位突变杂音。
// 仅由播放线程调用，状态内部自洽；控制线程通过 setRatio/reset 修改。
// ============================================================================

// wsolaWin 分析窗长（帧，≈46ms @44.1k，足以容纳约 43Hz 以上的基音周期）；
// wsolaHopS 合成跳 = win/4（75% 重叠，半幅 Hann OLA 恒增益≈1）；
// wsolaMaxDev 落点搜索半径；wsolaCorr 互相关长度 = 重叠区长度。
const (
	wsolaWin    = 2048
	wsolaHopS   = wsolaWin / 4  // 512
	wsolaMaxDev = wsolaWin / 8  // ±256 帧 ≈ ±5.8ms
	wsolaCorr   = wsolaWin - wsolaHopS // 1536
)

type TimeStretcher struct {
	ratio float64   // 输出帧数/输入帧数；>1 变慢(拉长)，<1 变快(压缩)
	hopAf float64   // 分析跳（浮点，避免取整累计漂移）= wsolaHopS/ratio
	hann  []float32 // 半幅 Hann 窗（交错，2*wsolaWin 个样本）

	// 输入：inHold 保存从绝对输入帧 inBase 开始的连续帧。
	inHold []float32
	inBase int
	inEnd  int // inHold 有效帧数

	// 输出：outAcc 保存从绝对输出帧 outBase 开始的合成帧。
	outAcc  []float32
	outBase int
	outEnd  int // outAcc 有效帧数

	// 游标（绝对帧）
	readPos  float64 // 下一个分析窗起点（输入，浮点）
	synPos   int     // 下一个合成窗起点（输出）

	// 上一分析窗的单声道混音（wsolaWin 帧），供相似度搜索参照
	prevMono []float32
	hasPrev  bool
}

func newTimeStretcher() *TimeStretcher {
	t := &TimeStretcher{
		ratio:    1,
		hopAf:    wsolaHopS,
		hann:     make([]float32, wsolaWin*2),
		inHold:   make([]float32, (wsolaWin*4)*2),
		outAcc:   make([]float32, (wsolaWin*4)*2),
		prevMono: make([]float32, wsolaWin),
	}
	// 半幅 Hann：4 窗重叠相加后 DC≈1，输出不翻倍削波
	for i := 0; i < wsolaWin; i++ {
		w := float32(0.25 - 0.25*math.Cos(2*math.Pi*float64(i)/(wsolaWin-1)))
		t.hann[i*2] = w
		t.hann[i*2+1] = w
	}
	return t
}

// setRatio 设置拉伸比（输出/输入帧数），改变时重置状态（不在此处改，调用方随后 reset）。
func (t *TimeStretcher) setRatio(r float64) {
	if r < 0.25 {
		r = 0.25
	} else if r > 4.0 {
		r = 4.0
	}
	if t.ratio == r {
		return
	}
	t.ratio = r
	t.hopAf = float64(wsolaHopS) / r
}

// reset 清空所有状态（改变 ratio / 换轨 / seek 时调用）。
func (t *TimeStretcher) reset() {
	t.readPos = 0
	t.synPos = 0
	t.inBase, t.inEnd = 0, 0
	t.outBase, t.outEnd = 0, 0
	t.hasPrev = false
	for i := range t.outAcc {
		t.outAcc[i] = 0
	}
	for i := range t.inHold {
		t.inHold[i] = 0
	}
	for i := range t.prevMono {
		t.prevMono[i] = 0
	}
}

// write 送入交错立体声输入帧，逐个放合成窗。输出空间不足或输入不足时暂停，留给下次。
func (t *TimeStretcher) write(in []float32) {
	nin := len(in) / 2
	if nin == 0 {
		return
	}
	// 追加输入；空间不足则压缩（readPos-maxDev 之前的帧已不可能再用）
	reclaim := int(t.readPos) - wsolaMaxDev
	if reclaim > t.inBase {
		c := reclaim - t.inBase
		if c > t.inEnd {
			c = t.inEnd
		}
		copy(t.inHold, t.inHold[c*2:])
		t.inEnd -= c
		t.inBase = reclaim
	}
	if t.inEnd+nin > len(t.inHold)/2 {
		ng := make([]float32, (t.inEnd+nin+wsolaWin*2)*2)
		copy(ng, t.inHold[:t.inEnd*2])
		t.inHold = ng
	}
	copy(t.inHold[t.inEnd*2:], in)
	t.inEnd += nin

	availEnd := func() int { return t.inBase + t.inEnd }
	// 逐个放合成窗
	for {
		// 输出缓冲剩余空间是否够放一个窗
		di := t.synPos - t.outBase
		if di+wsolaWin > len(t.outAcc)/2 {
			break // 需等 read 腾出空间
		}
		ws := int(t.readPos + 0.5)
		// 搜索偏移的可行范围：保证 [ws+δ, ws+δ+win) 全部落在已有输入内
		lo := t.inBase - ws
		if lo < -wsolaMaxDev {
			lo = -wsolaMaxDev
		}
		hi := availEnd() - wsolaWin - ws
		if hi > wsolaMaxDev {
			hi = wsolaMaxDev
		}
		if hi < lo {
			break // 输入不足，等下次
		}
		dev := 0
		if t.hasPrev {
			dev = t.searchBest(ws, lo, hi)
		}
		t.place(ws + dev)
		t.storeMono(ws + dev)
		t.readPos += t.hopAf
		t.synPos += wsolaHopS
	}
}

// searchBest 在 [lo,hi] 偏移内搜索与上一窗尾部波形最相似（归一化互相关最大）的落点。
// 参照物是上一分析窗的尾部（= 当前输出重叠区正在播放的内容），
// 新窗头部与它越相似，重叠相加后相位越连续。粗搜步长 2 后再 ±1 精化，控制计算量。
func (t *TimeStretcher) searchBest(ws, lo, hi int) int {
	ref := t.prevMono[wsolaHopS:] // 上一窗尾部，长度 wsolaCorr
	var eR float64
	for _, v := range ref {
		eR += float64(v) * float64(v)
	}
	corr := func(dev int) float64 {
		si := (ws + dev - t.inBase) * 2
		var dot, eC float64
		for k := 0; k < wsolaCorr; k++ {
			m := float64(t.inHold[si+k*2]+t.inHold[si+k*2+1]) * 0.5
			r := float64(ref[k])
			dot += m * r
			eC += m * m
		}
		return dot / (math.Sqrt(eR*eC) + 1e-9)
	}
	best, bestScore := 0, -2.0
	for d := lo; d <= hi; d += 2 {
		if s := corr(d); s > bestScore {
			bestScore, best = s, d
		}
	}
	for d := best - 1; d <= best+1; d++ {
		if d < lo || d > hi || d == best {
			continue
		}
		if s := corr(d); s > bestScore {
			bestScore, best = s, d
		}
	}
	return best
}

// storeMono 记录本次实际放置的分析窗的单声道混音，供下一窗搜索参照。
func (t *TimeStretcher) storeMono(ws int) {
	si := (ws - t.inBase) * 2
	for k := 0; k < wsolaWin; k++ {
		t.prevMono[k] = (t.inHold[si+k*2] + t.inHold[si+k*2+1]) * 0.5
	}
	t.hasPrev = true
}

// place 把一个分析窗（输入绝对帧 ws 起，win 帧）用 Hann 加权重叠相加到输出 synPos。
func (t *TimeStretcher) place(ws int) {
	si := (ws - t.inBase) * 2        // 输入交错下标
	di := (t.synPos - t.outBase) * 2 // 输出交错下标
	w := t.hann
	// 若目标区前存在“空洞”（旧缓冲压缩后的残留），先清零，避免叠加到陈旧数据
	if di > t.outEnd*2 {
		for i := t.outEnd * 2; i < di; i++ {
			t.outAcc[i] = 0
		}
		t.outEnd = di / 2
	}
	if t.synPos+wsolaWin > t.outBase+t.outEnd {
		t.outEnd = t.synPos + wsolaWin - t.outBase
	}
	for j := 0; j < wsolaWin; j++ {
		t.outAcc[di+j*2] += t.inHold[si+j*2] * w[j*2]
		t.outAcc[di+j*2+1] += t.inHold[si+j*2+1] * w[j*2+1]
	}
}

// read 读取已最终确定的输出帧到 out，返回写入的交错样本数。
// 绝对输出帧 < synPos 已全部确定（未来的窗从 synPos 之后才开始）；据此交付并压缩缓冲。
func (t *TimeStretcher) read(out []float32) int {
	emitF := t.synPos - t.outBase // 可交付帧
	if emitF > t.outEnd {
		emitF = t.outEnd
	}
	if emitF > len(out)/2 {
		emitF = len(out) / 2
	}
	if emitF <= 0 {
		return 0
	}
	copy(out, t.outAcc[:emitF*2])
	t.outBase += emitF
	rest := t.outEnd - emitF
	if rest > 0 {
		copy(t.outAcc, t.outAcc[emitF*2:])
	}
	t.outEnd = rest
	return emitF * 2
}

// DSP 完整的音频效果处理链。
// 播放线程（oto 后台 Read）调用 Process；控制线程调用 SetEQ/SetTone/SetTempo/SetPitch/SetEQMode，用读写锁防护。
// EQ 模式开关：eqMode=true 时图形 EQ 生效、tone 失效；eqMode=false 时反之（与前端开关联动）。
// 变调与变速互相独立：
//   - pitch（半音）经重采样改变音调，再由 WSOLA 时间拉伸还原时长 → 变调不变速；
//   - tempo（速度倍率）只经 WSOLA 时间拉伸 → 变速不变调。
// 处理顺序：图形 EQ -> tone EQ -> 重采样(音调) -> WSOLA(变速/还原时长)。
type DSP struct {
	mu         sync.RWMutex
	sampleRate float64 // 当前处理采样率（影响 EQ/tone 滤波器系数）
	geq        GraphEQ
	tone   ToneEQ
	eqMode bool      // 图形 EQ 生效开关
	geqOn  bool      // 是否存在非零图形 EQ 增益
	toneOn bool      // 是否存在非零 tone 增益
	g      [dspBandCount]float64 // 图形 EQ 当前增益
	lo, mo, hi float64 // tone 当前增益

	// 变调 / 变速（互相独立）
	pitch  int          // 半音 -12..+12
	tempo  float64      // 速度倍率 0.5..2.0
	rate   SpeedResampler // 音调重采样（ratio=2^(pitch/12)）
	st     TimeStretcher  // WSOLA 时间拉伸（ratio=2^(pitch/12)/tempo）
	rateBuf []float32    // 重采样输出的中间缓冲（供 WSOLA 输入）

	// fx 为 avfilter 专业变速/变调链路（atempo/asetrate，ffmpeg 官方实现）。
	// 非 nil 时优先于上面的 Go 手写链路；avfilter DLL 缺失或自检失败时为 nil，自动回退。
	fx *libav.FX
}

func newDSP() *DSP {
	d := &DSP{sampleRate: dspSR, tempo: 1.0, rate: SpeedResampler{speed: 1.0},
		geq: *newGraphEQ(), tone: *newToneEQ(), eqMode: true,
		st: *newTimeStretcher(),
		rateBuf: make([]float32, 16384)}
	if libav.FXUsable() {
		d.fx = libav.NewFX()
	}
	d.resetStretch()
	return d
}

// resetStretch 重置重采样与 WSOLA（改变变调或变速时调用，清中间状态防毛刺）。
func (d *DSP) resetStretch() {
	d.st.reset()
}

// pitchRatio 半音 → 重采样倍率 R=2^(pitch/12)。
func pitchRatio(pitch int) float64 {
	return math.Pow(2, float64(pitch)/12.0)
}

// SetSampleRate 更新处理采样率，并重算 EQ/tone 滤波器系数（系数依赖采样率）。
func (d *DSP) SetSampleRate(rate int) {
	if rate <= 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	sr := float64(rate)
	if sr == d.sampleRate {
		return
	}
	d.sampleRate = sr
	d.geq.setGains(d.g, sr)
	d.tone.setGains(d.lo, d.mo, d.hi, sr)
	if d.fx != nil {
		d.fx.SetSampleRate(rate)
	}
}

// SetEQMode 设置图形 EQ 是否生效：true=图形EQ生效（tone 失效），false=tone 生效（图形EQ失效）。
func (d *DSP) SetEQMode(on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	changed := d.eqMode != on
	d.eqMode = on
	// 切换模式时复位滤波器状态，避免毛刺
	if changed {
		for i := 0; i < dspBandCount; i++ {
			d.geq.q[i].reset()
		}
		d.tone.low.reset()
		d.tone.mid.reset()
		d.tone.high.reset()
	}
}

// SetEQ 设置 10 段图形均衡器增益（dB），立即对后续播放生效。
func (d *DSP) SetEQ(g [dspBandCount]float64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.geq.setGains(g, d.sampleRate)
	d.g = g
	d.geqOn = false
	for i := 0; i < dspBandCount; i++ {
		if g[i] != 0 {
			d.geqOn = true
			break
		}
	}
}

// SetTone 设置三段 tone 均衡器增益（dB），旋钮独立调节。
func (d *DSP) SetTone(low, mid, high float64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tone.setGains(low, mid, high, d.sampleRate)
	d.lo, d.mo, d.hi = low, mid, high
	d.toneOn = low != 0 || mid != 0 || high != 0
}

// SetTempo 设置速度倍率（0.5..2.0，变速不变调）。
func (d *DSP) SetTempo(tempo float64) {
	if tempo < 0.5 {
		tempo = 0.5
	} else if tempo > 2.0 {
		tempo = 2.0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.tempo == tempo {
		return
	}
	d.tempo = tempo
	if d.fx != nil {
		d.fx.Configure(tempo, d.pitch) // avfilter 链路：重建图即清状态
		return
	}
	d.rate.speed = pitchRatio(d.pitch)     // 重采样倍率仅由音调决定
	d.st.setRatio(pitchRatio(d.pitch) / tempo) // WSOLA 还原时长 + 变速
	d.rate.reset()
	d.st.reset()
}

// SetPitch 设置变调（半音，-12..+12，变调不变速）。
func (d *DSP) SetPitch(pitch int) {
	if pitch < -12 {
		pitch = -12
	} else if pitch > 12 {
		pitch = 12
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pitch == pitch {
		return
	}
	d.pitch = pitch
	if d.fx != nil {
		d.fx.Configure(d.tempo, pitch)
		return
	}
	R := pitchRatio(pitch)
	d.rate.speed = R
	d.st.setRatio(R / d.tempo)
	d.rate.reset()
	d.st.reset()
}

// EQ 返回当前 10 段图形 EQ 增益（dB）。
func (d *DSP) EQ() [dspBandCount]float64 {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.g
}

// Tone 返回当前三段 tone 增益（dB）。
func (d *DSP) Tone() (lo, mo, hi float64) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.lo, d.mo, d.hi
}

// Tempo 返回当前速度倍率。
func (d *DSP) Tempo() float64 {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.tempo
}

// Pitch 返回当前变调（半音）。
func (d *DSP) Pitch() int {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.pitch
}

// EQMode 返回当前 EQ 模式开关状态（true=图形EQ生效）。
func (d *DSP) EQMode() bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.eqMode
}

// Reset 重置状态（新轨道、Seek 后调用，清空滤波器与重采样/WSOLA 中间状态）。
func (d *DSP) Reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := 0; i < dspBandCount; i++ {
		d.geq.q[i].reset()
	}
	d.tone.low.reset()
	d.tone.mid.reset()
	d.tone.high.reset()
	d.rate.reset()
	d.st.reset()
	if d.fx != nil {
		d.fx.Configure(d.tempo, d.pitch) // 重建图清空 atempo 内部缓冲，防跨轨/Seek 串音
	}
}

// Process 处理一个 float32 交错立体声块。in 就地经 EQ，随后重采样(音调) + WSOLA(变速)写入 out。
// 返回应写入输出流的元素数。EQ 模式：eqMode=true 应用图形 EQ，否则应用 tone。
func (d *DSP) Process(in, out []float32) int {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.eqMode {
		if d.geqOn {
			d.geq.apply(in)
		}
	} else if d.toneOn {
		d.tone.apply(in)
	}
	// 无任何变调/变速：直接拷贝返回
	if d.pitch == 0 && d.tempo == 1.0 {
		copy(out, in)
		return len(in)
	}
	// avfilter 专业链路（atempo/asetrate）
	if d.fx != nil {
		return d.fx.Process(in, out)
	}
	// 回退：变调（重采样）→ 变速（WSOLA）
	nf := d.rate.process(in, d.rateBuf)
	d.st.write(d.rateBuf[:nf])
	return d.st.read(out)
}

// Flush 曲尾排空变速链路内部残余，写入 out 返回样本数（避免结尾被截断）。
func (d *DSP) Flush(out []float32) int {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.pitch == 0 && d.tempo == 1.0 {
		return 0
	}
	if d.fx != nil {
		return d.fx.Flush(out)
	}
	// Go 链路：补零把 WSOLA 尾部的输入推完
	zeros := make([]float32, wsolaWin*2*2)
	d.st.write(zeros)
	return d.st.read(out)
}

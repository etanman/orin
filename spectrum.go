package main

import (
	"math"
	"math/cmplx"
	"sync"
)

// Spectrum 实时频谱分析器：把输入的 s16 交错立体声 PCM 计算为若干对数频段的归一化幅值，
// 供前端按柱状波形绘制。使用 1024 点 FFT + 对数频段聚合。
type Spectrum struct {
	mu sync.Mutex

	numBars   int           // 输出频段数（前端柱数）
	fftSize   int           // FFT 窗口大小（必须是 2 的幂）
	ring      []float64     // 环形缓冲（混音为单声道后写入）
	ringIdx   int
	fillCount int
	levels     []float64     // 当前幅值（0..1）
	fftBuf     []complex128  // FFT 输入缓冲（复用，避免每帧 make 4096）
	outBuf     []float64     // WaveLevels 返回缓冲（复用，避免每帧 make 64）
	sampleRate float64       // 采样率（用于 FFT bin↔频率映射），默认 44100
}

// NewSpectrum 构造 numBars 根的频谱分析器。
func NewSpectrum(numBars int) *Spectrum {
	fft := 4096
	s := &Spectrum{
		numBars:    numBars,
		fftSize:    fft,
		ring:       make([]float64, fft),
		levels:     make([]float64, numBars),
		fftBuf:     make([]complex128, fft),
		outBuf:     make([]float64, numBars),
		sampleRate: 44100,
	}
	return s
}

// SetSampleRate 设置采样率（影响 FFT bin 到频率的映射）。
func (s *Spectrum) SetSampleRate(rate int) {
	if rate <= 0 {
		return
	}
	s.mu.Lock()
	s.sampleRate = float64(rate)
	s.mu.Unlock()
}

// PushS16Frame 输入一帧（左右声道 s16 LE 各一个样本）进行混音并滚动写入环形缓冲。
// decBytes 为该帧的 s16 字节；为提升效率支持一次传入多帧混音数据。
func (s *Spectrum) PushS16Frame(raw []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(raw) / 2 / 2 // 双声道
	for i := 0; i < n; i++ {
		// 左右声道取平均
		l := decodeS16(raw, i*4)
		r := decodeS16(raw, i*4+2)
		v := (float64(l) + float64(r)) * 0.5 / 32768.0
		s.ring[s.ringIdx] = v
		s.ringIdx = (s.ringIdx + 1) % s.fftSize
		if s.fillCount < s.fftSize {
			s.fillCount++
		}
	}
}

func decodeS16(b []byte, off int) int16 {
	return int16(uint16(b[off]) | uint16(b[off+1])<<8)
}

// PushF32Frame 输入 float32 LE 交错立体声（预读器消费侧的数据格式），
// 左右声道取平均后滚动写入环形缓冲。
func (s *Spectrum) PushF32Frame(raw []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(raw) / 8 // 双声道 f32：8 字节/帧
	for i := 0; i < n; i++ {
		o := i * 8
		l := math.Float32frombits(uint32(raw[o]) | uint32(raw[o+1])<<8 | uint32(raw[o+2])<<16 | uint32(raw[o+3])<<24)
		r := math.Float32frombits(uint32(raw[o+4]) | uint32(raw[o+5])<<8 | uint32(raw[o+6])<<16 | uint32(raw[o+7])<<24)
		s.ring[s.ringIdx] = (float64(l) + float64(r)) * 0.5
		s.ringIdx = (s.ringIdx + 1) % s.fftSize
		if s.fillCount < s.fftSize {
			s.fillCount++
		}
	}
}

// compute 执行一次 FFT 并聚合对数频段幅值（需在持有锁时调用）。
func (s *Spectrum) compute() {
	if s.fillCount < s.fftSize {
		return
	}
	// 复制环形缓冲为线性窗口（以最新样本结尾）；复用 fftBuf，避免每帧 make(4096)
	x := s.fftBuf
	start := (s.ringIdx - s.fillCount + s.fftSize*2) % s.fftSize
	// 只取最近 fftSize 个
	idx := start
	for i := 0; i < s.fftSize; i++ {
		x[i] = complex(0, 0)
		v := s.ring[idx]
		// 施加 Hamming 窗
		w := 0.54 - 0.46*math.Cos(2*math.Pi*float64(i)/float64(s.fftSize-1))
		x[i] = complex(v*w, 0)
		idx = (idx + 1) % s.fftSize
	}
	fft(x, false)

	// 只取低频一半
	half := s.fftSize/2 + 1
	// 对数聚合到 numBars 段，覆盖 27Hz~14.9kHz。
	// 原为 40Hz~22.05kHz(Nyquist)，但音乐在 16kHz 以上几乎无能量，
	// 最右 3 柱（16.4k~22.05kHz）从不点亮。整体下移 4 个对数步进（×1.1036）：
	// fmin 40/1.1036⁴ ≈ 27Hz，fmax 22050/1.1036⁴ ≈ 14.9kHz，低频补出 4 柱。
	fminLog := math.Log(27.0)
	fmaxLog := math.Log(14860.0)
	if fmaxLog < fminLog {
		fmaxLog = fminLog + 1
	}
	sr := s.sampleRate
	if sr <= 0 {
		sr = 44100
	}
	binPerHz := float64(s.fftSize) / sr
	hzPerBin := sr / float64(s.fftSize)
	for b := 0; b < s.numBars; b++ {
		f0 := math.Exp(fminLog + (fmaxLog-fminLog)*float64(b)/float64(s.numBars))
		f1 := math.Exp(fminLog + (fmaxLog-fminLog)*float64(b+1)/float64(s.numBars))
		var m float64
		if f1-f0 < hzPerBin {
			// 频段窄于一个 FFT bin（低频段）：取整会多个段落进同一个 bin，
			// 导致相邻柱高永远相同。改为在几何中心频率处对相邻 bin 线性插值。
			fc := math.Sqrt(f0 * f1)
			pos := fc * binPerHz
			i := int(math.Floor(pos))
			if i < 0 {
				i = 0
			}
			if i > half-2 {
				i = half - 2
			}
			frac := pos - float64(i)
			a0 := cmplx.Abs(x[i])
			a1 := cmplx.Abs(x[i+1])
			m = (a0*(1-frac) + a1*frac) / float64(s.fftSize) * 2
		} else {
			i0 := int(f0 * binPerHz)
			i1 := int(f1 * binPerHz)
			if i0 < 0 {
				i0 = 0
			}
			if i1 > half-1 {
				i1 = half - 1
			}
			if i1 <= i0 {
				i1 = i0 + 1
			}
			// 取频段内峰值（而非平均），让窄带高频也有活力
			var peak float64
			for i := i0; i < i1 && i < half; i++ {
				if a := cmplx.Abs(x[i]); a > peak {
					peak = a
				}
			}
			m = peak / float64(s.fftSize) * 2
		}
		// dB 刻度归一化（模仿 WebAudio getByteFrequencyData 的感知特性）：
		// 把 -55dB..0dB 映射到 0..1，高低频天然均衡，全宽跳动
		db := 20 * math.Log10(m+1e-9)
		v := (db + 55) / 55
		if v < 0 {
			v = 0
		}
		if v > 1 {
			v = 1
		}
		// 平滑：减缓单帧跳变，让 LED 段位过渡更自然
		s.levels[b] = s.levels[b]*0.4 + v*0.6
	}
}

// WaveLevels 返回当前各频段幅值的只读副本（0..1）。无数据时返回全 0。
// 返回的是复用的 outBuf：调用方需同步消费（目前仅 emitState 同步序列化），
// 不应跨调用保存该 slice 引用，以彻底消除每帧 make(numBars) 的分配。
func (s *Spectrum) WaveLevels() []float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.compute()
	out := s.outBuf
	copy(out, s.levels)
	return out
}

// fft 就地迭代式基-2 FFT。
func fft(a []complex128, invert bool) {
	n := len(a)
	if n <= 1 {
		return
	}
	// 位反转
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			a[i], a[j] = a[j], a[i]
		}
	}
	for length := 2; length <= n; length <<= 1 {
		ang := 2 * math.Pi / float64(length)
		if invert {
			ang = -ang
		}
		wlen := complex(math.Cos(ang), math.Sin(ang))
		for i := 0; i < n; i += length {
			w := complex(1, 0)
			for j := 0; j < length/2; j++ {
				u := a[i+j]
				v := a[i+j+length/2] * w
				a[i+j] = u + v
				a[i+j+length/2] = u - v
				w *= wlen
			}
		}
	}
}

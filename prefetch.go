package main

import (
	"io"
	"sync/atomic"
	"unsafe"
)

// prefetcher 在解码器与 oto 之间加入后台预读缓冲（约 3 秒）。
// 声卡供给不再直接依赖磁盘 I/O 与解码的实时性：磁盘抖动、CPU 尖峰、
// GC 停顿只要不超过缓冲深度就不会产生断音。歌曲开头封面/歌词/元数据与解码
// 争抢磁盘时的卡顿也由此消除。
// 缓冲里只放“未处理”的原始 PCM：DSP（EQ / 变调 / 变速）以及进度、频谱都放在
// 消费侧（oto 实际拉取处）。这样调整变调/变速立即作用于随后播放的音频，
// 不会被约 3 秒的预读缓冲拖延；进度与频谱也与听到的声音保持同步。
type prefetcher struct {
	src *f32Reader
	sp  *Spectrum
	dsp *DSP // 消费侧效果链（可为 nil）

	ch     chan []byte // 解码完成的 f32 块队列（每块 4096 帧 ≈ 93ms）
	stopCh <-chan struct{}

	pauseReq chan chan struct{} // seek 用：请求暂停生产，ack 后生产者保证不在解码器内
	resumeCh chan struct{}

	cur    []byte // 消费侧当前块
	curPos int

	// DSP 输出缓冲（消费侧）：变速 0.5x 时一块输入最多产出 2 倍帧数
	outF32   []float32
	outBytes []byte
	outN     int
	outPos   int
	flushed  bool // 曲尾已排空 DSP 残余

	eof      atomic.Bool  // 源读完且缓冲已排空（消费侧）
	produced atomic.Int64 // 消费侧已输出帧数（进度用）
	doneCh   chan struct{} // 生产协程已退出（曲终或停止），pause/resume 不再等待
}

const (
	prefetchBlockFrames = 4096 // 每块帧数（双声道 f32，≈93ms）
	prefetchBlocks      = 32   // 缓冲深度（≈3s，加大以抗外部磁盘 I/O 波动导致的短暂下溢）
)

func newPrefetcher(src *f32Reader, sp *Spectrum, stopCh <-chan struct{}, dsp *DSP) *prefetcher {
	p := &prefetcher{
		src:      src,
		sp:       sp,
		dsp:      dsp,
		ch:       make(chan []byte, prefetchBlocks),
		stopCh:   stopCh,
		pauseReq: make(chan chan struct{}),
		resumeCh: make(chan struct{}),
		doneCh:   make(chan struct{}),
	}
	if dsp != nil {
		p.outF32 = make([]float32, prefetchBlockFrames*2*2)
		p.outBytes = unsafe.Slice((*byte)(unsafe.Pointer(&p.outF32[0])), len(p.outF32)*4)
	}
	p.startProducer()
	return p
}

// startProducer 以当前队列与退出信号启动生产协程。
func (p *prefetcher) startProducer() {
	ch, doneCh := p.ch, p.doneCh
	goSafe(func() { p.run(ch, doneCh) })
}

// finished 报告生产协程是否已退出（整曲已读到底或已停止）。
// 注意：预读领先播放约 3 秒，因此"已读到底"不代表声音已经放完。
func (p *prefetcher) finished() bool {
	select {
	case <-p.doneCh:
		return true
	default:
		return false
	}
}

// restart 在以新位置重置源之后重建队列并重启生产（生产协程已退出时使用）。
// 须在消费者停止（pause 之后、Play 之前）调用。
func (p *prefetcher) restart() {
	p.ch = make(chan []byte, prefetchBlocks)
	p.doneCh = make(chan struct{})
	p.startProducer()
}

// run 后台生产循环：持续把解码出的原始 f32 块推入缓冲队列。退出时关闭队列通知消费侧。
// 队列与退出信号按值传入：曲终后 seek 会重建队列并重启生产（见 restart），
// 旧生产协程退出时只能关闭自己那一条队列。
func (p *prefetcher) run(ch chan []byte, doneCh chan struct{}) {
	block := prefetchBlockFrames * 2 * 4
	defer close(doneCh)
	defer close(ch)
	for {
		// 优先响应暂停请求（seek 时保证生产者不在解码器内）
		select {
		case ack := <-p.pauseReq:
			close(ack)
			select {
			case <-p.resumeCh:
			case <-p.stopCh:
				return
			}
		default:
		}
		select {
		case <-p.stopCh:
			return
		default:
		}

		buf := make([]byte, block)
		n, err := p.readBlock(buf)
		if n > 0 {
			if !p.deliver(ch, buf[:n]) {
				return
			}
		}
		if err != nil {
			return // EOF 或错误：defer close(ch) 通知消费侧
		}
	}
}

// deliver 把一块数据送入队列；暂停请求到来时先 ack、等恢复后再送。false=收到停止。
func (p *prefetcher) deliver(ch chan []byte, buf []byte) bool {
	for {
		select {
		case ch <- buf:
			return true
		case ack := <-p.pauseReq:
			close(ack)
			select {
			case <-p.resumeCh:
			case <-p.stopCh:
				return false
			}
		case <-p.stopCh:
			return false
		}
	}
}

// readBlock 读满 buf 或直到 EOF。每读一小块之前都检查停止信号：
// 停止后解码器会被 Close，继续调用它就会把已释放的原生上下文交给 FFmpeg，
// 触发无法 recover 的段错误（进程静默退出）。
func (p *prefetcher) readBlock(buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		select {
		case <-p.stopCh:
			return total, io.EOF
		default:
		}
		n, err := p.src.Read(buf[total:])
		total += n
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, nil
		}
	}
	return total, nil
}

// Read 实现 io.Reader，供 oto 拉取。DSP（EQ/变调/变速）、进度与频谱都在此（消费侧）执行：
// 调音参数改动只影响此后播放的音频，因此立即生效，不受预读缓冲延迟影响。
func (p *prefetcher) Read(b []byte) (int, error) {
	total := 0
	for total < len(b) {
		// 先交付 DSP 输出缓冲中的剩余数据
		if p.outPos < p.outN {
			end := p.outN
			if end > len(p.outBytes) {
				end = len(p.outBytes)
			}
			n := copy(b[total:], p.outBytes[p.outPos:end])
			p.outPos += n
			total += n
			if n == 0 {
				p.outN, p.outPos = 0, 0
			}
			continue
		}
		if p.curPos >= len(p.cur) {
			chunk, ok := <-p.ch
			if !ok {
				// 源读完：先把变速链内部残余排空，再报 EOF（避免曲尾被截断）
				if p.dsp != nil && !p.flushed {
					p.flushed = true
					if n := p.dsp.Flush(p.outF32); n > 0 && n*4 <= len(p.outBytes) {
						p.outN, p.outPos = n*4, 0
						continue
					}
				}
				p.eof.Store(true)
				if total > 0 {
					break
				}
				return 0, io.EOF
			}
			if len(chunk) == 0 { // 空块（不该出现）：跳过，避免对空切片取址
				continue
			}
			p.cur = chunk
			p.curPos = 0
		}
		if p.dsp != nil {
			in := unsafe.Slice((*float32)(unsafe.Pointer(&p.cur[0])), len(p.cur)/4)
			n := p.dsp.Process(in, p.outF32)
			if n > len(p.outF32) {
				n = len(p.outF32)
			}
			p.curPos = len(p.cur) // 整块已交给 DSP
			p.outN, p.outPos = n*4, 0
			continue
		}
		n := copy(b[total:], p.cur[p.curPos:])
		p.curPos += n
		total += n
	}
	if total > 0 {
		p.produced.Add(int64(total / 8)) // f32 双声道：8 字节/帧
		if p.sp != nil {
			p.sp.PushF32Frame(b[:total])
		}
	}
	return total, nil
}

// pause 暂停生产并等待确认。返回时生产者保证不在解码器内，可安全 dec.Seek。
// 生产协程已退出（曲终）时直接返回，避免永久阻塞。
func (p *prefetcher) pause() {
	ack := make(chan struct{})
	select {
	case p.pauseReq <- ack:
		select {
		case <-ack:
		case <-p.doneCh:
		}
	case <-p.stopCh:
	case <-p.doneCh:
	}
}

// resume 恢复生产。生产协程已退出时直接返回。
func (p *prefetcher) resume() {
	select {
	case p.resumeCh <- struct{}{}:
	case <-p.stopCh:
	case <-p.doneCh:
	}
}

// drain 清空缓冲队列（seek 后丢弃旧位置数据）。须在 pause 之后、消费者停止时调用。
// 队列已关闭时（曲终后）必须立即返回：对已关闭的 channel 取值永远成立，
// 否则这里会变成死循环（曾导致曲终后拖动进度条卡死整个界面）。
func (p *prefetcher) drain() {
	for {
		select {
		case _, ok := <-p.ch:
			if !ok {
				return
			}
		default:
			return
		}
	}
}

// resetConsumer 复位消费侧状态（seek 后）。
func (p *prefetcher) resetConsumer(producedFrames int64) {
	p.cur = nil
	p.curPos = 0
	p.outN, p.outPos = 0, 0
	p.flushed = false
	p.eof.Store(false)
	p.produced.Store(producedFrames)
}

// producedSeconds 返回消费侧已输出时长（秒，相对片段起点）。
func (p *prefetcher) producedSeconds() float64 {
	sr := defaultSampleRate
	if p.src != nil && p.src.sampleRate > 0 {
		sr = p.src.sampleRate
	}
	return float64(p.produced.Load()) / float64(sr)
}

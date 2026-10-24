package main

import (
	"io"
	"sync/atomic"
)

// prefetcher 在解码器与 oto 之间加入后台预读缓冲（约 1.5 秒）。
// 声卡供给不再直接依赖磁盘 I/O 与解码/DSP 的实时性：磁盘抖动、CPU 尖峰、
// GC 停顿只要不超过缓冲深度就不会产生断音。歌曲开头封面/歌词/元数据与解码
// 争抢磁盘时的卡顿也由此消除。
// 进度与频谱在“消费侧”（oto 实际拉取处）统计，因此与听到的声音保持同步，
// 不会像单纯加大 oto 缓冲那样让进度条/歌词提前。
type prefetcher struct {
	src *s16Reader
	sp  *Spectrum

	ch     chan []byte // 解码完成的 f32 块队列（每块 4096 帧 ≈ 93ms）
	stopCh <-chan struct{}

	pauseReq chan chan struct{} // seek 用：请求暂停生产，ack 后生产者保证不在解码器内
	resumeCh chan struct{}

	cur    []byte // 消费侧当前块
	curPos int

	eof      atomic.Bool  // 源读完且缓冲已排空（消费侧）
	produced atomic.Int64 // 消费侧已输出帧数（进度用）
}

const (
	prefetchBlockFrames = 4096 // 每块帧数（双声道 f32，≈93ms）
	prefetchBlocks      = 32   // 缓冲深度（≈3s，加大以抗外部磁盘 I/O 波动导致的短暂下溢）
)

func newPrefetcher(src *s16Reader, sp *Spectrum, stopCh <-chan struct{}) *prefetcher {
	p := &prefetcher{
		src:      src,
		sp:       sp,
		ch:       make(chan []byte, prefetchBlocks),
		stopCh:   stopCh,
		pauseReq: make(chan chan struct{}),
		resumeCh: make(chan struct{}),
	}
	goSafe(p.run)
	return p
}

// run 后台生产循环：持续把解码/DSP 后的 f32 块推入缓冲队列。退出时关闭队列通知消费侧。
func (p *prefetcher) run() {
	block := prefetchBlockFrames * 2 * 4
	defer close(p.ch)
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
		n, err := fillReader(p.src, buf)
		if n > 0 {
			if !p.deliver(buf[:n]) {
				return
			}
		}
		if err != nil {
			return // EOF 或错误：defer close(ch) 通知消费侧
		}
	}
}

// deliver 把一块数据送入队列；暂停请求到来时先 ack、等恢复后再送。false=收到停止。
func (p *prefetcher) deliver(buf []byte) bool {
	for {
		select {
		case p.ch <- buf:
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

// fillReader 循环读满 buf 或直到 EOF。
func fillReader(r io.Reader, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := r.Read(buf[total:])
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

// Read 实现 io.Reader，供 oto 拉取。进度与频谱在此（消费侧）统计。
func (p *prefetcher) Read(b []byte) (int, error) {
	total := 0
	for total < len(b) {
		if p.curPos >= len(p.cur) {
			chunk, ok := <-p.ch
			if !ok {
				p.eof.Store(true)
				if total > 0 {
					break
				}
				return 0, io.EOF
			}
			p.cur = chunk
			p.curPos = 0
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
func (p *prefetcher) pause() {
	ack := make(chan struct{})
	select {
	case p.pauseReq <- ack:
		<-ack
	case <-p.stopCh:
	}
}

// resume 恢复生产。
func (p *prefetcher) resume() {
	select {
	case p.resumeCh <- struct{}{}:
	case <-p.stopCh:
	}
}

// drain 清空缓冲队列（seek 后丢弃旧位置数据）。须在 pause 之后、消费者停止时调用。
func (p *prefetcher) drain() {
	for {
		select {
		case <-p.ch:
		default:
			return
		}
	}
}

// resetConsumer 复位消费侧状态（seek 后）。
func (p *prefetcher) resetConsumer(producedFrames int64) {
	p.cur = nil
	p.curPos = 0
	p.eof.Store(false)
	p.produced.Store(producedFrames)
}

// producedSeconds 返回消费侧已输出时长（秒，相对片段起点）。
func (p *prefetcher) producedSeconds() float64 {
	return float64(p.produced.Load()) / engineSampleRate
}

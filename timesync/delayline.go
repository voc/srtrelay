package timesync

import (
	"sync"
	"time"

	"github.com/voc/srtrelay/relay"
)

type queued struct {
	buf *relay.Buffer
	due time.Time
}

// DelayLine sends a stream's packets in order, each once it is due. A packet due before the one
// ahead of it is due with that one instead, so the output keeps its order.
type DelayLine struct {
	out chan<- *relay.Buffer

	mu     sync.Mutex
	queue  []queued
	last   time.Time // when the last packet queued is due
	closed bool
	wake   chan struct{}
	done   chan struct{}
}

// NewDelayLine creates a DelayLine that sends to out, and starts it. Close stops it.
func NewDelayLine(out chan<- *relay.Buffer) *DelayLine {
	d := &DelayLine{
		out:  out,
		wake: make(chan struct{}, 1),
		done: make(chan struct{}),
	}
	go d.run()
	return d
}

func (d *DelayLine) signal() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Push queues a packet that is due at a time, the DelayLine takes over the reference to buf
func (d *DelayLine) Push(buf *relay.Buffer, due time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		buf.Release()
		return
	}
	if due.Before(d.last) {
		due = d.last
	}
	d.last = due
	d.queue = append(d.queue, queued{buf, due})
	d.signal()
}

// Close stops the DelayLine and closes the output. Packets that are due are sent, those it still
// holds back are dropped, so that the stream's name is free again at once.
func (d *DelayLine) Close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	d.signal()
	d.mu.Unlock()
	<-d.done
}

func (d *DelayLine) run() {
	defer close(d.done)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	for {
		d.mu.Lock()
		if d.closed {
			// send what is due, drop what is still held back
			queue := d.queue
			d.queue = nil
			d.mu.Unlock()
			now := time.Now()
			for _, q := range queue {
				if !q.due.After(now) {
					d.out <- q.buf
				} else {
					q.buf.Release()
				}
			}
			close(d.out)
			return
		}
		var wait time.Duration = -1
		var buf *relay.Buffer
		if len(d.queue) > 0 {
			wait = time.Until(d.queue[0].due)
			if wait <= 0 {
				buf = d.queue[0].buf
				d.queue[0] = queued{}
				d.queue = d.queue[1:]
			}
		}
		d.mu.Unlock()

		if buf != nil {
			d.out <- buf
			continue
		}
		if wait > 0 {
			timer.Reset(wait)
			select {
			case <-timer.C:
			case <-d.wake:
				timer.Stop()
			}
			continue
		}
		<-d.wake
	}
}

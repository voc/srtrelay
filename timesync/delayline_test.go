package timesync

import (
	"testing"
	"time"

	"github.com/voc/srtrelay/relay"
)

func testBuffer(pool *relay.BufferPool, id byte) *relay.Buffer {
	buf := pool.Get()
	buf.Resize(1)[0] = id
	return buf
}

func receive(t *testing.T, out <-chan *relay.Buffer, timeout time.Duration) (byte, time.Time) {
	t.Helper()
	select {
	case buf, ok := <-out:
		if !ok {
			t.Fatal("output closed")
		}
		id := buf.Bytes()[0]
		buf.Release()
		return id, time.Now()
	case <-time.After(timeout):
		t.Fatal("nothing sent")
	}
	return 0, time.Time{}
}

func TestDelayLine_PassesThrough(t *testing.T) {
	pool := relay.NewBufferPool(4)
	out := make(chan *relay.Buffer, 10)
	line := NewDelayLine(out)
	defer line.Close()

	line.Push(testBuffer(pool, 1), time.Now())
	if id, _ := receive(t, out, 50*time.Millisecond); id != 1 {
		t.Errorf("sent packet %d, want 1", id)
	}
}

func TestDelayLine_Delays(t *testing.T) {
	pool := relay.NewBufferPool(4)
	out := make(chan *relay.Buffer, 10)
	line := NewDelayLine(out)
	defer line.Close()

	start := time.Now()
	due := []time.Time{start.Add(80 * time.Millisecond), start.Add(100 * time.Millisecond)}
	for i, d := range due {
		line.Push(testBuffer(pool, byte(i+1)), d)
	}
	for i, d := range due {
		id, sent := receive(t, out, time.Second)
		if id != byte(i+1) {
			t.Errorf("packet %d sent as packet %d", id, i+1)
		}
		if early := d.Sub(sent); early > time.Millisecond {
			t.Errorf("packet %d sent %v early", id, early)
		}
	}
}

func TestDelayLine_KeepsOrder(t *testing.T) {
	pool := relay.NewBufferPool(4)
	out := make(chan *relay.Buffer, 10)
	line := NewDelayLine(out)
	defer line.Close()

	start := time.Now()
	held := start.Add(80 * time.Millisecond)
	line.Push(testBuffer(pool, 1), held)
	line.Push(testBuffer(pool, 2), start) // due before the packet ahead of it
	for want := byte(1); want <= 2; want++ {
		id, sent := receive(t, out, time.Second)
		if id != want {
			t.Errorf("sent packet %d, want %d", id, want)
		}
		if early := held.Sub(sent); early > time.Millisecond {
			t.Errorf("packet %d sent %v before the packet ahead of it was due", id, early)
		}
	}
}

func TestDelayLine_Close(t *testing.T) {
	pool := relay.NewBufferPool(4)
	out := make(chan *relay.Buffer, 10)
	line := NewDelayLine(out)
	line.Push(testBuffer(pool, 1), time.Now().Add(time.Hour))
	line.Close()
	if _, ok := <-out; ok {
		t.Error("output not closed, or a held packet was sent")
	}
	line.Push(testBuffer(pool, 2), time.Now()) // released, not sent
	line.Close()
}

func TestDelayLine_CloseSendsDue(t *testing.T) {
	pool := relay.NewBufferPool(4)
	out := make(chan *relay.Buffer, 10)
	line := NewDelayLine(out)
	line.Push(testBuffer(pool, 1), time.Now().Add(-time.Hour)) // due
	line.Push(testBuffer(pool, 2), time.Now().Add(time.Hour))  // held back
	line.Close()
	var got []byte
	for buf := range out {
		got = append(got, buf.Bytes()[0])
		buf.Release()
	}
	if len(got) != 1 || got[0] != 1 {
		t.Errorf("sent %v on close, want [1]", got)
	}
}

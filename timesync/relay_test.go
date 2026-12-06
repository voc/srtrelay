package timesync

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/voc/srtrelay/internal/corpus"
	"github.com/voc/srtrelay/relay"
)

// publish sends a transport stream file through the manager to the relay in real time
func publish(t *testing.T, r *relay.Relay, m *Manager, name, path string, started chan<- time.Time) {
	chunks, err := corpus.FileChunks(path)
	if err != nil {
		t.Error(err)
		return
	}
	pub, err := r.Publish(name)
	if err != nil {
		t.Error(err)
		return
	}
	s := m.Add(name, pub)
	defer s.Close()
	if started != nil {
		// wait for the player, so that it receives the first packet
		for !slices.ContainsFunc(r.GetStatistics(), func(st *relay.StreamStatistics) bool {
			return st.Name == name && st.Clients > 0
		}) {
			time.Sleep(time.Millisecond)
		}
	}
	start := time.Now()
	if started != nil {
		started <- start
	}
	for _, c := range chunks {
		time.Sleep(time.Until(start.Add(c.At)))
		buf := r.AcquireBuffer()
		copy(buf.Resize(len(c.Data)), c.Data)
		if err := s.Write(buf, time.Now()); err != nil {
			t.Error(err)
			return
		}
	}
}

// play follows a relay stream as a player would, from when ready is closed, and returns its
// tracker and when the first packet arrived once the stream ends
func play(ctx context.Context, r *relay.Relay, name string, ready <-chan struct{}) (*Tracker, time.Time) {
	tr := NewTracker()
	var first time.Time
	select {
	case <-ready:
	case <-ctx.Done():
		return tr, first
	}
	var sub *relay.Subscriber
	var unsubscribe relay.UnsubscribeFunc
	for {
		var err error
		if sub, unsubscribe, err = r.Subscribe(name); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return tr, first
		case <-time.After(time.Millisecond):
		}
	}
	defer unsubscribe()
	for {
		buf, err := sub.Read()
		if err != nil {
			return tr, first
		}
		if first.IsZero() {
			first = time.Now()
		}
		tr.Write(buf.Bytes(), time.Now())
		buf.Release()
	}
}

type played struct {
	tracker *Tracker
	first   time.Time
}

// TestManager_Relay publishes two time-stamped streams that a decoder would present 800 ms
// apart, and one without time stamps, through the relay in real time. Players of the first two
// must present pictures captured together at the same time; the third must pass straight through.
func TestManager_Relay(t *testing.T) {
	if testing.Short() {
		t.Skip("runs in real time")
	}
	r := relay.NewRelay(&relay.RelayConfig{BufferSize: 1 << 20, PacketSize: corpus.ChunkLen})
	// the corpus was captured on another day: present it a few seconds after its time stamps' age,
	// so that a decoder's latency of 0.8 s for a and 1.6 s for b leaves each a short delay
	m := NewManager(Config{TargetLatency: time.Since(corpus.Start) + 3*time.Second})
	ctx := t.Context()
	go m.Run(ctx)

	// timed players start once both streams are aligned and the pause that aligning causes has
	// passed, so that their trackers see the steady output
	alignedDelay := func() (time.Duration, bool) {
		var delay time.Duration
		aligned := 0
		for _, st := range m.Statistics() {
			if (st.Name == "a" || st.Name == "b") && st.State == stateAligned.name {
				delay = max(delay, st.Delay)
				aligned++
			}
		}
		return delay, aligned == 2
	}
	aligned := make(chan struct{})
	go func() {
		for ctx.Err() == nil {
			if delay, ok := alignedDelay(); ok {
				time.Sleep(delay + 200*time.Millisecond)
				close(aligned)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	now := make(chan struct{})
	close(now)

	players := map[string]chan played{}
	for name, ready := range map[string]<-chan struct{}{"a": aligned, "b": aligned, "u": now} {
		ch := make(chan played, 1)
		players[name] = ch
		go func() {
			tr, first := play(ctx, r, name, ready)
			ch <- played{tr, first}
		}()
	}

	done := make(chan struct{})
	untimedStart := make(chan time.Time, 1)
	go func() {
		publish(t, r, m, "u", corpus.UntimedPath(), untimedStart)
	}()
	go func() {
		publish(t, r, m, "a", corpus.Streams[0].Path(), nil)
		close(done)
	}()
	time.Sleep(300 * time.Millisecond)
	publish(t, r, m, "b", corpus.Streams[1].Path(), nil)
	<-done

	a, b, u := <-players["a"], <-players["b"], <-players["u"]
	la, lb := a.tracker.Snapshot(), b.tracker.Snapshot()
	if !la.Ready() || !lb.Ready() {
		t.Fatalf("players not ready: a %v, b %v", la.Ready(), lb.Ready())
	}
	if !within(la.Latency, lb.Latency, 10*time.Millisecond) {
		t.Errorf("players present with latency %v and %v", la.Latency, lb.Latency)
	}
	t.Logf("players present %v apart", la.Latency-lb.Latency)

	if passed := u.first.Sub(<-untimedStart); u.first.IsZero() || passed > 50*time.Millisecond {
		t.Errorf("the untimed stream reached its player %v after it was published", passed)
	}
}

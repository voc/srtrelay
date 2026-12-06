package timesync

import (
	"os"
	"testing"
	"time"

	"github.com/voc/srtrelay/internal/corpus"
	"github.com/voc/srtrelay/mpegts"
)

// feedFile writes a transport stream file to a tracker as if it arrived paced by its PCR from
// start on
func feedFile(t *testing.T, tr *Tracker, path string, start time.Time) {
	t.Helper()
	chunks, err := corpus.FileChunks(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range chunks {
		tr.Write(c.Data, start.Add(c.At))
	}
}

// expectedLatency computes the latency of a corpus stream whose first PCR arrives at start,
// straight from its first PTS and PCR: its first picture, captured at corpus.Start, is presented
// when the stream's clock reaches its PTS
func expectedLatency(t *testing.T, s corpus.Stream, start time.Time) time.Duration {
	t.Helper()
	data, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	firstPCR, err := s.FirstPCR()
	if err != nil {
		t.Fatal(err)
	}
	var firstPTS uint64
	found := false
	d := mpegts.NewVideoDemuxer()
	d.OnAccessUnit = func(au *mpegts.AccessUnit) {
		if au.HasPTS && (!found || au.PTS < firstPTS) {
			firstPTS, found = au.PTS, true
		}
	}
	_, _ = d.Write(data)
	d.Flush()
	if !found {
		t.Fatal("no PTS")
	}
	presented := start.Add(ticks(int64(firstPTS) - int64(firstPCR)))
	return presented.Sub(corpus.Start)
}

func within(a, b, tolerance time.Duration) bool {
	d := a - b
	return d <= tolerance && d >= -tolerance
}

func TestTracker_Corpus(t *testing.T) {
	for _, s := range corpus.Streams {
		t.Run(s.Name, func(t *testing.T) {
			start := corpus.Start.Add(time.Second)
			tr := NewTracker()
			feedFile(t, tr, s.Path(), start)
			snap := tr.Snapshot()
			if !snap.Ready() {
				t.Fatal("not ready")
			}
			if want := expectedLatency(t, s, start); !within(snap.Latency, want, time.Millisecond) {
				t.Errorf("latency %v, want %v", snap.Latency, want)
			}
			if !snap.HasLast || snap.Last.Time().Before(corpus.Start) {
				t.Errorf("last time stamp %v (%v)", snap.Last.Time(), snap.HasLast)
			}
		})
	}
}

func TestTracker_Untimed(t *testing.T) {
	tr := NewTracker()
	feedFile(t, tr, corpus.UntimedPath(), corpus.Start)
	snap := tr.Snapshot()
	if snap.Ready() || snap.HasLast {
		t.Errorf("ready %v, has time stamps %v, for a stream without time stamps", snap.Ready(), snap.HasLast)
	}
	if !snap.Since.Equal(corpus.Start) {
		t.Errorf("since %v, want %v", snap.Since, corpus.Start)
	}
}

// When data was sent, mapped onto capture time, comes from the stream's own clock and time stamps:
// it is the same however late the data arrives, and a decoder that receives the data as it
// arrives presents it with the stream's latency
func TestTracker_Sent(t *testing.T) {
	const lag = 200 * time.Millisecond
	for _, s := range corpus.Streams {
		t.Run(s.Name, func(t *testing.T) {
			chunks, err := s.Chunks()
			if err != nil {
				t.Fatal(err)
			}
			start := corpus.Start.Add(time.Second)
			want := expectedLatency(t, s, start)
			onTime, late := NewTracker(), NewTracker()
			timed := 0
			for i, c := range chunks {
				at := start.Add(c.At)
				sent, ok := onTime.Write(c.Data, at)
				lateSent, lateOK := late.Write(c.Data, at.Add(lag))
				if ok != lateOK {
					t.Fatalf("chunk %d: timed %v on time, %v late", i, ok, lateOK)
				}
				if !ok {
					continue
				}
				timed++
				if !sent.Equal(lateSent) {
					t.Fatalf("chunk %d: sent at %v on time, %v late", i, sent, lateSent)
				}
				if got := at.Sub(sent); !within(got, want, time.Millisecond) {
					t.Fatalf("chunk %d: latency %v, want %v", i, got, want)
				}
			}
			if timed < len(chunks)/2 {
				t.Errorf("only %d of %d chunks timed", timed, len(chunks))
			}
		})
	}
}

func TestTracker_ClockJump(t *testing.T) {
	s := corpus.Streams[0]
	tr := NewTracker()
	feedFile(t, tr, s.Path(), corpus.Start.Add(time.Second))
	// the same stream again, as a restarted encoder sends it: the PCR jumps back
	restart := corpus.Start.Add(30 * time.Second)
	feedFile(t, tr, s.Path(), restart)
	if got, want := tr.Snapshot().Latency, expectedLatency(t, s, restart); !within(got, want, time.Millisecond) {
		t.Errorf("latency %v after restart, want %v", got, want)
	}
}

func TestUnwrap(t *testing.T) {
	const wrap = mpegts.TimestampWrap
	tests := []struct {
		ts   uint64
		ref  int64
		want int64
	}{
		{100, 50, 100},
		{10, wrap - 10, wrap + 10},
		{wrap - 10, 10, -10},
		{wrap - 10, 3*wrap + 10, 3*wrap - 10},
	}
	for _, tt := range tests {
		if got := unwrap(tt.ts, tt.ref); got != tt.want {
			t.Errorf("unwrap(%d, %d) = %d, want %d", tt.ts, tt.ref, got, tt.want)
		}
	}
}

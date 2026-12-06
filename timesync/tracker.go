// Package timesync aligns published streams that carry MISB ST 0604 Precision Time Stamps.
//
// A Tracker follows one stream's clock. Its program clock reference says when, on that clock,
// each packet was sent, and each picture's time stamp and PTS map that clock onto capture time.
// Once a stream is aligned, each of its packets is held until TargetLatency after the capture
// time its clock maps it to, so that a decoder presents every picture TargetLatency after it was
// captured, however late the packet reached the relay, and all aligned streams present pictures
// captured at the same time together. Packets are never modified or reordered. A stream without
// time stamps passes straight through.
package timesync

import (
	"slices"
	"sync"
	"time"

	"github.com/voc/srtrelay/misb"
	"github.com/voc/srtrelay/mpegts"
)

const (
	// clockJump is the largest disagreement between PCR and arrival time that isn't a new clock
	clockJump = time.Second
	// window is how much of the stream's clock a tracker keeps time-stamped pictures and PCRs for
	window = 5 * time.Second
)

// ticks converts a difference of 90 kHz timestamps to a duration
func ticks(t int64) time.Duration {
	return time.Duration(t) * time.Second / mpegts.TimestampHz
}

// unwrap extends a 33-bit timestamp to the value nearest to ref
func unwrap(ts uint64, ref int64) int64 {
	d := (int64(ts) - ref) % mpegts.TimestampWrap
	if d > mpegts.TimestampWrap/2 {
		d -= mpegts.TimestampWrap
	} else if d < -mpegts.TimestampWrap/2 {
		d += mpegts.TimestampWrap
	}
	return ref + d
}

// pcrClock follows the stream's program clock reference
type pcrClock struct {
	valid  bool
	last   int64     // unwrapped
	lastAt time.Time // arrival of the last PCR
}

// add returns false when the PCR starts a new clock
func (c *pcrClock) add(pcr uint64, at time.Time, discontinuity bool) bool {
	if c.valid && !discontinuity {
		ext := unwrap(pcr, c.last)
		jump := ticks(ext-c.last) - at.Sub(c.lastAt)
		if jump < clockJump && jump > -clockJump {
			c.last, c.lastAt = ext, at
			return true
		}
	}
	*c = pcrClock{valid: true, last: int64(pcr), lastAt: at}
	return false
}

// frame is a time-stamped picture
type frame struct {
	captured time.Time
	pts      int64 // unwrapped
}

// pcrArrival is a PCR and when it arrived
type pcrArrival struct {
	pcr int64 // unwrapped
	at  time.Time
}

// Tracker follows the time stamps and clock of one MPEG-TS stream
type Tracker struct {
	mu      sync.Mutex
	demux   *mpegts.VideoDemuxer
	at      time.Time // arrival time of the data being read
	since   time.Time // arrival time of the first data
	clock   pcrClock
	frames  []frame
	pcrs    []pcrArrival
	zero    time.Time // capture time of the stream's clock at zero, if hasZero
	hasZero bool
	last    misb.Timestamp
	hasLast bool
}

// NewTracker creates a Tracker
func NewTracker() *Tracker {
	t := &Tracker{}
	t.demux = mpegts.NewVideoDemuxer()
	t.demux.OnPCR = t.onPCR
	t.demux.OnAccessUnit = t.onAccessUnit
	return t
}

// Write reads stream data that arrived at a time. Once the stream's time stamps and clock show
// it, it returns when the stream's clock says the data was sent, mapped onto capture time.
func (t *Tracker) Write(data []byte, at time.Time) (sent time.Time, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.at = at
	if t.since.IsZero() {
		t.since = at
	}
	_, _ = t.demux.Write(data)
	if !t.hasZero {
		return time.Time{}, false
	}
	// data between PCRs keeps the spacing it arrived with
	return t.captureTime(t.clock.last).Add(at.Sub(t.clock.lastAt)), true
}

// captureTime maps an unwrapped time on the stream's clock onto capture time
func (t *Tracker) captureTime(ts int64) time.Time {
	return t.zero.Add(ticks(ts))
}

// horizon is the oldest time on the stream's clock a tracker keeps
func horizon(ts int64) int64 {
	return ts - int64(window/time.Second)*mpegts.TimestampHz
}

func (t *Tracker) onPCR(pcr uint64, discontinuity bool) {
	if !t.clock.add(pcr, t.at, discontinuity) {
		t.frames, t.pcrs, t.hasZero = t.frames[:0], t.pcrs[:0], false
	}
	oldest := horizon(t.clock.last)
	t.pcrs = append(slices.DeleteFunc(t.pcrs, func(p pcrArrival) bool { return p.pcr < oldest }),
		pcrArrival{t.clock.last, t.at})
}

func (t *Tracker) onAccessUnit(au *mpegts.AccessUnit) {
	codec := misb.H264
	if au.StreamType == mpegts.StreamTypeH265 {
		codec = misb.H265
	}
	ts, ok := misb.FromAccessUnit(codec, au.Data)
	if !ok {
		return
	}
	t.last, t.hasLast = ts, true
	if ts.Discontinuity() {
		t.frames = t.frames[:0]
	}
	if !au.HasPTS || !t.clock.valid {
		return
	}

	pts := unwrap(au.PTS, t.clock.last)
	oldest := horizon(pts)
	t.frames = append(slices.DeleteFunc(t.frames, func(f frame) bool { return f.pts < oldest }),
		frame{captured: ts.Time(), pts: pts})

	// each picture maps the stream's clock onto capture time; the median of the recent ones holds
	first := t.frames[0]
	offsets := make([]time.Duration, len(t.frames))
	for i, f := range t.frames {
		offsets[i] = f.captured.Sub(first.captured) - ticks(f.pts-first.pts)
	}
	t.zero, t.hasZero = first.captured.Add(median(offsets)-ticks(first.pts)), true
}

// Snapshot is what a Tracker knows about its stream
type Snapshot struct {
	// Latency is how long after capture a decoder that receives the stream as it arrives presents
	// it, if Ready: the median, over the recent PCRs, of how long after the stream's clock says the
	// data was sent, mapped onto capture time, it arrived
	Latency time.Duration
	// Last is the most recent time stamp read, if HasLast
	Last    misb.Timestamp
	HasLast bool
	// Since is when the stream's first data arrived, zero before any
	Since time.Time

	ready bool
}

// Ready reports whether the snapshot has a latency
func (s Snapshot) Ready() bool {
	return s.ready
}

// Snapshot returns the stream's current latency
func (t *Tracker) Snapshot() Snapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := Snapshot{Last: t.last, HasLast: t.hasLast, Since: t.since}
	if t.hasZero && len(t.pcrs) > 0 {
		latencies := make([]time.Duration, len(t.pcrs))
		for i, p := range t.pcrs {
			latencies[i] = p.at.Sub(t.captureTime(p.pcr))
		}
		s.Latency, s.ready = median(latencies), true
	}
	return s
}

// median sorts v and returns its median
func median(v []time.Duration) time.Duration {
	slices.Sort(v)
	n := len(v)
	if n%2 == 1 {
		return v[n/2]
	}
	return (v[n/2-1] + v[n/2]) / 2
}

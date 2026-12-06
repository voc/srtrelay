package timesync

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/voc/srtrelay/relay"
)

// Config tunes alignment, zero values take the defaults
type Config struct {
	// TargetLatency is the latency every aligned stream is presented with, from capture by its
	// time stamps to presentation by the relay's clock: each packet is held until TargetLatency
	// after the capture time its stream's clock maps it to. A stream whose latency is beyond it,
	// or negative because its time stamps are ahead of the relay's clock, is dropped.
	TargetLatency time.Duration
	// Timeout is how long a stream may go without usable time stamps before a warning says so
	Timeout time.Duration
}

// Defaults for Config fields left at zero
const (
	DefaultTargetLatency = 5 * time.Second
	DefaultTimeout       = 3 * time.Second
)

// evaluateInterval is how often the Manager checks the streams
const evaluateInterval = 200 * time.Millisecond

// streamState is a state of a stream: a short name, which Statistics reports, and the message the
// log reports
type streamState struct {
	name, msg string
}

func (s streamState) String() string { return s.msg }

// States of a stream
var (
	stateWaiting  = streamState{"waiting", "passing through, waiting for time stamps"}
	stateNoStamps = streamState{"no_stamps", "passing through, no MISB ST 0604 time stamps"}
	stateNoClock  = streamState{"no_clock", "passing through, time stamps without a PCR to time them by"}
	stateAligned  = streamState{"aligned", "aligned"}
	stateStale    = streamState{"stale", "aligned, no recent time stamps"}
	stateDropped  = streamState{"dropped", "dropped, time stamps too far from the relay's clock"}
)

// ErrClockOffset is returned for a stream whose time stamps are too far from the relay's clock
var ErrClockOffset = errors.New("time stamps too far from the relay's clock")

// Stream is a published stream that the Manager follows
type Stream struct {
	name    string
	m       *Manager
	tracker *Tracker
	line    *DelayLine
	aligned atomic.Bool // whether its packets are held until TargetLatency after capture
	dropped atomic.Bool

	// guarded by m.mu
	state streamState
	snap  Snapshot
}

// Manager aligns the streams that carry time stamps, and passes the others through
type Manager struct {
	cfg Config
	log *slog.Logger

	mu      sync.Mutex
	streams map[string]*Stream
}

// NewManager creates a Manager
func NewManager(cfg Config) *Manager {
	if cfg.TargetLatency == 0 {
		cfg.TargetLatency = DefaultTargetLatency
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = DefaultTimeout
	}
	return &Manager{
		cfg:     cfg,
		log:     slog.With("component", "timesync"),
		streams: make(map[string]*Stream),
	}
}

// Add follows a published stream whose packets go to out. The stream passes straight through
// until it can be aligned. Close closes out.
func (m *Manager) Add(name string, out chan<- *relay.Buffer) *Stream {
	s := m.add(name, NewTracker())
	s.line = NewDelayLine(out)
	return s
}

func (m *Manager) add(name string, tracker *Tracker) *Stream {
	s := &Stream{name: name, m: m, tracker: tracker, state: stateWaiting}
	m.mu.Lock()
	m.streams[name] = s
	m.mu.Unlock()
	return s
}

// Write passes a packet that arrived at a time on, taking over the reference to buf. Once the
// stream is aligned, the packet is held until TargetLatency after the capture time its stream's
// clock maps it to. It returns ErrClockOffset once the stream has been dropped.
func (s *Stream) Write(buf *relay.Buffer, at time.Time) error {
	if s.dropped.Load() {
		buf.Release()
		return ErrClockOffset
	}
	due := at
	if sent, ok := s.tracker.Write(buf.Bytes(), at); ok && s.aligned.Load() {
		due = sent.Add(s.m.cfg.TargetLatency)
	}
	s.line.Push(buf, due)
	return nil
}

// Close stops following the stream and closes its output
func (s *Stream) Close() {
	s.m.mu.Lock()
	if s.m.streams[s.name] == s {
		delete(s.m.streams, s.name)
	}
	s.m.mu.Unlock()
	if s.line != nil {
		s.line.Close()
	}
}

// report sets a stream's state, logging it if it changed
func (m *Manager) report(s *Stream, level slog.Level, state streamState, args ...any) {
	if s.state == state {
		return
	}
	s.state = state
	m.log.Log(context.Background(), level, state.msg, append([]any{"stream", s.name}, args...)...)
}

// StreamStatistics is a stream's alignment as of the Manager's last evaluation
type StreamStatistics struct {
	Name string
	// State is the stream's state, such as "aligned", "no_stamps" or "dropped"
	State string
	// Latency is from capture, by the stream's time stamps, to presentation, by the relay's
	// clock, if HasLatency
	Latency    time.Duration
	HasLatency bool
	// Delay is how long the relay holds the stream's packets back
	Delay time.Duration
}

// Statistics reports the alignment of every stream, sorted by name
func (m *Manager) Statistics() []StreamStatistics {
	m.mu.Lock()
	defer m.mu.Unlock()
	stats := make([]StreamStatistics, 0, len(m.streams))
	for _, name := range slices.Sorted(maps.Keys(m.streams)) {
		s := m.streams[name]
		st := StreamStatistics{
			Name:       name,
			State:      s.state.name,
			Latency:    s.snap.Latency,
			HasLatency: s.snap.Ready(),
		}
		if s.aligned.Load() && st.HasLatency {
			st.Delay = m.cfg.TargetLatency - st.Latency
		}
		stats = append(stats, st)
	}
	return stats
}

// Run checks the streams until ctx is done
func (m *Manager) Run(ctx context.Context) {
	ticker := time.NewTicker(evaluateInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			m.Evaluate(now)
		}
	}
}

// Evaluate aligns, or drops, streams by their trackers' current state
func (m *Manager) Evaluate(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, name := range slices.Sorted(maps.Keys(m.streams)) {
		m.evaluate(m.streams[name], now)
	}
}

func (m *Manager) evaluate(s *Stream, now time.Time) {
	if s.dropped.Load() {
		return
	}
	s.snap = s.tracker.Snapshot()
	aligned := s.aligned.Load()
	if !s.snap.Ready() {
		if aligned {
			m.report(s, slog.LevelWarn, stateStale)
		} else if !s.snap.Since.IsZero() && now.Sub(s.snap.Since) >= m.cfg.Timeout {
			if s.snap.HasLast {
				m.report(s, slog.LevelWarn, stateNoClock)
			} else {
				m.report(s, slog.LevelWarn, stateNoStamps)
			}
		}
		return
	}
	latency := s.snap.Latency
	// beyond TargetLatency, the stream arrives too late to be presented at it; below zero, its
	// time stamps are ahead of the relay's clock, and it would be held back longer than that
	if latency > m.cfg.TargetLatency || latency < 0 {
		s.aligned.Store(false)
		s.dropped.Store(true)
		m.report(s, slog.LevelWarn, stateDropped, "latency", latency, "targetLatency", m.cfg.TargetLatency)
		return
	}
	if !aligned {
		s.aligned.Store(true)
		m.report(s, slog.LevelInfo, stateAligned, "delay", m.cfg.TargetLatency-latency, "latency", latency)
	} else if s.state == stateStale {
		m.report(s, slog.LevelInfo, stateAligned, "delay", m.cfg.TargetLatency-latency)
	}
}

package timesync

import (
	"errors"
	"log/slog"
	"strings"
)

// CheckClock logs whether a time client disciplines the system clock, which aligned streams are
// released by. An offset in the relay's clock shifts every stream's latency alike, so streams stay
// aligned with each other, but targetLatency is only as accurate as the clock, and a clock that
// runs fast or slow changes how long every stream is held back.
func CheckClock() {
	log := slog.With("component", "timesync")
	problems, attrs, err := clockProblems()
	switch {
	case errors.Is(err, errors.ErrUnsupported):
		log.Warn("can't tell if the clock is being disciplined on this platform, targetLatency could be inaccurate; check your OS's guidance on timekeeping")
	case err != nil:
		log.Warn("can't tell if the clock is being disciplined, targetLatency could be inaccurate", "error", err)
	case len(problems) > 0:
		log.Warn("the clock isn't being disciplined, targetLatency could be inaccurate",
			append([]any{"problems", strings.Join(problems, "; ")}, attrs...)...)
	default:
		log.Info("the clock is being disciplined", attrs...)
	}
}

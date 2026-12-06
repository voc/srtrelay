package timesync

import (
	"slices"
	"testing"
	"time"
)

// The cases of OpenClockInject's test_timesync_problems (test/unit.c)
func TestW32StateProblems(t *testing.T) {
	const (
		notSteered   = "nothing is steering the clock"
		notAutomatic = "Windows Time doesn't start with Windows"
		triggered    = "Windows Time stops itself between syncs"
		pollTooLong  = "Windows Time polls too rarely"
	)
	// a standalone Windows as it ships: Windows Time starts on a trigger, syncs, stops, and polls
	// once a week
	stock := w32State{triggered: true, poll: 604800 * time.Second}
	// regulad/dotfiles' Windows Time: resident, polling every 900 s
	dotfiles := w32State{steered: true, running: true, automatic: true, poll: 900 * time.Second}

	with := func(s w32State, f func(*w32State)) w32State {
		f(&s)
		return s
	}
	for _, c := range []struct {
		name  string
		state w32State
		want  []string
	}{
		{"stock", stock, []string{notSteered, notAutomatic, triggered, pollTooLong}},
		{"dotfiles", dotfiles, nil},
		{"high-accuracy profile", with(dotfiles, func(s *w32State) { s.poll = 64 * time.Second }), nil},
		{"poll at the limit", with(dotfiles, func(s *w32State) { s.poll = maxPoll }), nil},
		{"poll past the limit", with(dotfiles, func(s *w32State) { s.poll = maxPoll + time.Second }), []string{pollTooLong}},
		{"stock mid-sync", with(stock, func(s *w32State) { s.steered, s.running = true, true }),
			[]string{notAutomatic, triggered, pollTooLong}},
		{"another client steers", with(stock, func(s *w32State) { s.steered = true }), nil},
		{"nothing steers", with(dotfiles, func(s *w32State) { s.steered = false }), []string{notSteered}},
	} {
		if got := c.state.problems(); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestSpecialInterval(t *testing.T) {
	for servers, want := range map[string]bool{
		"":                                   false,
		"time.windows.com":                   false,
		"time.windows.com,0x9":               true,
		"time.windows.com,0x8":               false,
		"time.windows.com,9":                 true,
		"time.windows.com,0x8 a.example":     false,
		"a.example,0x8 time.windows.com,0x1": true,
		"time.windows.com,":                  false,
	} {
		if got := specialInterval(servers); got != want {
			t.Errorf("specialInterval(%q) = %v, want %v", servers, got, want)
		}
	}
}

// TestClockProblems reads this computer's state, which needs no privileges
func TestClockProblems(t *testing.T) {
	if _, err := readSteered(); err != nil {
		t.Error(err)
	}
	problems, attrs, err := clockProblems()
	if err != nil {
		t.Fatal(err)
	}
	t.Log(problems, attrs)
}

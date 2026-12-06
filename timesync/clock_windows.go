package timesync

// The check OpenClockInject makes (its src/timesync.c, and its AGENTS.md, "Keeping the clock
// accurate"), so that a computer set up for the plugin passes here too: something steers the
// clock now, and if that's Windows Time, the service starts with Windows, has no start triggers,
// and polls at least every maxPoll. A clock that another time client steers, with Windows Time
// stopped, passes: that client's settings aren't ours to judge.

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// maxPoll is the longest interval between polls that still counts as disciplined
// (OCI_TIMESYNC_MAX_POLL_S). A standalone Windows polls once a week as it ships.
const maxPoll = 1024 * time.Second

// never is the poll interval under Type NoSync, or when the settings couldn't be read
const never = time.Duration(1<<63 - 1)

// w32State is what decides whether the clock is disciplined
type w32State struct {
	// steered: GetSystemTimeAdjustmentPrecise reports that a time client slews the clock now
	steered bool
	running bool
	// automatic: Windows Time starts with Windows (SERVICE_AUTO_START)
	automatic bool
	// triggered: Windows Time has start triggers, so it starts when asked and stops itself again
	triggered bool
	poll      time.Duration
}

func (s w32State) problems() []string {
	var p []string
	if !s.steered {
		p = append(p, "nothing is steering the clock")
	} else if !s.running {
		return nil
	}
	if !s.automatic {
		p = append(p, "Windows Time doesn't start with Windows")
	}
	if s.triggered {
		p = append(p, "Windows Time stops itself between syncs")
	}
	if s.poll > maxPoll {
		p = append(p, "Windows Time polls too rarely")
	}
	return p
}

// clockProblems returns why the clock isn't disciplined, with what it read. Reading needs no
// privileges. What couldn't be read is left at its worst, and the errors are reported with it.
func clockProblems() ([]string, []any, error) {
	s := w32State{triggered: true, poll: never}
	var errs []error
	var err error
	if s.steered, err = readSteered(); err != nil {
		errs = append(errs, err)
	}
	if err := readService(&s); err != nil {
		errs = append(errs, err)
	}
	if s.poll, err = readPoll(); err != nil {
		errs = append(errs, err)
	}

	poll := any(s.poll)
	if s.poll == never {
		poll = "never"
	}
	attrs := []any{"steered", s.steered, "w32timeRunning", s.running, "automatic", s.automatic,
		"triggered", s.triggered, "poll", poll, "maxPoll", maxPoll}
	if err := errors.Join(errs...); err != nil {
		attrs = append(attrs, "unread", err)
	}
	return s.problems(), attrs, nil
}

// kernel32.dll doesn't export GetSystemTimeAdjustmentPrecise: Windows SDK 10.0.26100's
// mincore.lib imports it from this API set (OpenClockInject's src/timesync.c)
var getSystemTimeAdjustmentPrecise = windows.NewLazySystemDLL("api-ms-win-core-sysinfo-l1-2-4.dll").
	NewProc("GetSystemTimeAdjustmentPrecise")

func readSteered() (bool, error) {
	if err := getSystemTimeAdjustmentPrecise.Find(); err != nil {
		return false, err
	}
	var adjustment, increment uint64
	var disabled int32
	r, _, err := getSystemTimeAdjustmentPrecise.Call(uintptr(unsafe.Pointer(&adjustment)),
		uintptr(unsafe.Pointer(&increment)), uintptr(unsafe.Pointer(&disabled)))
	if r == 0 {
		return false, fmt.Errorf("GetSystemTimeAdjustmentPrecise: %w", err)
	}
	// "FALSE indicates that periodic, programmed time adjustment is being used" (Microsoft Learn)
	return disabled == 0, nil
}

// readService reads how Windows Time runs into s, leaving s as it is if it can't
func readService(s *w32State) error {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return fmt.Errorf("OpenSCManager: %w", err)
	}
	defer func() { _ = windows.CloseServiceHandle(m) }()
	name, _ := windows.UTF16PtrFromString("W32Time")
	h, err := windows.OpenService(m, name, windows.SERVICE_QUERY_CONFIG|windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return fmt.Errorf("OpenService W32Time: %w", err)
	}
	defer func() { _ = windows.CloseServiceHandle(h) }()

	var status windows.SERVICE_STATUS
	if err := windows.QueryServiceStatus(h, &status); err != nil {
		return fmt.Errorf("QueryServiceStatus W32Time: %w", err)
	}
	cfg, err := fill(func(b []byte, needed *uint32) error {
		return windows.QueryServiceConfig(h, (*windows.QUERY_SERVICE_CONFIG)(unsafe.Pointer(&b[0])), uint32(len(b)), needed)
	})
	if err != nil {
		return fmt.Errorf("QueryServiceConfig W32Time: %w", err)
	}
	triggers, err := fill(func(b []byte, needed *uint32) error {
		return windows.QueryServiceConfig2(h, windows.SERVICE_CONFIG_TRIGGER_INFO, &b[0], uint32(len(b)), needed)
	})
	if err != nil {
		return fmt.Errorf("QueryServiceConfig2 W32Time: %w", err)
	}
	s.running = status.CurrentState == windows.SERVICE_RUNNING
	s.automatic = (*windows.QUERY_SERVICE_CONFIG)(unsafe.Pointer(&cfg[0])).StartType == windows.SERVICE_AUTO_START
	// SERVICE_TRIGGER_INFO starts with its count of triggers, cTriggers
	s.triggered = *(*uint32)(unsafe.Pointer(&triggers[0])) > 0
	return nil
}

// fill calls a function that fills a buffer, again with one of the size it asks for if the
// first was too small
func fill(f func(b []byte, needed *uint32) error) ([]byte, error) {
	b := make([]byte, 1024)
	for {
		var needed uint32
		err := f(b, &needed)
		if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) || needed <= uint32(len(b)) {
			return b, err
		}
		b = make([]byte, needed)
	}
}

// Windows Time's settings, under each of w32Roots
const (
	parameters = "Parameters"
	config     = "Config"
	ntpClient  = `TimeProviders\NtpClient`
)

// w32Roots hold Windows Time's settings. Group Policy's values take precedence over the
// service's own, value by value (Microsoft Learn, "Windows Time service tools and settings").
var w32Roots = []string{`SOFTWARE\Policies\Microsoft\W32Time`, `SYSTEM\CurrentControlSet\Services\W32Time`}

// readValue reads a Windows Time setting from the first root that has it. A root that has it but
// can't be read is an error: a policy's value is never passed over for the service's own.
func readValue[T any](subkey, name string, get func(registry.Key, string) (T, uint32, error)) (T, error) {
	var zero T
	for _, root := range w32Roots {
		k, err := registry.OpenKey(registry.LOCAL_MACHINE, root+`\`+subkey, registry.QUERY_VALUE)
		if errors.Is(err, registry.ErrNotExist) {
			continue
		}
		if err != nil {
			return zero, fmt.Errorf("reading Windows Time's %s\\%s: %w", subkey, name, err)
		}
		v, _, err := get(k, name)
		k.Close()
		if errors.Is(err, registry.ErrNotExist) {
			continue
		}
		if err != nil {
			return zero, fmt.Errorf("reading Windows Time's %s\\%s: %w", subkey, name, err)
		}
		return v, nil
	}
	return zero, fmt.Errorf("reading Windows Time's %s\\%s: %w", subkey, name, registry.ErrNotExist)
}

// readPoll returns the longest Windows Time waits between polls: SpecialPollInterval for peers
// flagged 0x1 under Type NTP or AllSync, 2^MaxPollInterval seconds otherwise, never under Type
// NoSync
func readPoll() (time.Duration, error) {
	typ, err := readValue(parameters, "Type", registry.Key.GetStringValue)
	if err != nil {
		return never, err
	}
	if strings.EqualFold(typ, "NoSync") {
		return never, nil
	}
	if strings.EqualFold(typ, "NTP") || strings.EqualFold(typ, "AllSync") {
		// domain members have no NtpServer (Microsoft Learn), so absent is no peers
		servers, err := readValue(parameters, "NtpServer", registry.Key.GetStringValue)
		if err != nil && !errors.Is(err, registry.ErrNotExist) {
			return never, err
		}
		if specialInterval(servers) {
			v, err := readValue(ntpClient, "SpecialPollInterval", registry.Key.GetIntegerValue)
			if err != nil {
				return never, err
			}
			return time.Duration(v) * time.Second, nil
		}
	}
	v, err := readValue(config, "MaxPollInterval", registry.Key.GetIntegerValue)
	if err != nil {
		return never, err
	}
	if v >= 32 {
		return never, nil
	}
	return time.Second << v, nil
}

// specialInterval reports whether a peer in NtpServer has flag 0x1, which polls it every
// SpecialPollInterval. Peers are separated by spaces, each optionally followed by ",flags" in
// hexadecimal (Microsoft Learn, "Windows Time service tools and settings").
func specialInterval(servers string) bool {
	for peer := range strings.FieldsSeq(servers) {
		_, flags, ok := strings.Cut(peer, ",")
		if !ok {
			continue
		}
		v, err := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(flags), "0x"), 16, 32)
		if err == nil && v&0x1 != 0 {
			return true
		}
	}
	return false
}

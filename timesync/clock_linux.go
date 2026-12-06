package timesync

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

// maxSyncError is the ceiling of the kernel's maxerror, NTP_PHASE_LIMIT (include/linux/timex.h,
// Linux c3500c5). maxerror starts there at boot and grows by 500 us a second (kernel/time/ntp.c)
// until a time client resets it, as chrony, ntpd and systemd-timesyncd do on each update. Below
// it, systemd's timedatectl reports the clock as synchronized (ntp_synced in
// src/timedate/timedated.c, systemd f9f775d), ignoring STA_UNSYNC, which chrony keeps set unless
// rtcsync is on (sys_timex.c, chrony 372462c).
const maxSyncError = 16 * time.Second

// clockProblems returns why the clock isn't disciplined, with what it read. Reading needs no
// privileges, and Docker's default seccomp profile allows it (moby/profiles a0fa708).
func clockProblems() ([]string, []any, error) {
	var tx unix.Timex // no Modes: only read
	if _, err := unix.Adjtimex(&tx); err != nil {
		return nil, nil, fmt.Errorf("adjtimex: %w", err)
	}
	maxError := time.Duration(tx.Maxerror) * time.Microsecond
	attrs := []any{"maxerror", maxError}
	if maxError >= maxSyncError {
		return []string{"no time client is synchronizing the clock"}, attrs, nil
	}
	return nil, attrs, nil
}

//go:build unix

package redact

import (
	"syscall"
	"time"
)

// cpuTime is the CPU time the process has used, user and system: a run that the machine makes wait, because others are using it,
// takes no more of it. It is not a count of work: the same run takes more of it on a slower core, or on one shared with a busy thread
// (see quadraticRatio).
func cpuTime() time.Duration {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return time.Duration(time.Now().UnixNano())
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

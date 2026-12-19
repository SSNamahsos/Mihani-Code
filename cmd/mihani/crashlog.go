package main

import (
	"os"
	"path/filepath"
	"runtime/debug"
)

// maxCrashLog is where the log is cleared at startup, so it cannot grow
// without bound across months of launches.
const maxCrashLog = 1 << 20

// crashLogPath is where a fatal error is recorded.
func crashLogPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".mihani", "crash.log"), nil
}

// installCrashLog copies a fatal Go runtime error (concurrent map access, an
// unrecovered panic, out of memory) and its goroutine dump into
// ~/.mihani/crash.log. Those errors cannot be recovered, and the dump scrolls
// off a terminal that was left running overnight, so without this the cause of
// a crash is lost. It returns the open file (to keep alive for the whole run)
// or nil when logging could not be set up; failing to log never blocks startup.
func installCrashLog() *os.File {
	p, err := crashLogPath()
	if err != nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		return nil
	}
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if info, err := os.Stat(p); err == nil && info.Size() > maxCrashLog {
		flags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	}
	f, err := os.OpenFile(p, flags, 0600)
	if err != nil {
		return nil
	}
	if err := debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
		_ = f.Close()
		return nil
	}
	// A panic names the goroutine that hit it; the others show what the rest of
	// the program was doing, which is what a race needs.
	debug.SetTraceback("all")
	return f
}

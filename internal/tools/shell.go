package tools

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

func (r Runner) runBash(parent context.Context, command string, timeoutSec int) string {
	command = strings.TrimSpace(command)
	if command == "" || command == "<nil>" {
		return "ERROR: command is empty"
	}
	if parent.Err() != nil {
		return stoppedReport("the turn was interrupted before the command started", "cancelled before it started", 0, "")
	}
	commandCtx, cancel := context.WithTimeout(parent, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	cmd := shellCommand(commandCtx, command)
	cmd.Dir = r.Root
	cmd.WaitDelay = 3 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "ERROR: " + err.Error()
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return "ERROR: " + err.Error()
	}
	prepareProcess(cmd, command)
	cmd.Cancel = func() error { return killTree(cmd) }
	if err := cmd.Start(); err != nil {
		return "ERROR: " + err.Error()
	}

	var (
		buf  bytes.Buffer
		mu   sync.Mutex
		last time.Time
		wg   sync.WaitGroup
	)
	pump := func(rd io.Reader) {
		defer wg.Done()
		tmp := make([]byte, 4096)
		for {
			n, readErr := rd.Read(tmp)
			if n > 0 {
				var snap string
				var send bool
				mu.Lock()
				buf.Write(tmp[:n])
				if buf.Len() > 256*1024 {
					b := buf.Bytes()
					buf.Reset()
					buf.Write(b[len(b)-128*1024:])
				}
				if r.OnOutput != nil && time.Since(last) >= 200*time.Millisecond {
					last = time.Now()
					snap = clipTail(buf.String(), 4000)
					send = true
				}
				mu.Unlock()
				if send {
					r.OnOutput(snap)
				}
			}
			if readErr != nil {
				return
			}
		}
	}
	wg.Add(2)
	go pump(stdout)
	go pump(stderr)

	waitErr := cmd.Wait()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}

	mu.Lock()
	out := buf.String()
	mu.Unlock()
	if r.OnOutput != nil {
		r.OnOutput(clipTail(out, 4000))
	}

	switch {
	case parent.Err() != nil:
		return stoppedReport("the run was interrupted before the command exited", "cancelled and the process tree was killed", timeoutSec, out)
	case commandCtx.Err() == context.DeadlineExceeded:
		return stoppedReport("the program was still running when the time limit hit, so it was stopped. This is normal for a game loop, a server, or a script waiting for input", "timed out after "+itoa(timeoutSec)+"s and the process tree was killed", timeoutSec, out)
	case waitErr != nil:
		text := outputForReport(out)
		if text == "(no output)" {
			return "(exit: " + waitErr.Error() + ")"
		}
		return text + "\n(exit: " + waitErr.Error() + ")"
	default:
		if strings.TrimSpace(out) == "" {
			return ""
		}
		return limit(strings.ReplaceAll(out, "\r\n", "\n"), 10000)
	}
}

func stoppedReport(why, status string, _ int, out string) string {
	return "STOPPED: command " + status + ".\nWhat happened: " + why + ". Read the output below before deciding the script failed.\nOutput:\n" + outputForReport(out)
}

func outputForReport(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimRight(s, "\n")
	if strings.TrimSpace(s) == "" {
		return "(no output)"
	}
	const max = 8000
	if len(s) <= max {
		return s
	}
	head := Truncate(s, 2500)
	tail := s[len(s)-4500:]
	for len(tail) > 0 {
		r, size := utf8.DecodeRuneInString(tail)
		if r != utf8.RuneError || size != 1 {
			break
		}
		tail = tail[1:]
	}
	return head + "\n...(output truncated)...\n" + tail
}

func clipTail(s string, n int) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if len(s) <= n {
		return s
	}
	tail := s[len(s)-n:]
	for len(tail) > 0 {
		r, size := utf8.DecodeRuneInString(tail)
		if r != utf8.RuneError || size != 1 {
			break
		}
		tail = tail[1:]
	}
	return tail
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func shellCommand(ctx context.Context, command string) *exec.Cmd {
	if isWindows() {
		return exec.CommandContext(ctx, "cmd", "/C", command)
	}
	shell := "/bin/sh"
	if s, err := exec.LookPath("bash"); err == nil {
		shell = s
	}
	return exec.CommandContext(ctx, shell, "-c", command)
}

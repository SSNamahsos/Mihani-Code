package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBashTimeoutStopsTheProcessTree(t *testing.T) {
	root := t.TempDir()
	var command string
	if runtime.GOOS == "windows" {
		script := filepath.Join(root, "loop.ps1")
		if err := os.WriteFile(script, []byte("$PID | Set-Content -Path pid.txt\r\nwhile ($true) { Start-Sleep -Seconds 1 }\r\n"), 0644); err != nil {
			t.Fatal(err)
		}
		command = "powershell -NoProfile -File " + script
	} else {
		command = `echo $$ > pid.txt; while true; do sleep 1; done`
	}
	start := time.Now()
	out := Runner{Root: root}.Run(context.Background(), "bash", map[string]any{
		"command": command,
		"timeout": 3,
	})
	if time.Since(start) > 12*time.Second {
		t.Fatalf("command did not return after the timeout: %s", out)
	}
	if !strings.Contains(out, "timed out after 3s") || !strings.Contains(out, "process tree was killed") || !strings.Contains(out, "What happened:") {
		t.Fatalf("report missing stop details:\n%s", out)
	}
	pidPath := filepath.Join(root, "pid.txt")
	var pid string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(pidPath)
		if err == nil {
			pid = strings.TrimSpace(string(b))
			if pid != "" {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if pid == "" {
		t.Fatalf("pid file was not written:\n%s", out)
	}
	if _, err := strconv.Atoi(pid); err != nil {
		t.Fatalf("pid %q is not a number", pid)
	}
	time.Sleep(400 * time.Millisecond)
	if processAlive(pid) {
		_ = killPID(pid)
		t.Fatalf("process %s was still running after the tool returned", pid)
	}
}

func TestBashStreamsOutputBeforeItStops(t *testing.T) {
	root := t.TempDir()
	var command string
	if runtime.GOOS == "windows" {
		command = `echo hello-from-script& ping -n 8 127.0.0.1 > nul`
	} else {
		command = `echo hello-from-script; sleep 8`
	}
	var (
		mu    sync.Mutex
		snaps []string
	)
	out := Runner{Root: root, OnOutput: func(s string) {
		mu.Lock()
		snaps = append(snaps, s)
		mu.Unlock()
	}}.Run(context.Background(), ToolBash, map[string]any{
		"command": command,
		"timeout": 2,
	})
	if !strings.Contains(out, "hello-from-script") {
		t.Fatalf("final report lost the script output:\n%s", out)
	}
	seen := false
	mu.Lock()
	defer mu.Unlock()
	for _, snap := range snaps {
		if strings.Contains(snap, "hello-from-script") {
			seen = true
			break
		}
	}
	if !seen {
		t.Fatal("live output never included the script's text")
	}
}

func TestWindowsBashPreservesPowerShellQuotesAndDollarVars(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows-only cmd.exe quoting regression test")
	}
	root := t.TempDir()
	cmd := `powershell -NoProfile -NonInteractive -Command "$x = 'quoted-ok'; Write-Output ($x + '-42')"`
	out := Runner{Root: root}.Run(context.Background(), ToolBash, map[string]any{
		"command": cmd,
		"timeout": 15,
	})
	if !strings.Contains(out, "quoted-ok-42") {
		t.Fatalf("Windows shell mangled PowerShell quotes/$ variable:\n%s", out)
	}
}

func processAlive(pid string) bool {
	if runtime.GOOS == "windows" {
		out, err := exec.Command("tasklist", "/FI", "PID eq "+pid, "/NH").Output()
		if err != nil {
			return false
		}
		text := string(out)
		return strings.Contains(text, pid) && !strings.Contains(strings.ToLower(text), "no tasks")
	}
	err := exec.Command("kill", "-0", pid).Run()
	return err == nil
}

func killPID(pid string) error {
	if runtime.GOOS == "windows" {
		return exec.Command("taskkill", "/F", "/T", "/PID", pid).Run()
	}
	return exec.Command("kill", "-9", pid).Run()
}

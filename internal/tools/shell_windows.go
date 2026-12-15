//go:build windows

package tools

import (
	"os/exec"
	"strconv"
	"syscall"
)

func isWindows() bool { return true }

func prepareProcess(cmd *exec.Cmd, rawCommand string) {
	// Pass the raw command verbatim to cmd.exe via SysProcAttr.CmdLine using
	// /D (skip AutoRun) and /S /C "<cmd>" (strip only the single outer quote
	// pair). Go's default exec.Command("cmd", "/C", rawCommand) runs
	// syscall.EscapeArg which converts internal " into \", mangling PowerShell
	// -Command "...", $ variables, and quoted paths inside cmd.exe.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP,
		CmdLine:       `cmd.exe /D /S /C "` + rawCommand + `"`,
	}
}

func killTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	killer := exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(cmd.Process.Pid))
	_ = killer.Run()
	return cmd.Process.Kill()
}

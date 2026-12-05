//go:build windows

package main

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestWindowsProcessCommandLinePopulated(t *testing.T) {
	marker := "sinthmux-codex-cmdline-probe"
	cmd := exec.Command("cmd", "/c", "ping -n 4 127.0.0.1 >nul & rem "+marker)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		procs := listDescendantProcesses(context.Background(), os.Getpid())
		for _, p := range procs {
			if p.PID == cmd.Process.Pid && strings.Contains(strings.ToLower(p.Args), marker) {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	procs := listDescendantProcesses(context.Background(), os.Getpid())
	t.Fatalf("expected child process args containing %q, got %+v", marker, procs)
}

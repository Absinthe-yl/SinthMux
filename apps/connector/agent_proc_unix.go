//go:build !windows

package main

import (
	"context"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type unixProcEntry struct {
	pid       int
	ppid      int
	startedAt time.Time
	name      string
	args      string
}

func listDescendantProcesses(ctx context.Context, rootPID int) []procInfo {
	if rootPID <= 0 || ctx.Err() != nil {
		return nil
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cmdCtx, "ps", "-eo", "pid=,ppid=,etime=,args=").Output()
	if err != nil {
		return nil
	}

	now := time.Now()
	children := make(map[int][]unixProcEntry)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil || pid <= 0 {
			continue
		}
		var startedAt time.Time
		if dur, ok := parsePSEtime(fields[2]); ok {
			startedAt = now.Add(-dur)
		}
		args := strings.Join(fields[3:], " ")
		name := strings.ToLower(filepath.Base(fields[3]))
		children[ppid] = append(children[ppid], unixProcEntry{
			pid:       pid,
			ppid:      ppid,
			startedAt: startedAt,
			name:      name,
			args:      args,
		})
	}

	visited := map[int]bool{rootPID: true}
	queue := []int{rootPID}
	var result []procInfo
	for len(queue) > 0 {
		parent := queue[0]
		queue = queue[1:]
		for _, child := range children[parent] {
			if visited[child.pid] {
				continue
			}
			visited[child.pid] = true
			queue = append(queue, child.pid)
			result = append(result, procInfo{
				PID:       child.pid,
				Name:      child.name,
				Args:      child.args,
				StartedAt: child.startedAt,
			})
		}
	}
	return result
}

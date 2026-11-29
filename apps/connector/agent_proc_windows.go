//go:build windows

package main

import (
	"context"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type winProcEntry struct {
	pid uint32
	exe string
}

func listDescendantProcesses(ctx context.Context, rootPID int) []procInfo {
	if rootPID <= 0 || ctx.Err() != nil {
		return nil
	}
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer func() { _ = windows.CloseHandle(snap) }()

	children := make(map[uint32][]winProcEntry)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snap, &entry); err != nil {
		return nil
	}
	for {
		exe := windows.UTF16ToString(entry.ExeFile[:])
		children[entry.ParentProcessID] = append(children[entry.ParentProcessID], winProcEntry{
			pid: entry.ProcessID,
			exe: exe,
		})
		if err := windows.Process32Next(snap, &entry); err != nil {
			break
		}
	}

	root := uint32(rootPID)
	visited := map[uint32]bool{root: true}
	queue := []uint32{root}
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
			name := strings.ToLower(strings.TrimSuffix(filepath.Base(child.exe), ".exe"))
			result = append(result, procInfo{
				PID:       int(child.pid),
				Name:      name,
				StartedAt: processStartTimeWindows(child.pid),
			})
		}
	}
	return result
}

func processStartTimeWindows(pid uint32) time.Time {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return time.Time{}
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return time.Time{}
	}
	return time.Unix(0, creation.Nanoseconds())
}

//go:build windows

package main

import (
	"context"
	"encoding/binary"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ntdll                      = windows.NewLazySystemDLL("ntdll.dll")
	procNtQueryInfoProcess     = ntdll.NewProc("NtQueryInformationProcess")
)

const (
	processCommandLineInformation = 60
	statusInfoLengthMismatch      = 0xC0000004
)

type winUnicodeString struct {
	Length        uint16
	MaximumLength uint16
	Buffer        *uint16
}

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
			startedAt, args := processDetailsWindows(child.pid)
			result = append(result, procInfo{
				PID:       int(child.pid),
				Name:      name,
				Args:      args,
				StartedAt: startedAt,
			})
		}
	}
	return result
}

func processDetailsWindows(pid uint32) (time.Time, string) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return time.Time{}, ""
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var startedAt time.Time
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err == nil {
		startedAt = time.Unix(0, creation.Nanoseconds())
	}
	return startedAt, processCommandLineWindows(h)
}

func processCommandLineWindows(h windows.Handle) string {
	buf := make([]byte, 1024)
	for attempt := 0; attempt < 2; attempt++ {
		var retLen uint32
		r1, _, _ := procNtQueryInfoProcess.Call(
			uintptr(h),
			uintptr(processCommandLineInformation),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(len(buf)),
			uintptr(unsafe.Pointer(&retLen)),
		)
		if r1 == 0 {
			if len(buf) < int(unsafe.Sizeof(winUnicodeString{})) {
				return ""
			}
			us := (*winUnicodeString)(unsafe.Pointer(&buf[0]))
			if us.Length == 0 || us.Buffer == nil {
				return ""
			}
			base := uintptr(unsafe.Pointer(&buf[0]))
			ptr := uintptr(unsafe.Pointer(us.Buffer))
			end := ptr + uintptr(us.Length)
			if ptr < base || end > base+uintptr(len(buf)) {
				return ""
			}
			offset := int(ptr - base)
			count := int(us.Length) / 2
			u16 := make([]uint16, count)
			for i := 0; i < count; i++ {
				u16[i] = binary.LittleEndian.Uint16(buf[offset+i*2:])
			}
			runtime.KeepAlive(buf)
			return windows.UTF16ToString(u16)
		}
		if uint32(r1) == statusInfoLengthMismatch && retLen > uint32(len(buf)) && retLen <= 64*1024 {
			buf = make([]byte, retLen)
			continue
		}
		return ""
	}
	return ""
}

//go:build windows

package client

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func isPulseDeskClientExe(name, selfBase string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	if selfBase != "" && strings.EqualFold(lower, selfBase) {
		return true
	}
	if !strings.HasPrefix(lower, "pulsedesk") || !strings.HasSuffix(lower, ".exe") {
		return false
	}
	for _, srvTag := range []string{"hbbs", "hbbr", "cloud", "utils"} {
		if strings.Contains(lower, srvTag) {
			return false
		}
	}
	return true
}

func terminateStalePlatformProcesses() {
	selfPID := uint32(os.Getpid())
	selfExe, _ := os.Executable()
	selfBase := strings.ToLower(filepath.Base(selfExe))

	snap, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return
	}
	defer syscall.CloseHandle(snap)

	var pe syscall.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	if err := syscall.Process32First(snap, &pe); err != nil {
		return
	}

	terminatedAny := false
	for {
		if pe.ProcessID != 0 && pe.ProcessID != selfPID {
			exeName := syscall.UTF16ToString(pe.ExeFile[:])
			if isPulseDeskClientExe(exeName, selfBase) {
				if hProc, oerr := syscall.OpenProcess(syscall.PROCESS_TERMINATE, false, pe.ProcessID); oerr == nil {
					_ = syscall.TerminateProcess(hProc, 0)
					_ = syscall.CloseHandle(hProc)
					terminatedAny = true
				}
			}
		}
		pe.Size = uint32(unsafe.Sizeof(pe))
		if err := syscall.Process32Next(snap, &pe); err != nil {
			break
		}
	}
	if terminatedAny {
		time.Sleep(180 * time.Millisecond)
	}
}

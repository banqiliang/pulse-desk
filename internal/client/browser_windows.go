//go:build windows

package client

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	pulseDeskAUMID   = "io.pulsedesk.client"
	pulseDeskTitle   = "PulseDesk 远控"
	coinitApartment  = 0x2
	imageIcon        = 1
	smCxIcon         = 11
	smCyIcon         = 12
	smCxSmIcon       = 49
	smCySmIcon       = 50
	wmGetIcon        = 0x007F
	wmSetIcon        = 0x0080
	iconSmall        = 0
	iconBig          = 1
	smtoAbortIfHung  = 0x0002
	vtLPWSTR         = 31
)

var (
	winShell32 = syscall.NewLazyDLL("shell32.dll")
	winOle32   = syscall.NewLazyDLL("ole32.dll")

	procSetCurrentProcessAUMID = winShell32.NewProc("SetCurrentProcessExplicitAppUserModelID")
	procSHGetPropStoreForWnd   = winShell32.NewProc("SHGetPropertyStoreForWindow")
	procExtractIconExW         = winShell32.NewProc("ExtractIconExW")

	procCoInitializeEx   = winOle32.NewProc("CoInitializeEx")
	procCoUninitialize   = winOle32.NewProc("CoUninitialize")
	procPropVariantClear = winOle32.NewProc("PropVariantClear")

	procGetModuleHandleW       = winKernel32.NewProc("GetModuleHandleW")
	procLstrlenW               = winKernel32.NewProc("lstrlenW")
	procLoadImageW             = winUser32.NewProc("LoadImageW")
	procEnumWindows            = winUser32.NewProc("EnumWindows")
	procIsWindowVisible        = winUser32.NewProc("IsWindowVisible")
	procGetWindowTextW         = winUser32.NewProc("GetWindowTextW")
	procGetWindowThreadProcID  = winUser32.NewProc("GetWindowThreadProcessId")
	procSendMessageTimeoutW    = winUser32.NewProc("SendMessageTimeoutW")
)

// {886D8EEB-8CF2-4446-8D02-CDBA1DBDCF99}
var iidIPropertyStore = [16]byte{
	0xeb, 0x8e, 0x6d, 0x88,
	0xf2, 0x8c,
	0x46, 0x44,
	0x8d, 0x02, 0xcd, 0xba, 0x1d, 0xbd, 0xcf, 0x99,
}

// {9F4C2855-9F79-4B39-A8D0-E1D42DE1D5F3}
var fmtidAppUserModel = [16]byte{
	0x55, 0x28, 0x4c, 0x9f,
	0x79, 0x9f,
	0x39, 0x4b,
	0xa8, 0xd0, 0xe1, 0xd4, 0x2d, 0xe1, 0xd5, 0xf3,
}

type propertyKey struct {
	fmtid [16]byte
	pid   uint32
}

type propVariant struct {
	vt  uint16
	r1  uint16
	r2  uint16
	r3  uint16
	val uintptr
	pad uintptr
}

type propertyStoreVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
	GetCount       uintptr
	GetAt          uintptr
	GetValue       uintptr
	SetValue       uintptr
	Commit         uintptr
}

var (
	enumCbOnce sync.Once
	enumCbPtr  uintptr

	enumMu       sync.Mutex
	enumTargetID uint32
	enumMatched  []uintptr
)

func initEnumCallback() {
	enumCbOnce.Do(func() {
		enumCbPtr = syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
			vis, _, _ := procIsWindowVisible.Call(hwnd)
			if vis == 0 {
				return 1
			}
			var titleBuf [256]uint16
			n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&titleBuf[0])), uintptr(len(titleBuf)))
			title := ""
			if n > 0 {
				title = syscall.UTF16ToString(titleBuf[:n])
			}
			var winPID uint32
			_, _, _ = procGetWindowThreadProcID.Call(hwnd, uintptr(unsafe.Pointer(&winPID)))

			match := strings.Contains(title, pulseDeskTitle) ||
				(enumTargetID != 0 && winPID == enumTargetID && title != "")
			if match {
				enumMatched = append(enumMatched, hwnd)
			}
			return 1
		})
	})
}

func resolveWebviewProfileDir() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = os.TempDir()
	}
	dir := filepath.Join(base, "PulseDesk", "webview")
	_ = os.MkdirAll(dir, 0o700)
	return dir
}

func OpenAppWindow(targetURL string) {
	if p, err := syscall.UTF16PtrFromString(pulseDeskAUMID); err == nil {
		_, _, _ = procSetCurrentProcessAUMID.Call(uintptr(unsafe.Pointer(p)))
	}

	profileDir := resolveWebviewProfileDir()
	candidates := []string{
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
		`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
	}
	for _, exe := range candidates {
		if _, err := os.Stat(exe); err != nil {
			continue
		}
		cmd := exec.Command(
			exe,
			"--app="+targetURL,
			"--user-data-dir="+profileDir,
			"--no-first-run",
			"--no-default-browser-check",
			"--window-size=1140,780",
		)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		if cmd.Start() == nil {
			pid := uint32(cmd.Process.Pid)
			go stampPulseDeskWindows(pid)
			return
		}
	}
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Start()
}

func loadEmbeddedIcons(exePath string) (hBig, hSmall uintptr) {
	hInst, _, _ := procGetModuleHandleW.Call(0)
	cxBig, _, _ := procGetSystemMetrics.Call(smCxIcon)
	cyBig, _, _ := procGetSystemMetrics.Call(smCyIcon)
	cxSmall, _, _ := procGetSystemMetrics.Call(smCxSmIcon)
	cySmall, _, _ := procGetSystemMetrics.Call(smCySmIcon)

	if hInst != 0 {
		hBig, _, _ = procLoadImageW.Call(hInst, 1, imageIcon, cxBig, cyBig, 0)
		hSmall, _, _ = procLoadImageW.Call(hInst, 1, imageIcon, cxSmall, cySmall, 0)
	}
	if (hBig == 0 || hSmall == 0) && exePath != "" {
		if exePtr, err := syscall.UTF16PtrFromString(exePath); err == nil {
			var fbBig, fbSmall uintptr
			_, _, _ = procExtractIconExW.Call(
				uintptr(unsafe.Pointer(exePtr)),
				0,
				uintptr(unsafe.Pointer(&fbBig)),
				uintptr(unsafe.Pointer(&fbSmall)),
				1,
			)
			if hBig == 0 {
				hBig = fbBig
			}
			if hSmall == 0 {
				hSmall = fbSmall
			}
		}
	}
	return hBig, hSmall
}

func readPropVtbl(storePtr uintptr) (propertyStoreVtbl, bool) {
	var vtblPtr uintptr
	var vtbl propertyStoreVtbl
	if storePtr == 0 {
		return vtbl, false
	}
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&vtblPtr)), storePtr, unsafe.Sizeof(vtblPtr))
	if vtblPtr == 0 {
		return vtbl, false
	}
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&vtbl)), vtblPtr, unsafe.Sizeof(vtbl))
	return vtbl, true
}

func getWindowAUMID(storePtr uintptr, vtbl propertyStoreVtbl) string {
	pk := propertyKey{fmtid: fmtidAppUserModel, pid: 5}
	var pv propVariant
	hr, _, _ := syscall.SyscallN(
		vtbl.GetValue,
		storePtr,
		uintptr(unsafe.Pointer(&pk)),
		uintptr(unsafe.Pointer(&pv)),
	)
	if hr != 0 {
		return ""
	}
	defer procPropVariantClear.Call(uintptr(unsafe.Pointer(&pv)))
	if pv.vt != vtLPWSTR || pv.val == 0 {
		return ""
	}
	length, _, _ := procLstrlenW.Call(pv.val)
	if length == 0 || length > 512 {
		return ""
	}
	buf := make([]uint16, int(length))
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), pv.val, length*2)
	return syscall.UTF16ToString(buf)
}

func setPropString(storePtr uintptr, vtbl propertyStoreVtbl, pid uint32, value string) bool {
	u, err := syscall.UTF16FromString(value)
	if err != nil || len(u) == 0 {
		return false
	}
	pk := propertyKey{fmtid: fmtidAppUserModel, pid: pid}
	pv := propVariant{
		vt:  vtLPWSTR,
		val: uintptr(unsafe.Pointer(&u[0])),
	}
	hr, _, _ := syscall.SyscallN(
		vtbl.SetValue,
		storePtr,
		uintptr(unsafe.Pointer(&pk)),
		uintptr(unsafe.Pointer(&pv)),
	)
	runtime.KeepAlive(u)
	return hr == 0
}

func stampWindowProperties(hwnd uintptr, exePath string) {
	var storePtr uintptr
	hr, _, _ := procSHGetPropStoreForWnd.Call(
		hwnd,
		uintptr(unsafe.Pointer(&iidIPropertyStore[0])),
		uintptr(unsafe.Pointer(&storePtr)),
	)
	if hr != 0 || storePtr == 0 {
		return
	}
	vtbl, ok := readPropVtbl(storePtr)
	if !ok {
		return
	}
	defer syscall.SyscallN(vtbl.Release, storePtr)

	if getWindowAUMID(storePtr, vtbl) == pulseDeskAUMID {
		return
	}

	// Per Microsoft Win32 docs, Relaunch* properties MUST be set before AppUserModel.ID.
	if exePath != "" {
		setPropString(storePtr, vtbl, 2, `"`+exePath+`"`)
		setPropString(storePtr, vtbl, 3, exePath+",0")
	}
	setPropString(storePtr, vtbl, 4, pulseDeskTitle)
	setPropString(storePtr, vtbl, 5, pulseDeskAUMID)
	_, _, _ = syscall.SyscallN(vtbl.Commit, storePtr)
}

func stampWindowIcons(hwnd, hBig, hSmall uintptr) {
	if hBig != 0 {
		var curBig uintptr
		_, _, _ = procSendMessageTimeoutW.Call(hwnd, wmGetIcon, iconBig, 0, smtoAbortIfHung, 300, uintptr(unsafe.Pointer(&curBig)))
		if curBig != hBig {
			var res uintptr
			_, _, _ = procSendMessageTimeoutW.Call(hwnd, wmSetIcon, iconBig, hBig, smtoAbortIfHung, 500, uintptr(unsafe.Pointer(&res)))
		}
	}
	if hSmall != 0 {
		var curSmall uintptr
		_, _, _ = procSendMessageTimeoutW.Call(hwnd, wmGetIcon, iconSmall, 0, smtoAbortIfHung, 300, uintptr(unsafe.Pointer(&curSmall)))
		if curSmall != hSmall {
			var res uintptr
			_, _, _ = procSendMessageTimeoutW.Call(hwnd, wmSetIcon, iconSmall, hSmall, smtoAbortIfHung, 500, uintptr(unsafe.Pointer(&res)))
		}
	}
}

func stampPulseDeskWindows(targetPID uint32) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hr, _, _ := procCoInitializeEx.Call(0, coinitApartment)
	if hr == 0 || hr == 1 {
		defer procCoUninitialize.Call()
	}

	exePath, _ := os.Executable()
	hBig, hSmall := loadEmbeddedIcons(exePath)
	initEnumCallback()

	for tick := 0; ; tick++ {
		enumMu.Lock()
		enumTargetID = targetPID
		enumMatched = enumMatched[:0]
		_, _, _ = procEnumWindows.Call(enumCbPtr, 0)
		hwnds := make([]uintptr, len(enumMatched))
		copy(hwnds, enumMatched)
		enumMu.Unlock()

		for _, hwnd := range hwnds {
			stampWindowProperties(hwnd, exePath)
			stampWindowIcons(hwnd, hBig, hSmall)
		}

		if tick < 60 {
			time.Sleep(250 * time.Millisecond)
		} else {
			time.Sleep(1500 * time.Millisecond)
		}
	}
}

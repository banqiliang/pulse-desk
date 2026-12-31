//go:build windows

package client

import (
	"syscall"
	"unicode/utf16"
	"unsafe"
)

var (
	winKernel32            = syscall.NewLazyDLL("kernel32.dll")
	procOpenClipboard      = winUser32.NewProc("OpenClipboard")
	procCloseClipboard     = winUser32.NewProc("CloseClipboard")
	procEmptyClipboard     = winUser32.NewProc("EmptyClipboard")
	procSetClipboardData   = winUser32.NewProc("SetClipboardData")
	procGlobalAlloc        = winKernel32.NewProc("GlobalAlloc")
	procGlobalLock         = winKernel32.NewProc("GlobalLock")
	procGlobalUnlock       = winKernel32.NewProc("GlobalUnlock")
	procRtlMoveMemory      = winKernel32.NewProc("RtlMoveMemory")
)

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

func WriteClipboard(text string) error {
	r, _, _ := procOpenClipboard.Call(0)
	if r == 0 {
		return nil
	}
	defer procCloseClipboard.Call()
	_, _, _ = procEmptyClipboard.Call()

	u := utf16.Encode([]rune(text + "\x00"))
	size := uintptr(len(u) * 2)
	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, size)
	if hMem == 0 {
		return nil
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		return nil
	}
	_, _, _ = procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&u[0])), size)
	_, _, _ = procGlobalUnlock.Call(hMem)
	_, _, _ = procSetClipboardData.Call(cfUnicodeText, hMem)
	return nil
}

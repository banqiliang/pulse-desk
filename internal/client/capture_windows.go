//go:build windows

package client

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"sync"
	"syscall"
	"unsafe"
)

var (
	winUser32                  = syscall.NewLazyDLL("user32.dll")
	winGdi32                   = syscall.NewLazyDLL("gdi32.dll")
	procSetProcessDPIAware     = winUser32.NewProc("SetProcessDPIAware")
	procGetSystemMetrics       = winUser32.NewProc("GetSystemMetrics")
	procGetDesktopWindow       = winUser32.NewProc("GetDesktopWindow")
	procGetDC                  = winUser32.NewProc("GetDC")
	procReleaseDC              = winUser32.NewProc("ReleaseDC")
	procCreateCompatibleDC     = winGdi32.NewProc("CreateCompatibleDC")
	procCreateCompatibleBitmap = winGdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject           = winGdi32.NewProc("SelectObject")
	procBitBlt                 = winGdi32.NewProc("BitBlt")
	procGetDIBits              = winGdi32.NewProc("GetDIBits")
	procDeleteObject           = winGdi32.NewProc("DeleteObject")
	procDeleteDC               = winGdi32.NewProc("DeleteDC")
)

const (
	smCxScreen = 0
	smCyScreen = 1
	srccopy    = 0x00CC0020
	biRGB      = 0
	dibRGBCols = 0
)

type bitmapInfoHeader struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type ScreenCapturer struct {
	mu     sync.Mutex
	width  int
	height int
}

func NewScreenCapturer() *ScreenCapturer {
	_, _, _ = procSetProcessDPIAware.Call()
	w, _, _ := procGetSystemMetrics.Call(smCxScreen)
	h, _, _ := procGetSystemMetrics.Call(smCyScreen)
	if w < 1 {
		w = 1280
	}
	if h < 1 {
		h = 720
	}
	return &ScreenCapturer{width: int(w), height: int(h)}
}

func (sc *ScreenCapturer) Mode() string { return "win32-gdi" }

func (sc *ScreenCapturer) Width() int {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.width
}

func (sc *ScreenCapturer) Height() int {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.height
}

func (sc *ScreenCapturer) Close() {}

func (sc *ScreenCapturer) CaptureJPEG(quality int) ([]byte, int, int, error) {
	sc.mu.Lock()
	defer sc.mu.Unlock()

	wPtr, _, _ := procGetSystemMetrics.Call(smCxScreen)
	hPtr, _, _ := procGetSystemMetrics.Call(smCyScreen)
	w, h := int(wPtr), int(hPtr)
	if w < 1 || h < 1 {
		return nil, 0, 0, errors.New("invalid screen metrics")
	}
	sc.width, sc.height = w, h

	hwnd, _, _ := procGetDesktopWindow.Call()
	hdcScreen, _, _ := procGetDC.Call(hwnd)
	if hdcScreen == 0 {
		return nil, 0, 0, errors.New("GetDC failed")
	}
	defer procReleaseDC.Call(hwnd, hdcScreen)

	hdcMem, _, _ := procCreateCompatibleDC.Call(hdcScreen)
	if hdcMem == 0 {
		return nil, 0, 0, errors.New("CreateCompatibleDC failed")
	}
	defer procDeleteDC.Call(hdcMem)

	hBmp, _, _ := procCreateCompatibleBitmap.Call(hdcScreen, uintptr(w), uintptr(h))
	if hBmp == 0 {
		return nil, 0, 0, errors.New("CreateCompatibleBitmap failed")
	}
	defer procDeleteObject.Call(hBmp)

	oldObj, _, _ := procSelectObject.Call(hdcMem, hBmp)
	defer procSelectObject.Call(hdcMem, oldObj)

	ok, _, _ := procBitBlt.Call(hdcMem, 0, 0, uintptr(w), uintptr(h), hdcScreen, 0, 0, srccopy)
	if ok == 0 {
		return nil, 0, 0, errors.New("BitBlt failed")
	}

	var bih bitmapInfoHeader
	bih.BiSize = uint32(unsafe.Sizeof(bih))
	bih.BiWidth = int32(w)
	bih.BiHeight = -int32(h) // top-down DIB
	bih.BiPlanes = 1
	bih.BiBitCount = 32
	bih.BiCompression = biRGB

	bgra := make([]byte, w*h*4)
	lines, _, _ := procGetDIBits.Call(
		hdcMem,
		hBmp,
		0,
		uintptr(h),
		uintptr(unsafe.Pointer(&bgra[0])),
		uintptr(unsafe.Pointer(&bih)),
		dibRGBCols,
	)
	if lines == 0 {
		return nil, 0, 0, errors.New("GetDIBits failed")
	}

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	dst := img.Pix
	for i := 0; i < len(bgra); i += 4 {
		dst[i] = bgra[i+2]
		dst[i+1] = bgra[i+1]
		dst[i+2] = bgra[i]
		dst[i+3] = 255
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, 0, 0, err
	}
	return buf.Bytes(), w, h, nil
}

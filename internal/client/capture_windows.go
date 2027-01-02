//go:build windows

package client

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

var (
	winUser32                        = syscall.NewLazyDLL("user32.dll")
	winGdi32                         = syscall.NewLazyDLL("gdi32.dll")
	winShcore                        = syscall.NewLazyDLL("shcore.dll")
	procSetProcessDpiAwarenessCtx    = winUser32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDpiAwarenessShcore = winShcore.NewProc("SetProcessDpiAwareness")
	procSetProcessDPIAware           = winUser32.NewProc("SetProcessDPIAware")
	procOpenInputDesktop             = winUser32.NewProc("OpenInputDesktop")
	procSetThreadDesktop             = winUser32.NewProc("SetThreadDesktop")
	procCloseDesktop                 = winUser32.NewProc("CloseDesktop")
	procGetSystemMetrics             = winUser32.NewProc("GetSystemMetrics")
	procGetDC                        = winUser32.NewProc("GetDC")
	procReleaseDC                    = winUser32.NewProc("ReleaseDC")
	procGetCursorInfo                = winUser32.NewProc("GetCursorInfo")
	procDrawIconEx                   = winUser32.NewProc("DrawIconEx")
	procCreateDCW                    = winGdi32.NewProc("CreateDCW")
	procGetDeviceCaps                = winGdi32.NewProc("GetDeviceCaps")
	procCreateCompatibleDC           = winGdi32.NewProc("CreateCompatibleDC")
	procCreateDIBSection             = winGdi32.NewProc("CreateDIBSection")
	procCreateCompatibleBitmap       = winGdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject                 = winGdi32.NewProc("SelectObject")
	procBitBlt                       = winGdi32.NewProc("BitBlt")
	procGdiFlush                     = winGdi32.NewProc("GdiFlush")
	procGetDIBits                    = winGdi32.NewProc("GetDIBits")
	procDeleteObject                 = winGdi32.NewProc("DeleteObject")
	procDeleteDC                     = winGdi32.NewProc("DeleteDC")
)

const (
	smCxScreen       = 0
	smCyScreen       = 1
	gdiHorzRes       = 8
	gdiVertRes       = 10
	srccopy          = 0x00CC0020
	captureBlt       = 0x40000000
	biRGB            = 0
	dibRGBCols       = 0
	cursorShowing    = 0x00000001
	diNormal         = 0x0003
	desktopAllAccess = 0x01FF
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

type rgbQuad struct {
	Blue     byte
	Green    byte
	Red      byte
	Reserved byte
}

// bitmapInfo includes trailing RGBQUAD color masks so GDI GetDIBits/CreateDIBSection
// never writes past the 40-byte BITMAPINFOHEADER on 32-bpp screen surfaces.
type bitmapInfo struct {
	Header bitmapInfoHeader
	Colors [3]rgbQuad
}

type winCursorInfo struct {
	CbSize  uint32
	Flags   uint32
	HCursor uintptr
	PtX     int32
	PtY     int32
}

var (
	_ [40]byte = [unsafe.Sizeof(bitmapInfoHeader{})]byte{}
	_ [52]byte = [unsafe.Sizeof(bitmapInfo{})]byte{}
	_ [24]byte = [unsafe.Sizeof(winCursorInfo{})]byte{}
)

func init() {
	enablePerMonitorDPI()
}

func enablePerMonitorDPI() {
	// 1. Windows 10 1703+: DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)
	if procSetProcessDpiAwarenessCtx.Find() == nil {
		if r, _, _ := procSetProcessDpiAwarenessCtx.Call(^uintptr(3)); r != 0 {
			return
		}
	}
	// 2. Windows 8.1+: PROCESS_PER_MONITOR_DPI_AWARE (2)
	if procSetProcessDpiAwarenessShcore.Find() == nil {
		if hr, _, _ := procSetProcessDpiAwarenessShcore.Call(2); hr == 0 {
			return
		}
	}
	// 3. Windows Vista+: SetProcessDPIAware
	if procSetProcessDPIAware.Find() == nil {
		_, _, _ = procSetProcessDPIAware.Call()
	}
}

func syncInputDesktop() {
	if procOpenInputDesktop.Find() != nil || procSetThreadDesktop.Find() != nil || procCloseDesktop.Find() != nil {
		return
	}
	hDesk, _, _ := procOpenInputDesktop.Call(0, 0, desktopAllAccess)
	if hDesk == 0 {
		return
	}
	_, _, _ = procSetThreadDesktop.Call(hDesk)
	_, _, _ = procCloseDesktop.Call(hDesk)
}

type ScreenCapturer struct {
	width  atomic.Int32
	height atomic.Int32

	mu      sync.Mutex
	dibW    int
	dibH    int
	hdcMem  uintptr
	hDib    uintptr
	oldObj  uintptr
	bitsPtr unsafe.Pointer
	rgba    *image.RGBA
	fallbackBGRA []byte
	jpegBuf bytes.Buffer
}

func NewScreenCapturer() *ScreenCapturer {
	enablePerMonitorDPI()
	w, _, _ := procGetSystemMetrics.Call(smCxScreen)
	h, _, _ := procGetSystemMetrics.Call(smCyScreen)
	if w < 1 {
		w = 1920
	}
	if h < 1 {
		h = 1080
	}
	sc := &ScreenCapturer{}
	sc.width.Store(int32(w))
	sc.height.Store(int32(h))
	return sc
}

func (sc *ScreenCapturer) Mode() string { return "win32-dib" }

func (sc *ScreenCapturer) Width() int {
	return int(sc.width.Load())
}

func (sc *ScreenCapturer) Height() int {
	return int(sc.height.Load())
}

func (sc *ScreenCapturer) releaseDIBLocked() {
	if sc.hdcMem != 0 && sc.oldObj != 0 {
		_, _, _ = procSelectObject.Call(sc.hdcMem, sc.oldObj)
		sc.oldObj = 0
	}
	if sc.hDib != 0 {
		_, _, _ = procDeleteObject.Call(sc.hDib)
		sc.hDib = 0
	}
	if sc.hdcMem != 0 {
		_, _, _ = procDeleteDC.Call(sc.hdcMem)
		sc.hdcMem = 0
	}
	sc.bitsPtr = nil
	sc.dibW = 0
	sc.dibH = 0
}

func (sc *ScreenCapturer) Close() {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.releaseDIBLocked()
}

func acquireScreenDC() (hdc uintptr, release func()) {
	hdc, _, _ = procGetDC.Call(0)
	if hdc != 0 {
		return hdc, func() { _, _, _ = procReleaseDC.Call(0, hdc) }
	}
	syncInputDesktop()
	hdc, _, _ = procGetDC.Call(0)
	if hdc != 0 {
		return hdc, func() { _, _, _ = procReleaseDC.Call(0, hdc) }
	}
	if procCreateDCW.Find() == nil {
		if disp, err := syscall.UTF16PtrFromString("DISPLAY"); err == nil {
			hdc, _, _ = procCreateDCW.Call(uintptr(unsafe.Pointer(disp)), 0, 0, 0)
			if hdc != 0 {
				return hdc, func() { _, _, _ = procDeleteDC.Call(hdc) }
			}
		}
	}
	return 0, func() {}
}

func drawCursorOverlay(hdcMem uintptr) {
	if procGetCursorInfo.Find() != nil || procDrawIconEx.Find() != nil {
		return
	}
	var ci winCursorInfo
	ci.CbSize = uint32(unsafe.Sizeof(ci))
	r, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci)))
	if r == 0 || ci.Flags&cursorShowing == 0 || ci.HCursor == 0 {
		return
	}
	_, _, _ = procDrawIconEx.Call(
		hdcMem,
		uintptr(int(ci.PtX)),
		uintptr(int(ci.PtY)),
		ci.HCursor,
		0,
		0,
		0,
		0,
		diNormal,
	)
}

func (sc *ScreenCapturer) ensureDIBLocked(hdcScreen uintptr, w, h int) bool {
	if sc.hdcMem != 0 && sc.hDib != 0 && sc.bitsPtr != nil && sc.dibW == w && sc.dibH == h {
		return true
	}
	sc.releaseDIBLocked()

	hdcMem, _, _ := procCreateCompatibleDC.Call(hdcScreen)
	if hdcMem == 0 {
		return false
	}

	var bmi bitmapInfo
	bmi.Header.BiSize = uint32(unsafe.Sizeof(bmi.Header))
	bmi.Header.BiWidth = int32(w)
	bmi.Header.BiHeight = -int32(h) // top-down BGRA surface
	bmi.Header.BiPlanes = 1
	bmi.Header.BiBitCount = 32
	bmi.Header.BiCompression = biRGB
	bmi.Header.BiSizeImage = uint32(w * h * 4)

	var bits unsafe.Pointer
	hDib, _, _ := procCreateDIBSection.Call(
		hdcScreen,
		uintptr(unsafe.Pointer(&bmi)),
		dibRGBCols,
		uintptr(unsafe.Pointer(&bits)),
		0,
		0,
	)
	if hDib == 0 || bits == nil {
		_, _, _ = procDeleteDC.Call(hdcMem)
		return false
	}
	oldObj, _, _ := procSelectObject.Call(hdcMem, hDib)
	if oldObj == 0 {
		_, _, _ = procDeleteObject.Call(hDib)
		_, _, _ = procDeleteDC.Call(hdcMem)
		return false
	}

	sc.hdcMem = hdcMem
	sc.hDib = hDib
	sc.oldObj = oldObj
	sc.bitsPtr = bits
	sc.dibW = w
	sc.dibH = h
	return true
}

func (sc *ScreenCapturer) captureFallbackDDBLocked(hdcScreen uintptr, w, h int) ([]byte, error) {
	hdcMem, _, _ := procCreateCompatibleDC.Call(hdcScreen)
	if hdcMem == 0 {
		return nil, errors.New("CreateCompatibleDC 失败")
	}
	defer procDeleteDC.Call(hdcMem)

	hBmp, _, _ := procCreateCompatibleBitmap.Call(hdcScreen, uintptr(w), uintptr(h))
	if hBmp == 0 {
		return nil, errors.New("CreateCompatibleBitmap 失败")
	}
	defer procDeleteObject.Call(hBmp)

	oldObj, _, _ := procSelectObject.Call(hdcMem, hBmp)
	ok, _, _ := procBitBlt.Call(hdcMem, 0, 0, uintptr(w), uintptr(h), hdcScreen, 0, 0, srccopy|captureBlt)
	if ok == 0 {
		ok, _, _ = procBitBlt.Call(hdcMem, 0, 0, uintptr(w), uintptr(h), hdcScreen, 0, 0, srccopy)
	}
	if ok != 0 {
		drawCursorOverlay(hdcMem)
	}
	// CRITICAL Win32 contract: hBmp MUST be deselected from hdcMem before calling GetDIBits!
	_, _, _ = procSelectObject.Call(hdcMem, oldObj)
	if ok == 0 {
		return nil, errors.New("桌面处于 Windows 锁屏或 UAC 安全桌面，暂时无法截屏")
	}

	need := w * h * 4
	if cap(sc.fallbackBGRA) < need {
		sc.fallbackBGRA = make([]byte, need)
	}
	bgra := sc.fallbackBGRA[:need]

	var bmi bitmapInfo
	bmi.Header.BiSize = uint32(unsafe.Sizeof(bmi.Header))
	bmi.Header.BiWidth = int32(w)
	bmi.Header.BiHeight = -int32(h)
	bmi.Header.BiPlanes = 1
	bmi.Header.BiBitCount = 32
	bmi.Header.BiCompression = biRGB
	bmi.Header.BiSizeImage = uint32(need)

	lines, _, _ := procGetDIBits.Call(
		hdcScreen,
		hBmp,
		0,
		uintptr(h),
		uintptr(unsafe.Pointer(&bgra[0])),
		uintptr(unsafe.Pointer(&bmi)),
		dibRGBCols,
	)
	if lines == 0 {
		return nil, errors.New("GetDIBits 读取像素失败")
	}
	return bgra, nil
}

func (sc *ScreenCapturer) CaptureJPEG(quality int) ([]byte, int, int, error) {
	sc.mu.Lock()
	defer sc.mu.Unlock()

	syncInputDesktop()
	hdcScreen, releaseScreen := acquireScreenDC()
	if hdcScreen == 0 {
		return nil, 0, 0, errors.New("无法获取 Windows 桌面显示上下文 (可能处于锁屏或 UAC 安全桌面)")
	}
	defer releaseScreen()

	w := 0
	h := 0
	if procGetDeviceCaps.Find() == nil {
		cw, _, _ := procGetDeviceCaps.Call(hdcScreen, gdiHorzRes)
		ch, _, _ := procGetDeviceCaps.Call(hdcScreen, gdiVertRes)
		w, h = int(cw), int(ch)
	}
	if w < 1 || h < 1 {
		sw, _, _ := procGetSystemMetrics.Call(smCxScreen)
		sh, _, _ := procGetSystemMetrics.Call(smCyScreen)
		w, h = int(sw), int(sh)
	}
	if w < 1 || h < 1 {
		return nil, 0, 0, fmt.Errorf("无效的屏幕分辨率 (%dx%d)", w, h)
	}
	sc.width.Store(int32(w))
	sc.height.Store(int32(h))

	var bgra []byte
	if sc.ensureDIBLocked(hdcScreen, w, h) {
		ok, _, _ := procBitBlt.Call(sc.hdcMem, 0, 0, uintptr(w), uintptr(h), hdcScreen, 0, 0, srccopy|captureBlt)
		if ok == 0 {
			ok, _, _ = procBitBlt.Call(sc.hdcMem, 0, 0, uintptr(w), uintptr(h), hdcScreen, 0, 0, srccopy)
		}
		if ok == 0 {
			// Desktop handle may have rotated (e.g. unlock); reset DIB and fall back once
			sc.releaseDIBLocked()
		} else {
			drawCursorOverlay(sc.hdcMem)
			if procGdiFlush.Find() == nil {
				_, _, _ = procGdiFlush.Call()
			}
			bgra = unsafe.Slice((*byte)(sc.bitsPtr), w*h*4)
		}
	}

	if bgra == nil {
		var err error
		bgra, err = sc.captureFallbackDDBLocked(hdcScreen, w, h)
		if err != nil {
			return nil, 0, 0, err
		}
	}

	// Smart 2x downsample on 3K/4K/5K displays when quality < 85 to keep low-latency high FPS,
	// while sc.Width()/sc.Height() preserve full physical dimensions for 1:1 normalized mouse injection.
	outW, outH := w, h
	downsample2x := w > 2560 && quality < 85 && w >= 4 && h >= 4
	if downsample2x {
		outW = w / 2
		outH = h / 2
	}

	if sc.rgba == nil || sc.rgba.Rect.Dx() != outW || sc.rgba.Rect.Dy() != outH {
		sc.rgba = image.NewRGBA(image.Rect(0, 0, outW, outH))
	}
	dst := sc.rgba.Pix

	if !downsample2x {
		for i := 0; i < len(bgra); i += 4 {
			dst[i] = bgra[i+2]
			dst[i+1] = bgra[i+1]
			dst[i+2] = bgra[i]
			dst[i+3] = 255
		}
	} else {
		srcStride := w * 4
		di := 0
		for y := 0; y < outH; y++ {
			row0 := (y * 2) * srcStride
			row1 := row0 + srcStride
			for x := 0; x < outW; x++ {
				p00 := row0 + x*8
				p01 := p00 + 4
				p10 := row1 + x*8
				p11 := p10 + 4
				dst[di] = byte((uint32(bgra[p00+2]) + uint32(bgra[p01+2]) + uint32(bgra[p10+2]) + uint32(bgra[p11+2])) >> 2)
				dst[di+1] = byte((uint32(bgra[p00+1]) + uint32(bgra[p01+1]) + uint32(bgra[p10+1]) + uint32(bgra[p11+1])) >> 2)
				dst[di+2] = byte((uint32(bgra[p00]) + uint32(bgra[p01]) + uint32(bgra[p10]) + uint32(bgra[p11])) >> 2)
				dst[di+3] = 255
				di += 4
			}
		}
	}

	sc.jpegBuf.Reset()
	if err := jpeg.Encode(&sc.jpegBuf, sc.rgba, &jpeg.Options{Quality: quality}); err != nil {
		return nil, 0, 0, err
	}
	out := make([]byte, sc.jpegBuf.Len())
	copy(out, sc.jpegBuf.Bytes())
	return out, outW, outH, nil
}

//go:build windows

package client

import (
	"strings"
	"unicode/utf16"
	"unsafe"
)

var (
	procSetCursorPos  = winUser32.NewProc("SetCursorPos")
	procMouseEvent    = winUser32.NewProc("mouse_event")
	procSendInput     = winUser32.NewProc("SendInput")
	procLockWorkStn   = winUser32.NewProc("LockWorkStation")
)

const (
	mouseMove       = 0x0001
	mouseLeftDown   = 0x0002
	mouseLeftUp     = 0x0004
	mouseRightDown  = 0x0008
	mouseRightUp    = 0x0010
	mouseMiddleDown = 0x0020
	mouseMiddleUp   = 0x0040
	mouseWheel      = 0x0800

	inputKeyboard    = 1
	keyeventfKeyUp   = 0x0002
	keyeventfUnicode = 0x0004
)

type winKeybdInput struct {
	WVk         uint16
	WScan       uint16
	DwFlags     uint32
	Time        uint32
	DwExtraInfo uintptr
}

type winInput struct {
	Type uint32
	_    uint32
	Ki   winKeybdInput
	_    [8]byte
}

// Compile-time size verification: Windows amd64 INPUT struct must be 40 bytes
var _ [40]byte = [unsafe.Sizeof(winInput{})]byte{}

func sendVK(vk uint16, up bool) {
	flags := uint32(0)
	if up {
		flags = keyeventfKeyUp
	}
	in := winInput{
		Type: inputKeyboard,
		Ki:   winKeybdInput{WVk: vk, DwFlags: flags},
	}
	_, _, _ = procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

func sendUnicode(text string) {
	for _, u := range utf16.Encode([]rune(text)) {
		down := winInput{
			Type: inputKeyboard,
			Ki:   winKeybdInput{WScan: u, DwFlags: keyeventfUnicode},
		}
		up := winInput{
			Type: inputKeyboard,
			Ki:   winKeybdInput{WScan: u, DwFlags: keyeventfUnicode | keyeventfKeyUp},
		}
		_, _, _ = procSendInput.Call(1, uintptr(unsafe.Pointer(&down)), unsafe.Sizeof(down))
		_, _, _ = procSendInput.Call(1, uintptr(unsafe.Pointer(&up)), unsafe.Sizeof(up))
	}
}

func mapWinVK(key string) uint16 {
	switch key {
	case "Enter":
		return 0x0D
	case "Escape":
		return 0x1B
	case "Backspace":
		return 0x08
	case "Delete":
		return 0x2E
	case "Tab":
		return 0x09
	case " ":
		return 0x20
	case "ArrowLeft":
		return 0x25
	case "ArrowUp":
		return 0x26
	case "ArrowRight":
		return 0x27
	case "ArrowDown":
		return 0x28
	case "Home":
		return 0x24
	case "End":
		return 0x23
	case "PageUp":
		return 0x21
	case "PageDown":
		return 0x22
	case "Control":
		return 0x11
	case "Shift":
		return 0x10
	case "Alt":
		return 0x12
	case "Meta":
		return 0x5B
	}
	if len(key) == 1 {
		c := strings.ToUpper(key)[0]
		if (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			return uint16(c)
		}
	}
	return 0
}

func InjectMouse(op string, nx, ny float64, button string, deltaY float64, width, height int) {
	if nx < 0 {
		nx = 0
	} else if nx > 1 {
		nx = 1
	}
	if ny < 0 {
		ny = 0
	} else if ny > 1 {
		ny = 1
	}
	x := uintptr(int(nx * float64(max(1, width-1))))
	y := uintptr(int(ny * float64(max(1, height-1))))
	_, _, _ = procSetCursorPos.Call(x, y)

	downFlag, upFlag := uint32(mouseLeftDown), uint32(mouseLeftUp)
	switch button {
	case "right":
		downFlag, upFlag = mouseRightDown, mouseRightUp
	case "middle":
		downFlag, upFlag = mouseMiddleDown, mouseMiddleUp
	}

	switch op {
	case "move":
		_, _, _ = procMouseEvent.Call(mouseMove, 0, 0, 0, 0)
	case "down":
		_, _, _ = procMouseEvent.Call(uintptr(downFlag), 0, 0, 0, 0)
	case "up":
		_, _, _ = procMouseEvent.Call(uintptr(upFlag), 0, 0, 0, 0)
	case "click":
		_, _, _ = procMouseEvent.Call(uintptr(downFlag), 0, 0, 0, 0)
		_, _, _ = procMouseEvent.Call(uintptr(upFlag), 0, 0, 0, 0)
	case "dblclick":
		for i := 0; i < 2; i++ {
			_, _, _ = procMouseEvent.Call(uintptr(downFlag), 0, 0, 0, 0)
			_, _, _ = procMouseEvent.Call(uintptr(upFlag), 0, 0, 0, 0)
		}
	case "wheel":
		d := int32(-120)
		if deltaY < 0 {
			d = 120
		}
		_, _, _ = procMouseEvent.Call(mouseWheel, 0, 0, uintptr(uint32(d)), 0)
	}
}

func InjectKey(op, key, text string) {
	switch op {
	case "text":
		if text != "" {
			sendUnicode(text)
		}
	case "press":
		if vk := mapWinVK(key); vk != 0 {
			sendVK(vk, false)
			sendVK(vk, true)
		} else if len([]rune(key)) == 1 {
			sendUnicode(key)
		}
	case "down":
		if vk := mapWinVK(key); vk != 0 {
			sendVK(vk, false)
		} else if len([]rune(key)) == 1 {
			sendUnicode(key)
		}
	case "up":
		if vk := mapWinVK(key); vk != 0 {
			sendVK(vk, true)
		}
	}
}

func combo(vks ...uint16) {
	for _, vk := range vks {
		sendVK(vk, false)
	}
	for i := len(vks) - 1; i >= 0; i-- {
		sendVK(vks[i], true)
	}
}

func InjectAction(action string) {
	switch action {
	case "ctrl_alt_del":
		combo(0x11, 0x12, 0x2E)
	case "win_d", "show_desktop":
		combo(0x5B, 0x44)
	case "win_r":
		combo(0x5B, 0x52)
	case "alt_tab":
		combo(0x12, 0x09)
	case "task_mgr":
		combo(0x11, 0x10, 0x1B)
	case "lock_screen":
		_, _, _ = procLockWorkStn.Call()
	case "ctrl_c":
		combo(0x11, 0x43)
	case "ctrl_v":
		combo(0x11, 0x56)
	}
}

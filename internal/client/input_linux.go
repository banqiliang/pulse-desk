//go:build linux

package client

import (
	"os/exec"
	"strconv"
)

func hasTool(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func mapXdoBtn(button string) string {
	switch button {
	case "right":
		return "3"
	case "middle":
		return "2"
	default:
		return "1"
	}
}

func mapXdoKey(key string) string {
	switch key {
	case "Enter":
		return "Return"
	case "Escape":
		return "Escape"
	case "Backspace":
		return "BackSpace"
	case "Delete":
		return "Delete"
	case "Tab":
		return "Tab"
	case " ":
		return "space"
	case "ArrowUp":
		return "Up"
	case "ArrowDown":
		return "Down"
	case "ArrowLeft":
		return "Left"
	case "ArrowRight":
		return "Right"
	case "Home":
		return "Home"
	case "End":
		return "End"
	case "PageUp":
		return "Prior"
	case "PageDown":
		return "Next"
	case "Control":
		return "Control_L"
	case "Shift":
		return "Shift_L"
	case "Alt":
		return "Alt_L"
	case "Meta":
		return "Super_L"
	}
	return key
}

func InjectMouse(op string, nx, ny float64, button string, deltaY float64, width, height int) {
	if !hasTool("xdotool") {
		return
	}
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
	x := strconv.Itoa(int(nx * float64(max(1, width-1))))
	y := strconv.Itoa(int(ny * float64(max(1, height-1))))
	btn := mapXdoBtn(button)

	switch op {
	case "move":
		_ = exec.Command("xdotool", "mousemove", x, y).Run()
	case "down":
		_ = exec.Command("xdotool", "mousemove", x, y, "mousedown", btn).Run()
	case "up":
		_ = exec.Command("xdotool", "mousemove", x, y, "mouseup", btn).Run()
	case "click":
		_ = exec.Command("xdotool", "mousemove", x, y, "click", btn).Run()
	case "dblclick":
		_ = exec.Command("xdotool", "mousemove", x, y, "click", "--repeat", "2", btn).Run()
	case "wheel":
		wb := "5"
		if deltaY < 0 {
			wb = "4"
		}
		_ = exec.Command("xdotool", "mousemove", x, y, "click", wb).Run()
	}
}

func isSimpleAlnumKey(k string) bool {
	if len(k) != 1 {
		return false
	}
	c := k[0]
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func InjectKey(op, key, text string) {
	if !hasTool("xdotool") {
		if op == "text" && text != "" && hasTool("wtype") {
			_ = exec.Command("wtype", text).Run()
		}
		return
	}
	switch op {
	case "text":
		if text != "" {
			_ = exec.Command("xdotool", "type", "--delay", "0", "--", text).Run()
		}
	case "press":
		if key != "" {
			mapped := mapXdoKey(key)
			if mapped == key && len([]rune(key)) == 1 && !isSimpleAlnumKey(key) {
				_ = exec.Command("xdotool", "type", "--delay", "0", "--", key).Run()
			} else {
				_ = exec.Command("xdotool", "key", mapped).Run()
			}
		}
	case "down":
		if key != "" {
			mapped := mapXdoKey(key)
			if mapped == key && len([]rune(key)) == 1 && !isSimpleAlnumKey(key) {
				_ = exec.Command("xdotool", "type", "--delay", "0", "--", key).Run()
			} else {
				_ = exec.Command("xdotool", "keydown", mapped).Run()
			}
		}
	case "up":
		if key != "" {
			mapped := mapXdoKey(key)
			if mapped != key || isSimpleAlnumKey(key) {
				_ = exec.Command("xdotool", "keyup", mapped).Run()
			}
		}
	}
}

func InjectAction(action string) {
	if !hasTool("xdotool") {
		return
	}
	switch action {
	case "ctrl_alt_del":
		_ = exec.Command("xdotool", "key", "ctrl+alt+Delete").Run()
	case "win_d", "show_desktop":
		_ = exec.Command("xdotool", "key", "super+d").Run()
	case "win_r":
		_ = exec.Command("xdotool", "key", "alt+F2").Run()
	case "alt_tab":
		_ = exec.Command("xdotool", "key", "alt+Tab").Run()
	case "task_mgr":
		_ = exec.Command("xdotool", "key", "ctrl+shift+Escape").Run()
	case "lock_screen":
		_ = exec.Command("xdotool", "key", "super+l").Run()
	case "ctrl_c":
		_ = exec.Command("xdotool", "key", "ctrl+c").Run()
	case "ctrl_v":
		_ = exec.Command("xdotool", "key", "ctrl+v").Run()
	}
}

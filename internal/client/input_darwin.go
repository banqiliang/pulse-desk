//go:build darwin

package client

import (
	"fmt"
	"os"
	"os/exec"
)

func runJXA(script string, extraEnv ...string) {
	cmd := exec.Command("/usr/bin/osascript", "-l", "JavaScript", "-e", script)
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	_ = cmd.Run()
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
	x := int(nx * float64(max(1, width-1)))
	y := int(ny * float64(max(1, height-1)))

	evMove := 5 // kCGEventMouseMoved
	evDown, evUp, cgBtn := 1, 2, 0
	if button == "right" {
		evDown, evUp, cgBtn = 3, 4, 1
	} else if button == "middle" {
		evDown, evUp, cgBtn = 25, 26, 2
	}

	var script string
	switch op {
	case "move":
		script = fmt.Sprintf(`ObjC.import('CoreGraphics'); var e = $.CGEventCreateMouseEvent(null, %d, {x:%d, y:%d}, %d); $.CGEventPost(0, e);`, evMove, x, y, cgBtn)
	case "down":
		script = fmt.Sprintf(`ObjC.import('CoreGraphics'); var e = $.CGEventCreateMouseEvent(null, %d, {x:%d, y:%d}, %d); $.CGEventPost(0, e);`, evDown, x, y, cgBtn)
	case "up":
		script = fmt.Sprintf(`ObjC.import('CoreGraphics'); var e = $.CGEventCreateMouseEvent(null, %d, {x:%d, y:%d}, %d); $.CGEventPost(0, e);`, evUp, x, y, cgBtn)
	case "click":
		script = fmt.Sprintf(`ObjC.import('CoreGraphics'); var p={x:%d,y:%d}; $.CGEventPost(0, $.CGEventCreateMouseEvent(null,%d,p,%d)); $.CGEventPost(0, $.CGEventCreateMouseEvent(null,%d,p,%d));`, x, y, evDown, cgBtn, evUp, cgBtn)
	case "dblclick":
		script = fmt.Sprintf(`ObjC.import('CoreGraphics'); var p={x:%d,y:%d}; var d1=$.CGEventCreateMouseEvent(null,%d,p,%d); var u1=$.CGEventCreateMouseEvent(null,%d,p,%d); $.CGEventPost(0,d1); $.CGEventPost(0,u1); var d2=$.CGEventCreateMouseEvent(null,%d,p,%d); $.CGEventSetIntegerValueField(d2,1,2); var u2=$.CGEventCreateMouseEvent(null,%d,p,%d); $.CGEventSetIntegerValueField(u2,1,2); $.CGEventPost(0,d2); $.CGEventPost(0,u2);`, x, y, evDown, cgBtn, evUp, cgBtn, evDown, cgBtn, evUp, cgBtn)
	case "wheel":
		dy := -3
		if deltaY < 0 {
			dy = 3
		}
		script = fmt.Sprintf(`ObjC.import('CoreGraphics'); var e = $.CGEventCreateScrollWheelEvent(null, 0, 1, %d); $.CGEventPost(0, e);`, dy)
	default:
		return
	}
	runJXA(script)
}

func InjectKey(op, key, text string) {
	if op == "text" && text != "" {
		// Pass text exclusively via environment variable to prevent script injection
		runJXA(`ObjC.import('stdlib'); var t = $.getenv('WEBPULSE_TEXT'); Application('System Events').keystroke(t);`, "WEBPULSE_TEXT="+text)
		return
	}
	if (op != "press" && op != "down") || key == "" {
		return
	}
	code := -1
	switch key {
	case "Enter":
		code = 36
	case "Escape":
		code = 53
	case "Backspace":
		code = 51
	case "Tab":
		code = 48
	case " ":
		code = 49
	case "ArrowLeft":
		code = 123
	case "ArrowRight":
		code = 124
	case "ArrowDown":
		code = 125
	case "ArrowUp":
		code = 126
	}
	if code >= 0 {
		runJXA(fmt.Sprintf(`Application('System Events').keyCode(%d);`, code))
	} else if len([]rune(key)) == 1 {
		runJXA(`ObjC.import('stdlib'); var t = $.getenv('WEBPULSE_TEXT'); Application('System Events').keystroke(t);`, "WEBPULSE_TEXT="+key)
	}
}

func InjectAction(action string) {
	switch action {
	case "ctrl_c":
		runJXA(`Application('System Events').keystroke('c', {using: 'command down'});`)
	case "ctrl_v":
		runJXA(`Application('System Events').keystroke('v', {using: 'command down'});`)
	case "win_d", "show_desktop":
		runJXA(`Application('System Events').keyCode(103);`)
	case "alt_tab":
		runJXA(`Application('System Events').keyCode(48, {using: 'command down'});`)
	case "lock_screen":
		runJXA(`Application('System Events').keystroke('q', {using: ['control down', 'command down']});`)
	}
}

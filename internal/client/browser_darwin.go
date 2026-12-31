//go:build darwin

package client

import (
	"os"
	"os/exec"
)

func OpenAppWindow(targetURL string) {
	candidates := []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
	}
	for _, bin := range candidates {
		if _, err := os.Stat(bin); err == nil {
			cmd := exec.Command(bin, "--app="+targetURL, "--window-size=1140,780")
			if cmd.Start() == nil {
				return
			}
		}
	}
	_ = exec.Command("/usr/bin/open", targetURL).Start()
}

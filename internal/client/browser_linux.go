//go:build linux

package client

import "os/exec"

func OpenAppWindow(targetURL string) {
	for _, bin := range []string{"google-chrome", "chromium", "chromium-browser", "brave-browser", "microsoft-edge"} {
		if path, err := exec.LookPath(bin); err == nil {
			cmd := exec.Command(path, "--app="+targetURL, "--class=pulsedesk", "--window-size=1140,780")
			if cmd.Start() == nil {
				return
			}
		}
	}
	if path, err := exec.LookPath("xdg-open"); err == nil {
		_ = exec.Command(path, targetURL).Start()
	}
}

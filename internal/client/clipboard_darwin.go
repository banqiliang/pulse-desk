//go:build darwin

package client

import (
	"os/exec"
	"strings"
)

func WriteClipboard(text string) error {
	cmd := exec.Command("/usr/bin/pbcopy")
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}

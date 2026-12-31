//go:build darwin

package client

import (
	"bytes"
	"fmt"
	"image"
	_ "image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

type ScreenCapturer struct {
	mu     sync.Mutex
	width  int
	height int
}

func NewScreenCapturer() *ScreenCapturer {
	sc := &ScreenCapturer{width: 1280, height: 720}
	_, _, _, _ = sc.CaptureJPEG(40)
	return sc
}

func (sc *ScreenCapturer) Mode() string { return "darwin-screencapture" }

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
	tmp := filepath.Join(os.TempDir(), fmt.Sprintf("wp-mac-%d.jpg", time.Now().UnixNano()))
	defer os.Remove(tmp)

	cmd := exec.Command("/usr/sbin/screencapture", "-x", "-t", "jpg", tmp)
	if err := cmd.Run(); err != nil {
		return nil, 0, 0, err
	}
	raw, err := os.ReadFile(tmp)
	if err != nil {
		return nil, 0, 0, err
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err == nil && cfg.Width > 0 && cfg.Height > 0 {
		sc.mu.Lock()
		sc.width = cfg.Width
		sc.height = cfg.Height
		sc.mu.Unlock()
	}
	return raw, sc.Width(), sc.Height(), nil
}

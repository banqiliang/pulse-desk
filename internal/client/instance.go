package client

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type runningInstanceInfo struct {
	PID     int    `json:"pid"`
	Addr    string `json:"addr"`
	Token   string `json:"token"`
	Version string `json:"version"`
}

func instanceFilePath() string {
	dir := defaultConfigDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "instance.json")
}

// ClaimSingleInstance gracefully stops any previous background PulseDesk process
// under the current user account so port 21118 and the 9-digit device ID are never contested.
func ClaimSingleInstance(ephemeral bool) {
	if ephemeral {
		return
	}
	p := instanceFilePath()
	if p != "" {
		if raw, err := os.ReadFile(p); err == nil {
			var info runningInstanceInfo
			if json.Unmarshal(raw, &info) == nil && info.PID != os.Getpid() && info.Addr != "" && info.Token != "" {
				req, rerr := http.NewRequest(http.MethodPost, "http://"+info.Addr+"/local/exit", strings.NewReader("{}"))
				if rerr == nil {
					req.Header.Set("X-Local-Token", info.Token)
					req.Header.Set("Content-Type", "application/json")
					hc := &http.Client{Timeout: 600 * time.Millisecond}
					if resp, derr := hc.Do(req); derr == nil {
						_ = resp.Body.Close()
						time.Sleep(220 * time.Millisecond)
					}
				}
			}
		}
	}
	terminateStalePlatformProcesses()
}

func SaveRunningInstance(ephemeral bool, addr, token, version string) {
	if ephemeral || addr == "" || token == "" {
		return
	}
	p := instanceFilePath()
	if p == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	raw, err := json.MarshalIndent(runningInstanceInfo{
		PID:     os.Getpid(),
		Addr:    addr,
		Token:   token,
		Version: version,
	}, "", "  ")
	if err != nil {
		return
	}
	tmp := p + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, p)
	}
}

func ClearRunningInstance(ephemeral bool) {
	if ephemeral {
		return
	}
	p := instanceFilePath()
	if p == "" {
		return
	}
	if raw, err := os.ReadFile(p); err == nil {
		var info runningInstanceInfo
		if json.Unmarshal(raw, &info) == nil && info.PID != 0 && info.PID != os.Getpid() {
			return
		}
	}
	_ = os.Remove(p)
}

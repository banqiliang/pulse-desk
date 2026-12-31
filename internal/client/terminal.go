package client

import (
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"

	"pulsedesk/internal/protocol"
)

type termSession struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
}

type TerminalManager struct {
	mu          sync.Mutex
	terms       map[string]*termSession
	allowGetter func() bool
	sendFn      func(protocol.SessionEnvelope)
}

func NewTerminalManager(allowGetter func() bool, sendFn func(protocol.SessionEnvelope)) *TerminalManager {
	return &TerminalManager{
		terms:       make(map[string]*termSession),
		allowGetter: allowGetter,
		sendFn:      sendFn,
	}
}

func scrubbedEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		k := strings.ToUpper(kv[:eq])
		if strings.HasPrefix(k, "AWS_") ||
			strings.HasPrefix(k, "GOOGLE_") ||
			strings.HasPrefix(k, "GCP_") ||
			strings.HasPrefix(k, "FIREBASE_") ||
			k == "GH_TOKEN" ||
			k == "GITHUB_TOKEN" ||
			k == "NPM_TOKEN" ||
			strings.Contains(k, "SECRET") ||
			strings.Contains(k, "TOKEN") ||
			strings.Contains(k, "PASSWORD") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func (tm *TerminalManager) SetSender(sendFn func(protocol.SessionEnvelope)) {
	tm.mu.Lock()
	tm.sendFn = sendFn
	tm.mu.Unlock()
}

func (tm *TerminalManager) emit(termID, data string) {
	tm.mu.Lock()
	fn := tm.sendFn
	tm.mu.Unlock()
	if fn != nil {
		fn(protocol.SessionEnvelope{
			Type: "term.data",
			Payload: map[string]any{
				"termId": termID,
				"data":   data,
			},
		})
	}
}

func (tm *TerminalManager) HandleMessage(msg protocol.SessionEnvelope) {
	termID := protocol.PayloadString(msg.Payload, "termId")
	if termID == "" {
		termID = "default"
	}

	switch msg.Type {
	case "term.open":
		if !tm.allowGetter() {
			tm.emit(termID, "[安全限制] 被控端未开启远程终端权限。\r\n请在 PulseDesk 客户端开启「允许远程终端」，或使用 --allow-terminal 启动。\r\n")
			return
		}
		tm.open(termID)

	case "term.input":
		if !tm.allowGetter() {
			return
		}
		data := protocol.PayloadString(msg.Payload, "data")
		if data == "" {
			return
		}
		tm.mu.Lock()
		ts := tm.terms[termID]
		tm.mu.Unlock()
		if ts == nil {
			tm.open(termID)
			tm.mu.Lock()
			ts = tm.terms[termID]
			tm.mu.Unlock()
		}
		if ts != nil {
			_, _ = io.WriteString(ts.stdin, data)
		}

	case "term.close":
		tm.closeOne(termID)
	}
}

func (tm *TerminalManager) open(termID string) {
	tm.mu.Lock()
	if _, exists := tm.terms[termID]; exists {
		tm.mu.Unlock()
		return
	}
	tm.mu.Unlock()

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("powershell.exe", "-NoLogo", "-NoProfile", "-Command", "-")
	} else {
		shell := "/bin/sh"
		if _, err := os.Stat("/bin/bash"); err == nil {
			shell = "/bin/bash"
		}
		cmd = exec.Command(shell)
	}
	cmd.Env = scrubbedEnv()
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cmd.Dir = home
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		tm.emit(termID, "启动终端失败: "+err.Error()+"\r\n")
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		tm.emit(termID, "启动终端输出失败: "+err.Error()+"\r\n")
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		tm.emit(termID, "启动终端错误输出失败: "+err.Error()+"\r\n")
		return
	}

	if err := cmd.Start(); err != nil {
		tm.emit(termID, "启动 Shell 失败: "+err.Error()+"\r\n")
		return
	}

	tm.mu.Lock()
	tm.terms[termID] = &termSession{cmd: cmd, stdin: stdin}
	tm.mu.Unlock()

	tm.emit(termID, "PulseDesk E2EE 远程终端已就绪 (环境变量已脱敏)\r\n")

	pipeOut := func(r io.Reader) {
		buf := make([]byte, 4096)
		for {
			n, rerr := r.Read(buf)
			if n > 0 {
				tm.emit(termID, string(buf[:n]))
			}
			if rerr != nil {
				break
			}
		}
	}
	go pipeOut(stdout)
	go pipeOut(stderr)
	go func() {
		_ = cmd.Wait()
		tm.mu.Lock()
		delete(tm.terms, termID)
		tm.mu.Unlock()
		tm.emit(termID, "\r\n[终端会话已退出]\r\n")
	}()
}

func (tm *TerminalManager) closeOne(termID string) {
	tm.mu.Lock()
	ts := tm.terms[termID]
	delete(tm.terms, termID)
	tm.mu.Unlock()
	if ts != nil {
		_ = ts.stdin.Close()
		if ts.cmd.Process != nil {
			_ = ts.cmd.Process.Kill()
		}
	}
}

func (tm *TerminalManager) CloseAll() {
	tm.mu.Lock()
	keys := make([]string, 0, len(tm.terms))
	for k := range tm.terms {
		keys = append(keys, k)
	}
	tm.mu.Unlock()
	for _, k := range keys {
		tm.closeOne(k)
	}
}

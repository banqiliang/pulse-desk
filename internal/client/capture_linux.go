//go:build linux

package client

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ScreenCapturer struct {
	mu      sync.Mutex
	mode    string
	width   int
	height  int
	x11Conn net.Conn
	x11Root uint32
	x11Seq  uint16
}

func NewScreenCapturer() *ScreenCapturer {
	sc := &ScreenCapturer{mode: "none", width: 1280, height: 720}
	if sc.tryInitX11() {
		return sc
	}
	for _, bin := range []string{"grim", "scrot", "import", "ffmpeg"} {
		if _, err := exec.LookPath(bin); err == nil {
			sc.mode = bin
			return sc
		}
	}
	return sc
}

func (sc *ScreenCapturer) Mode() string {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.mode
}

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

func (sc *ScreenCapturer) Close() {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.x11Conn != nil {
		_ = sc.x11Conn.Close()
		sc.x11Conn = nil
	}
}

func parseDisplay(raw string) (host string, displayNum string, ok bool) {
	if raw == "" {
		return "", "", false
	}
	colon := strings.LastIndexByte(raw, ':')
	if colon < 0 {
		return "", "", false
	}
	host = raw[:colon]
	rest := raw[colon+1:]
	if dot := strings.IndexByte(rest, '.'); dot >= 0 {
		rest = rest[:dot]
	}
	if rest == "" {
		return "", "", false
	}
	if _, err := strconv.Atoi(rest); err != nil {
		return "", "", false
	}
	return host, rest, true
}

func readXAuthorityCookie(displayNum string) (name, data []byte) {
	authPath := os.Getenv("XAUTHORITY")
	if authPath == "" {
		if home, err := os.UserHomeDir(); err == nil {
			authPath = filepath.Join(home, ".Xauthority")
		}
	}
	if authPath == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(authPath)
	if err != nil {
		return nil, nil
	}
	pos := 0
	readCounted := func() ([]byte, bool) {
		if pos+2 > len(raw) {
			return nil, false
		}
		n := int(binary.BigEndian.Uint16(raw[pos : pos+2]))
		pos += 2
		if pos+n > len(raw) {
			return nil, false
		}
		out := raw[pos : pos+n]
		pos += n
		return out, true
	}
	for pos+2 <= len(raw) {
		pos += 2 // family
		_, ok1 := readCounted()
		num, ok2 := readCounted()
		nm, ok3 := readCounted()
		dt, ok4 := readCounted()
		if !ok1 || !ok2 || !ok3 || !ok4 {
			break
		}
		if (len(num) == 0 || string(num) == displayNum) && string(nm) == "MIT-MAGIC-COOKIE-1" {
			return nm, dt
		}
	}
	return nil, nil
}

func pad4(n int) int {
	return (4 - (n % 4)) % 4
}

func (sc *ScreenCapturer) tryInitX11() bool {
	host, dispNum, ok := parseDisplay(os.Getenv("DISPLAY"))
	if !ok {
		return false
	}
	var conn net.Conn
	var err error
	if host == "" || host == "unix" {
		sockPath := "/tmp/.X11-unix/X" + dispNum
		conn, err = net.DialTimeout("unix", sockPath, 2*time.Second)
	} else {
		n, _ := strconv.Atoi(dispNum)
		conn, err = net.DialTimeout("tcp", fmt.Sprintf("%s:%d", host, 6000+n), 2*time.Second)
	}
	if err != nil {
		return false
	}

	authName, authData := readXAuthorityCookie(dispNum)
	req := make([]byte, 12+len(authName)+pad4(len(authName))+len(authData)+pad4(len(authData)))
	req[0] = 'l' // little-endian
	req[1] = 0
	binary.LittleEndian.PutUint16(req[2:4], 11)
	binary.LittleEndian.PutUint16(req[4:6], 0)
	binary.LittleEndian.PutUint16(req[6:8], uint16(len(authName)))
	binary.LittleEndian.PutUint16(req[8:10], uint16(len(authData)))
	off := 12
	copy(req[off:], authName)
	off += len(authName) + pad4(len(authName))
	copy(req[off:], authData)

	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write(req); err != nil {
		_ = conn.Close()
		return false
	}

	var hdr [8]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil || hdr[0] != 1 {
		_ = conn.Close()
		return false
	}
	addWords := int(binary.LittleEndian.Uint16(hdr[6:8]))
	body := make([]byte, addWords*4)
	if _, err := io.ReadFull(conn, body); err != nil || len(body) < 32 {
		_ = conn.Close()
		return false
	}
	_ = conn.SetDeadline(time.Time{})

	vendorLen := int(binary.LittleEndian.Uint16(body[16:18]))
	numRoots := int(body[20])
	numFormats := int(body[21])
	if numRoots < 1 {
		_ = conn.Close()
		return false
	}
	screenOff := 32 + vendorLen + pad4(vendorLen) + numFormats*8
	if screenOff+24 > len(body) {
		_ = conn.Close()
		return false
	}
	rootWin := binary.LittleEndian.Uint32(body[screenOff : screenOff+4])
	w := int(binary.LittleEndian.Uint16(body[screenOff+20 : screenOff+22]))
	h := int(binary.LittleEndian.Uint16(body[screenOff+22 : screenOff+24]))
	if w < 1 || h < 1 || w > 4096 || h > 4096 {
		_ = conn.Close()
		return false
	}

	sc.x11Conn = conn
	sc.x11Root = rootWin
	sc.width = w
	sc.height = h
	sc.mode = "x11-native"
	return true
}

func (sc *ScreenCapturer) captureX11(quality int) ([]byte, int, int, error) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.x11Conn == nil {
		return nil, 0, 0, errors.New("x11 not initialized")
	}

	w, h := sc.width, sc.height
	var req [20]byte
	req[0] = 73 // GetImage
	req[1] = 2  // ZPixmap
	binary.LittleEndian.PutUint16(req[2:4], 5)
	binary.LittleEndian.PutUint32(req[4:8], sc.x11Root)
	binary.LittleEndian.PutUint16(req[8:10], 0)
	binary.LittleEndian.PutUint16(req[10:12], 0)
	binary.LittleEndian.PutUint16(req[12:14], uint16(w))
	binary.LittleEndian.PutUint16(req[14:16], uint16(h))
	binary.LittleEndian.PutUint32(req[16:20], 0xffffffff)

	_ = sc.x11Conn.SetDeadline(time.Now().Add(4 * time.Second))
	if _, err := sc.x11Conn.Write(req[:]); err != nil {
		return nil, 0, 0, err
	}

	var reply [32]byte
	for {
		if _, err := io.ReadFull(sc.x11Conn, reply[:]); err != nil {
			return nil, 0, 0, err
		}
		if reply[0] == 1 {
			break // Reply
		}
		if reply[0] == 0 {
			return nil, 0, 0, fmt.Errorf("x11 GetImage error code %d", reply[1])
		}
		// Skip async events (always 32 bytes)
	}

	extraWords := int(binary.LittleEndian.Uint32(reply[4:8]))
	pixBytes := make([]byte, extraWords*4)
	if _, err := io.ReadFull(sc.x11Conn, pixBytes); err != nil {
		return nil, 0, 0, err
	}
	_ = sc.x11Conn.SetDeadline(time.Time{})

	need := w * h * 4
	if len(pixBytes) < need {
		return nil, 0, 0, errors.New("x11 short pixel buffer")
	}

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	dst := img.Pix
	for i := 0; i < need; i += 4 {
		dst[i] = pixBytes[i+2]   // R
		dst[i+1] = pixBytes[i+1] // G
		dst[i+2] = pixBytes[i]   // B
		dst[i+3] = 255           // A
	}

	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, 0, 0, err
	}
	return out.Bytes(), w, h, nil
}

func (sc *ScreenCapturer) CaptureJPEG(quality int) ([]byte, int, int, error) {
	if sc.Mode() == "x11-native" {
		if data, w, h, err := sc.captureX11(quality); err == nil {
			return data, w, h, nil
		}
	}
	tmp := filepath.Join(os.TempDir(), fmt.Sprintf("wp-cap-%d.jpg", time.Now().UnixNano()))
	defer os.Remove(tmp)

	var cmd *exec.Cmd
	switch sc.Mode() {
	case "grim":
		cmd = exec.Command("grim", "-t", "jpeg", "-q", strconv.Itoa(quality), tmp)
	case "scrot":
		cmd = exec.Command("scrot", "-o", "-q", strconv.Itoa(quality), tmp)
	case "import":
		cmd = exec.Command("import", "-window", "root", "-quality", strconv.Itoa(quality), tmp)
	case "ffmpeg":
		disp := os.Getenv("DISPLAY")
		if disp == "" {
			disp = ":0.0"
		}
		cmd = exec.Command("ffmpeg", "-loglevel", "quiet", "-f", "x11grab", "-i", disp, "-frames:v", "1", "-q:v", "5", "-y", tmp)
	default:
		return nil, 0, 0, errors.New("no screen capture backend available")
	}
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

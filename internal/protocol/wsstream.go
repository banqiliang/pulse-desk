package protocol

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	wsStreamGUID       = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	wsMaxIncomingFrame = 16 * 1024 * 1024
	wsWriteChunkBytes  = 64 * 1024
)

type customRemoteAddr struct {
	network string
	str     string
}

func (a customRemoteAddr) Network() string { return a.network }
func (a customRemoteAddr) String() string  { return a.str }

// wsStreamConn adapts an RFC 6455 WebSocket connection into a bidirectional byte-stream net.Conn.
type wsStreamConn struct {
	conn       net.Conn
	br         *bufio.Reader
	isClient   bool
	remoteAddr net.Addr

	readMu  sync.Mutex
	readBuf []byte
	fragBuf []byte

	writeMu sync.Mutex
	closed  bool
}

func computeWSAccept(key string) string {
	h := sha1.New()
	_, _ = io.WriteString(h, key+wsStreamGUID)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// IsWebSocketEndpoint reports whether raw specifies an HTTP/WebSocket URL (ws://, wss://, http://, https://).
func IsWebSocketEndpoint(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(s, "ws://") ||
		strings.HasPrefix(s, "wss://") ||
		strings.HasPrefix(s, "http://") ||
		strings.HasPrefix(s, "https://")
}

// ResolveWSEndpoint normalizes an HTTP(S)/WS(S) address and applies defaultPath when the URL has no path.
func ResolveWSEndpoint(rawAddr, defaultPath string) (string, error) {
	s := strings.TrimSpace(rawAddr)
	if s == "" {
		return "", errors.New("empty websocket endpoint")
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", err
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "wss":
		u.Scheme = "wss"
	case "http", "ws":
		u.Scheme = "ws"
	default:
		return "", fmt.Errorf("unsupported websocket scheme: %s", u.Scheme)
	}
	if u.Host == "" {
		return "", errors.New("missing websocket host")
	}
	if u.Path == "" || u.Path == "/" {
		if !strings.HasPrefix(defaultPath, "/") {
			defaultPath = "/" + defaultPath
		}
		u.Path = defaultPath
	}
	return u.String(), nil
}

// ResolveHTTPEndpoint normalizes a WS(S)/HTTP(S) address to an HTTP(S) URL with targetPath.
func ResolveHTTPEndpoint(rawAddr, targetPath string) (string, error) {
	s := strings.TrimSpace(rawAddr)
	if s == "" {
		return "", errors.New("empty http endpoint")
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", err
	}
	switch strings.ToLower(u.Scheme) {
	case "wss", "https":
		u.Scheme = "https"
	case "ws", "http":
		u.Scheme = "http"
	default:
		return "", fmt.Errorf("unsupported http scheme: %s", u.Scheme)
	}
	if u.Host == "" {
		return "", errors.New("missing http host")
	}
	if targetPath != "" {
		if !strings.HasPrefix(targetPath, "/") {
			targetPath = "/" + targetPath
		}
		u.Path = targetPath
		u.RawQuery = ""
	}
	return u.String(), nil
}

// UpgradeWebSocketStream upgrades an incoming HTTP request to a server-side RFC 6455 net.Conn.
func UpgradeWebSocketStream(w http.ResponseWriter, r *http.Request, overrideRemoteAddr string) (net.Conn, error) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.Error(w, "websocket upgrade required", http.StatusUpgradeRequired)
		return nil, errors.New("missing Upgrade: websocket")
	}
	if !strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") {
		http.Error(w, "websocket upgrade required", http.StatusUpgradeRequired)
		return nil, errors.New("missing Connection: Upgrade")
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		http.Error(w, "missing Sec-WebSocket-Key", http.StatusBadRequest)
		return nil, errors.New("missing Sec-WebSocket-Key")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "websocket hijacking unsupported", http.StatusInternalServerError)
		return nil, errors.New("response writer does not support hijacking")
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	accept := computeWSAccept(key)
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := brw.WriteString(resp); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := brw.Flush(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetWriteDeadline(time.Time{})

	rAddr := conn.RemoteAddr()
	if overrideRemoteAddr != "" {
		rAddr = customRemoteAddr{network: "tcp", str: overrideRemoteAddr}
	}
	return &wsStreamConn{
		conn:       conn,
		br:         brw.Reader,
		isClient:   false,
		remoteAddr: rAddr,
	}, nil
}

// DialWebSocketStream dials a ws:// or wss:// URL and returns a stream-oriented net.Conn.
func DialWebSocketStream(rawURL string, timeout time.Duration) (net.Conn, error) {
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	wsURL, err := ResolveWSEndpoint(rawURL, "/")
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(wsURL)
	if err != nil {
		return nil, err
	}
	useTLS := u.Scheme == "wss"
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		if useTLS {
			port = "443"
		} else {
			port = "80"
		}
	}
	dialAddr := net.JoinHostPort(host, port)
	dialer := &net.Dialer{Timeout: timeout}

	var rawConn net.Conn
	if useTLS {
		rawConn, err = tls.DialWithDialer(dialer, "tcp", dialAddr, &tls.Config{
			ServerName: host,
			MinVersion: tls.VersionTLS12,
		})
	} else {
		rawConn, err = dialer.Dial("tcp", dialAddr)
	}
	if err != nil {
		return nil, err
	}

	_ = rawConn.SetDeadline(time.Now().Add(timeout))
	keyBytes := RandomBytes(16)
	secKey := base64.StdEncoding.EncodeToString(keyBytes)
	reqURI := u.RequestURI()
	if reqURI == "" {
		reqURI = "/"
	}
	reqStr := fmt.Sprintf(
		"GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\nUser-Agent: PulseDesk/1.1\r\n\r\n",
		reqURI, u.Host, secKey,
	)
	if _, err := io.WriteString(rawConn, reqStr); err != nil {
		_ = rawConn.Close()
		return nil, err
	}

	br := bufio.NewReaderSize(rawConn, 32*1024)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("websocket handshake read failed: %w", err)
	}
	if resp.Body != nil {
		_ = resp.Body.Close()
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = rawConn.Close()
		return nil, fmt.Errorf("websocket upgrade rejected: HTTP %d", resp.StatusCode)
	}
	gotAccept := strings.TrimSpace(resp.Header.Get("Sec-WebSocket-Accept"))
	wantAccept := computeWSAccept(secKey)
	if subtle.ConstantTimeCompare([]byte(gotAccept), []byte(wantAccept)) != 1 {
		_ = rawConn.Close()
		return nil, errors.New("invalid Sec-WebSocket-Accept in handshake")
	}
	_ = rawConn.SetDeadline(time.Time{})

	return &wsStreamConn{
		conn:       rawConn,
		br:         br,
		isClient:   true,
		remoteAddr: rawConn.RemoteAddr(),
	}, nil
}

func (w *wsStreamConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.readMu.Lock()
	defer w.readMu.Unlock()

	for len(w.readBuf) == 0 {
		msg, err := w.readNextDataMessageLocked()
		if err != nil {
			return 0, err
		}
		w.readBuf = msg
	}
	n := copy(p, w.readBuf)
	w.readBuf = w.readBuf[n:]
	return n, nil
}

func (w *wsStreamConn) readNextDataMessageLocked() ([]byte, error) {
	w.fragBuf = w.fragBuf[:0]
	for {
		var hdr [2]byte
		if _, err := io.ReadFull(w.br, hdr[:]); err != nil {
			return nil, err
		}
		fin := hdr[0]&0x80 != 0
		op := hdr[0] & 0x0F
		masked := hdr[1]&0x80 != 0
		if !w.isClient && !masked {
			return nil, errors.New("unmasked client websocket frame")
		}
		length := uint64(hdr[1] & 0x7F)
		switch length {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(w.br, ext[:]); err != nil {
				return nil, err
			}
			length = uint64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(w.br, ext[:]); err != nil {
				return nil, err
			}
			length = binary.BigEndian.Uint64(ext[:])
		}
		if length > wsMaxIncomingFrame || uint64(len(w.fragBuf))+length > wsMaxIncomingFrame {
			return nil, fmt.Errorf("websocket frame exceeds limit: %d", length)
		}
		var maskKey [4]byte
		if masked {
			if _, err := io.ReadFull(w.br, maskKey[:]); err != nil {
				return nil, err
			}
		}
		payload := make([]byte, int(length))
		if length > 0 {
			if _, err := io.ReadFull(w.br, payload); err != nil {
				return nil, err
			}
			if masked {
				for i := range payload {
					payload[i] ^= maskKey[i%4]
				}
			}
		}

		switch op {
		case 0x8: // Close
			return nil, io.EOF
		case 0x9: // Ping -> reply Pong
			_ = w.writeControlFrame(0xA, payload)
			continue
		case 0xA: // Pong
			continue
		case 0x0, 0x1, 0x2:
			w.fragBuf = append(w.fragBuf, payload...)
			if fin {
				out := make([]byte, len(w.fragBuf))
				copy(out, w.fragBuf)
				if cap(w.fragBuf) > 256*1024 {
					w.fragBuf = nil
				} else {
					w.fragBuf = w.fragBuf[:0]
				}
				return out, nil
			}
		default:
			return nil, fmt.Errorf("unsupported websocket opcode: %d", op)
		}
	}
}

func (w *wsStreamConn) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > wsWriteChunkBytes {
			chunk = p[:wsWriteChunkBytes]
		}
		if err := w.writeFrame(0x2, chunk); err != nil {
			return total, err
		}
		total += len(chunk)
		p = p[len(chunk):]
	}
	return total, nil
}

func (w *wsStreamConn) writeControlFrame(opcode byte, payload []byte) error {
	if len(payload) > 125 {
		payload = payload[:125]
	}
	return w.writeFrame(opcode, payload)
}

func (w *wsStreamConn) writeFrame(opcode byte, payload []byte) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	if w.closed {
		return net.ErrClosed
	}

	var hdr [14]byte
	hdr[0] = 0x80 | opcode
	n := len(payload)
	maskBit := byte(0)
	if w.isClient {
		maskBit = 0x80
	}

	hLen := 2
	switch {
	case n <= 125:
		hdr[1] = maskBit | byte(n)
	case n <= 65535:
		hdr[1] = maskBit | 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hLen = 4
	default:
		hdr[1] = maskBit | 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hLen = 10
	}

	if !w.isClient {
		if _, err := w.conn.Write(hdr[:hLen]); err != nil {
			return err
		}
		if n > 0 {
			_, err := w.conn.Write(payload)
			return err
		}
		return nil
	}

	var maskKey [4]byte
	_, _ = rand.Read(maskKey[:])
	copy(hdr[hLen:hLen+4], maskKey[:])
	hLen += 4

	buf := make([]byte, hLen+n)
	copy(buf[:hLen], hdr[:hLen])
	for i := 0; i < n; i++ {
		buf[hLen+i] = payload[i] ^ maskKey[i%4]
	}
	_, err := w.conn.Write(buf)
	return err
}

func (w *wsStreamConn) Close() error {
	w.writeMu.Lock()
	already := w.closed
	if !already {
		w.closed = true
	}
	w.writeMu.Unlock()
	if !already {
		_ = w.conn.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
		if w.isClient {
			var mask [4]byte
			_, _ = rand.Read(mask[:])
			_, _ = w.conn.Write([]byte{0x88, 0x80, mask[0], mask[1], mask[2], mask[3]})
		} else {
			_, _ = w.conn.Write([]byte{0x88, 0x00})
		}
	}
	return w.conn.Close()
}

func (w *wsStreamConn) LocalAddr() net.Addr                { return w.conn.LocalAddr() }
func (w *wsStreamConn) RemoteAddr() net.Addr               { return w.remoteAddr }
func (w *wsStreamConn) SetDeadline(t time.Time) error      { return w.conn.SetDeadline(t) }
func (w *wsStreamConn) SetReadDeadline(t time.Time) error  { return w.conn.SetReadDeadline(t) }
func (w *wsStreamConn) SetWriteDeadline(t time.Time) error { return w.conn.SetWriteDeadline(t) }

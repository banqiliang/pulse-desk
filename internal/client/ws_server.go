package client

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// WSConn is a minimal, zero-dependency RFC 6455 server-side WebSocket connection.
type WSConn struct {
	conn    net.Conn
	br      *bufio.Reader
	writeMu sync.Mutex
	closed  bool
}

func AcceptWebSocket(w http.ResponseWriter, r *http.Request) (*WSConn, error) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return nil, errors.New("missing Upgrade: websocket")
	}
	connHdr := strings.ToLower(r.Header.Get("Connection"))
	if !strings.Contains(connHdr, "upgrade") {
		return nil, errors.New("missing Connection: Upgrade")
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		return nil, errors.New("missing Sec-WebSocket-Key")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, errors.New("response writer does not support hijacking")
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}

	h := sha1.New()
	_, _ = io.WriteString(h, key+wsGUID)
	accept := base64.StdEncoding.EncodeToString(h.Sum(nil))

	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := brw.WriteString(resp); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := brw.Flush(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &WSConn{conn: conn, br: brw.Reader}, nil
}

func (ws *WSConn) WriteMessage(opcode byte, payload []byte) error {
	ws.writeMu.Lock()
	defer ws.writeMu.Unlock()
	if ws.closed {
		return errors.New("websocket closed")
	}
	var hdr [10]byte
	hdr[0] = 0x80 | opcode
	n := len(payload)
	hLen := 2
	switch {
	case n <= 125:
		hdr[1] = byte(n)
	case n <= 65535:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hLen = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hLen = 10
	}
	_ = ws.conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	if _, err := ws.conn.Write(hdr[:hLen]); err != nil {
		return err
	}
	if n > 0 {
		if _, err := ws.conn.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

func (ws *WSConn) WriteText(data []byte) error {
	return ws.WriteMessage(0x1, data)
}

func (ws *WSConn) WriteBinary(data []byte) error {
	return ws.WriteMessage(0x2, data)
}

func (ws *WSConn) Close() error {
	ws.writeMu.Lock()
	if ws.closed {
		ws.writeMu.Unlock()
		return nil
	}
	ws.closed = true
	ws.writeMu.Unlock()
	_ = ws.conn.SetWriteDeadline(time.Now().Add(1 * time.Second))
	_, _ = ws.conn.Write([]byte{0x88, 0x00})
	return ws.conn.Close()
}

// ReadMessage reads one complete (reassembled) client WebSocket message.
// RFC 6455 requires client-to-server frames to be masked.
func (ws *WSConn) ReadMessage(maxBytes int) (byte, []byte, error) {
	var msgOp byte
	var acc []byte

	for {
		var hdr [2]byte
		if _, err := io.ReadFull(ws.br, hdr[:]); err != nil {
			return 0, nil, err
		}
		fin := hdr[0]&0x80 != 0
		op := hdr[0] & 0x0F
		masked := hdr[1]&0x80 != 0
		if !masked {
			return 0, nil, errors.New("unmasked client websocket frame")
		}
		length := uint64(hdr[1] & 0x7F)
		switch length {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(ws.br, ext[:]); err != nil {
				return 0, nil, err
			}
			length = uint64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(ws.br, ext[:]); err != nil {
				return 0, nil, err
			}
			length = binary.BigEndian.Uint64(ext[:])
		}
		if length > uint64(maxBytes) || uint64(len(acc))+length > uint64(maxBytes) {
			return 0, nil, fmt.Errorf("websocket message exceeds maxBytes %d", maxBytes)
		}
		var maskKey [4]byte
		if _, err := io.ReadFull(ws.br, maskKey[:]); err != nil {
			return 0, nil, err
		}
		payload := make([]byte, int(length))
		if length > 0 {
			if _, err := io.ReadFull(ws.br, payload); err != nil {
				return 0, nil, err
			}
			for i := range payload {
				payload[i] ^= maskKey[i%4]
			}
		}

		switch op {
		case 0x8: // close
			return 0x8, nil, io.EOF
		case 0x9: // ping
			_ = ws.WriteMessage(0xA, payload)
			continue
		case 0xA: // pong
			continue
		case 0x0: // continuation
			acc = append(acc, payload...)
		default:
			msgOp = op
			acc = payload
		}
		if fin {
			return msgOp, acc, nil
		}
	}
}

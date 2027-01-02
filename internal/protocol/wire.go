package protocol

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode"
)

const (
	MaxSignalingFrame = 64 * 1024       // 64 KiB cap on hbbs/hbbr signaling frames
	MaxSessionFrame   = 8 * 1024 * 1024 // 8 MiB cap on peer-to-peer session frames
	MaxRelayJoinBytes = 1024            // 1 KiB cap on initial hbbr RelayJoin

	MsgJSON        byte = 0x01
	MsgScreenFrame byte = 0x57 // 'W'
	MsgTunnelData  byte = 0x54 // 'T'

	ScreenMagic        byte = 0x57
	ScreenHeaderBytes       = 16
	ScreenMaxPayload        = 7 * 1024 * 1024
	ScreenMaxDim            = 16384
	FrameTypeJPEG      byte = 0x01
	FrameTypePNG       byte = 0x02
	FlagKeyframe       byte = 1 << 0

	MaxFileBytes       = 50 * 1024 * 1024
	FileChunkBytes     = 32 * 1024
	AccessCodeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
)

var relayUUIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)

func IsValidRelayUUID(s string) bool {
	return relayUUIDRe.MatchString(s)
}

func WriteFrame(w io.Writer, msgType byte, payload []byte) error {
	total := uint64(1) + uint64(len(payload))
	if total > MaxSessionFrame+1 {
		return fmt.Errorf("frame too large: %d", total)
	}
	var hdr [5]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(total))
	hdr[4] = msgType
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

func ReadFrame(r io.Reader, maxSize uint32) (byte, []byte, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return 0, nil, err
	}
	total := binary.BigEndian.Uint32(lenBuf[:])
	if total < 1 || total > maxSize+1 {
		return 0, nil, fmt.Errorf("invalid frame length: %d (max %d)", total, maxSize+1)
	}
	buf := make([]byte, total)
	if _, err := io.ReadFull(r, buf); err != nil {
		return 0, nil, err
	}
	return buf[0], buf[1:], nil
}

func PackScreenFrame(frameType, screenID, flags byte, width, height uint16, seq uint32, payload []byte) []byte {
	if width < 1 {
		width = 1
	} else if width > ScreenMaxDim {
		width = ScreenMaxDim
	}
	if height < 1 {
		height = 1
	} else if height > ScreenMaxDim {
		height = ScreenMaxDim
	}
	out := make([]byte, ScreenHeaderBytes+len(payload))
	out[0] = ScreenMagic
	out[1] = frameType
	out[2] = screenID
	out[3] = flags
	binary.LittleEndian.PutUint16(out[4:6], width)
	binary.LittleEndian.PutUint16(out[6:8], height)
	binary.LittleEndian.PutUint32(out[8:12], seq)
	binary.LittleEndian.PutUint32(out[12:16], uint32(len(payload)))
	copy(out[ScreenHeaderBytes:], payload)
	return out
}

func UnpackScreenFrame(data []byte) (frameType byte, width, height uint16, seq uint32, payload []byte, err error) {
	if len(data) < ScreenHeaderBytes {
		return 0, 0, 0, 0, nil, errors.New("short screen frame")
	}
	if data[0] != ScreenMagic {
		return 0, 0, 0, 0, nil, errors.New("bad screen magic")
	}
	frameType = data[1]
	if frameType != FrameTypeJPEG && frameType != FrameTypePNG {
		return 0, 0, 0, 0, nil, errors.New("unsupported frame type")
	}
	width = binary.LittleEndian.Uint16(data[4:6])
	height = binary.LittleEndian.Uint16(data[6:8])
	seq = binary.LittleEndian.Uint32(data[8:12])
	pLen := binary.LittleEndian.Uint32(data[12:16])
	if width < 1 || width > ScreenMaxDim || height < 1 || height > ScreenMaxDim || pLen > ScreenMaxPayload || len(data) != ScreenHeaderBytes+int(pLen) {
		return 0, 0, 0, 0, nil, errors.New("invalid screen frame dimensions or length")
	}
	return frameType, width, height, seq, data[ScreenHeaderBytes:], nil
}

func PackTunnelData(streamID uint32, data []byte) []byte {
	out := make([]byte, 4+len(data))
	binary.BigEndian.PutUint32(out[0:4], streamID)
	copy(out[4:], data)
	return out
}

func UnpackTunnelData(raw []byte) (uint32, []byte, error) {
	if len(raw) < 4 {
		return 0, nil, errors.New("short tunnel frame")
	}
	return binary.BigEndian.Uint32(raw[0:4]), raw[4:], nil
}

func NormalizeID(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if unicode.IsDigit(r) {
			b.WriteRune(r)
			if b.Len() >= 9 {
				break
			}
		}
	}
	return b.String()
}

func FormatID(raw string) string {
	d := NormalizeID(raw)
	if len(d) <= 3 {
		return d
	}
	if len(d) <= 6 {
		return d[:3] + " " + d[3:]
	}
	return d[:3] + " " + d[3:6] + " " + d[6:9]
}

func GeneratePass6() string {
	buf := make([]byte, 6)
	_, _ = rand.Read(buf)
	out := make([]byte, 6)
	n := len(AccessCodeAlphabet)
	for i := range buf {
		out[i] = AccessCodeAlphabet[int(buf[i])%n]
	}
	return string(out)
}

func RandomHex(nBytes int) string {
	buf := make([]byte, nBytes)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func RandomBytes(n int) []byte {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return buf
}

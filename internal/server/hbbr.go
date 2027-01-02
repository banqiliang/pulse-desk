package server

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"pulsedesk/internal/protocol"
)

type HBBRConfig struct {
	Bind      string
	Port      int // Default 21117
	ServerKey string
	LimitMbps int // Per-session cap, default 32
	TotalMbps int // Global cap, default 256
	Blocklist map[string]bool
}

type waitingLeg struct {
	conn     net.Conn
	gen      uint64
	timer    *time.Timer
	done     chan struct{}
	doneOnce sync.Once
}

func (w *waitingLeg) finish() {
	w.doneOnce.Do(func() {
		close(w.done)
	})
}

type tokenBucket struct {
	mu       sync.Mutex
	rateBps  float64
	burst    float64
	tokens   float64
	lastTick time.Time
}

func newTokenBucket(mbps int) *tokenBucket {
	if mbps <= 0 {
		return nil
	}
	bps := float64(mbps) * 1024 * 1024 / 8
	return &tokenBucket{
		rateBps:  bps,
		burst:    bps * 0.5,
		tokens:   bps * 0.5,
		lastTick: time.Now(),
	}
}

func (tb *tokenBucket) Wait(n int) {
	if tb == nil || n <= 0 {
		return
	}
	tb.mu.Lock()
	now := time.Now()
	elapsed := now.Sub(tb.lastTick).Seconds()
	tb.lastTick = now
	tb.tokens += elapsed * tb.rateBps
	if tb.tokens > tb.burst {
		tb.tokens = tb.burst
	}
	tb.tokens -= float64(n)
	deficit := -tb.tokens
	var wait time.Duration
	if deficit > 0 {
		wait = time.Duration(deficit / tb.rateBps * float64(time.Second))
	}
	tb.mu.Unlock()
	if wait > 0 {
		time.Sleep(wait)
	}
}

type HBBRServer struct {
	cfg      HBBRConfig
	ln       net.Listener
	globalTB *tokenBucket
	genSeq   atomic.Uint64

	mu      sync.Mutex
	waiting map[string]*waitingLeg

	ActiveSessions atomic.Int64
	RelayedBytes   atomic.Int64
	stopOnce       sync.Once
}

func NewHBBRServer(cfg HBBRConfig) *HBBRServer {
	if cfg.Port == 0 {
		cfg.Port = 21117
	}
	if cfg.LimitMbps == 0 {
		cfg.LimitMbps = 32
	}
	if cfg.TotalMbps == 0 {
		cfg.TotalMbps = 256
	}
	if cfg.Blocklist == nil {
		cfg.Blocklist = make(map[string]bool)
	}
	return &HBBRServer{
		cfg:      cfg,
		globalTB: newTokenBucket(cfg.TotalMbps),
		waiting:  make(map[string]*waitingLeg),
	}
}

func (r *HBBRServer) Start() error {
	ln, err := net.Listen("tcp", net.JoinHostPort(r.cfg.Bind, strconv.Itoa(r.cfg.Port)))
	if err != nil {
		return fmt.Errorf("hbbr listener :%d: %w", r.cfg.Port, err)
	}
	r.ln = ln
	go r.acceptLoop()
	log.Printf("[hbbr] blind relay started tcp:%d keyRequired:%v limit:%dMbps total:%dMbps", r.cfg.Port, r.cfg.ServerKey != "", r.cfg.LimitMbps, r.cfg.TotalMbps)
	return nil
}

func (r *HBBRServer) Port() int {
	if r.ln == nil {
		return 0
	}
	return r.ln.Addr().(*net.TCPAddr).Port
}

func (r *HBBRServer) Stop() {
	r.stopOnce.Do(func() {
		if r.ln != nil {
			_ = r.ln.Close()
		}
		r.mu.Lock()
		for k, leg := range r.waiting {
			leg.timer.Stop()
			_ = leg.conn.Close()
			leg.finish()
			delete(r.waiting, k)
		}
		r.mu.Unlock()
	})
}

func (r *HBBRServer) checkKey(provided string) bool {
	if r.cfg.ServerKey == "" {
		return true
	}
	p := strings.TrimSpace(provided)
	if len(p) != len(r.cfg.ServerKey) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(p), []byte(r.cfg.ServerKey)) == 1
}

func (r *HBBRServer) acceptLoop() {
	for {
		conn, err := r.ln.Accept()
		if err != nil {
			return
		}
		go r.handleConn(conn)
	}
}

func (r *HBBRServer) handleConn(conn net.Conn) {
	ip, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
	r.HandleStream(conn, ip)
}

// HandleStream pairs two relay legs by SessionUUID and blocks until the relay session completes.
func (r *HBBRServer) HandleStream(conn net.Conn, ip string) {
	if ip == "" {
		ip, _, _ = net.SplitHostPort(conn.RemoteAddr().String())
	}
	if r.cfg.Blocklist[ip] {
		_ = conn.Close()
		return
	}

	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	mt, raw, err := protocol.ReadFrame(conn, protocol.MaxRelayJoinBytes)
	if err != nil || mt != protocol.MsgJSON {
		_ = conn.Close()
		return
	}
	var join protocol.RelayJoinReq
	if json.Unmarshal(raw, &join) != nil || !protocol.IsValidRelayUUID(join.SessionUUID) || !r.checkKey(join.ServerKey) {
		_ = conn.Close()
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	r.mu.Lock()
	peer := r.waiting[join.SessionUUID]
	if peer != nil {
		delete(r.waiting, join.SessionUUID)
		peer.timer.Stop()
		r.mu.Unlock()
		defer peer.finish()
		r.bridge(peer.conn, conn)
		return
	}
	if len(r.waiting) >= 4096 {
		r.mu.Unlock()
		_ = conn.Close()
		return
	}

	gen := r.genSeq.Add(1)
	leg := &waitingLeg{
		conn: conn,
		gen:  gen,
		done: make(chan struct{}),
	}
	leg.timer = time.AfterFunc(30*time.Second, func() {
		r.mu.Lock()
		cur := r.waiting[join.SessionUUID]
		if cur != nil && cur.gen == gen {
			delete(r.waiting, join.SessionUUID)
			_ = cur.conn.Close()
			cur.finish()
		}
		r.mu.Unlock()
	})
	r.waiting[join.SessionUUID] = leg
	r.mu.Unlock()

	<-leg.done
}

func (r *HBBRServer) bridge(a, b net.Conn) {
	defer a.Close()
	defer b.Close()

	// Send 1-byte paired ACK to both legs so clients immediately begin E2EE handshake
	_ = a.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := a.Write([]byte{0x01}); err != nil {
		return
	}
	_ = b.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := b.Write([]byte{0x01}); err != nil {
		return
	}

	r.ActiveSessions.Add(1)
	defer r.ActiveSessions.Add(-1)

	sessTB := newTokenBucket(r.cfg.LimitMbps)
	copySide := func(dst, src net.Conn) {
		buf := make([]byte, 32*1024)
		for {
			_ = src.SetReadDeadline(time.Now().Add(180 * time.Second))
			n, rerr := src.Read(buf)
			if n > 0 {
				sessTB.Wait(n)
				r.globalTB.Wait(n)
				_ = dst.SetWriteDeadline(time.Now().Add(30 * time.Second))
				if _, werr := dst.Write(buf[:n]); werr != nil {
					return
				}
				r.RelayedBytes.Add(int64(n))
			}
			if rerr != nil {
				return
			}
		}
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		copySide(a, b)
		_ = a.Close()
	}()
	go func() {
		defer wg.Done()
		copySide(b, a)
		_ = b.Close()
	}()
	wg.Wait()
}

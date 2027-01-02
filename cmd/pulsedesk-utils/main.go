package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"pulsedesk/internal/protocol"
	"pulsedesk/internal/server"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "genkey":
		fs := flag.NewFlagSet("genkey", flag.ExitOnError)
		dataDir := fs.String("data", "", "Optional directory to write id_ed25519 & id_ed25519.pub")
		_ = fs.Parse(os.Args[2:])
		if *dataDir != "" {
			kp, err := server.LoadOrCreateKeyPair(*dataDir)
			if err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("Public Key:  %s\n", kp.PubB64)
			fmt.Printf("Saved in:    %s\n", *dataDir)
			return
		}
		kp, err := server.GenerateKeyPair()
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Public Key:  %s\n", kp.PubB64)
		fmt.Printf("Secret Key:  %s\n", base64.StdEncoding.EncodeToString(kp.Private))

	case "validate-key":
		if len(os.Args) < 4 {
			fmt.Fprintf(os.Stderr, "usage: pulsedesk-utils validate-key <pubKeyB64> <privKeyB64>\n")
			os.Exit(2)
		}
		pubB, err1 := base64.StdEncoding.DecodeString(strings.TrimSpace(os.Args[2]))
		privB, err2 := base64.StdEncoding.DecodeString(strings.TrimSpace(os.Args[3]))
		if err1 != nil || err2 != nil || len(pubB) != ed25519.PublicKeySize || len(privB) != ed25519.PrivateKeySize {
			fmt.Fprintf(os.Stderr, "INVALID: malformed Ed25519 key material\n")
			os.Exit(1)
		}
		derived := ed25519.PrivateKey(privB).Public().(ed25519.PublicKey)
		if base64.StdEncoding.EncodeToString(derived) != base64.StdEncoding.EncodeToString(pubB) {
			fmt.Fprintf(os.Stderr, "INVALID: public key does not match private key\n")
			os.Exit(1)
		}
		fmt.Println("OK: key pair matches")

	case "doctor":
		if len(os.Args) < 3 {
			fmt.Fprintf(os.Stderr, "usage: pulsedesk-utils doctor <host-or-https-url> [-k pubKeyB64]\n")
			os.Exit(2)
		}
		target := strings.TrimSpace(os.Args[2])
		fs := flag.NewFlagSet("doctor", flag.ExitOnError)
		srvKey := fs.String("k", "", "Optional server key for WebSocket signaling/relay probe")
		_ = fs.Parse(os.Args[3:])

		if protocol.IsWebSocketEndpoint(target) {
			if !doctorWebSocket(target, *srvKey) {
				os.Exit(1)
			}
			fmt.Println("PulseDesk server doctor: ALL CHECKS PASSED")
			return
		}
		if !doctorTCPUDP(target) {
			os.Exit(1)
		}
		fmt.Println("PulseDesk server doctor: ALL CHECKS PASSED")

	default:
		usage()
		os.Exit(2)
	}
}

func doctorWebSocket(target, serverKey string) bool {
	failed := false
	httpClient := &http.Client{Timeout: 8 * time.Second}

	// 1. /status
	statusURL, err := protocol.ResolveHTTPEndpoint(target, "/status")
	if err != nil {
		fmt.Printf("[FAIL] cloud /status URL: %v\n", err)
		return false
	}
	if resp, err := httpClient.Get(statusURL); err != nil {
		fmt.Printf("[FAIL] cloud /status (%s): %v\n", statusURL, err)
		failed = true
	} else {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		_ = resp.Body.Close()
		var st map[string]any
		if resp.StatusCode != 200 || json.Unmarshal(body, &st) != nil {
			fmt.Printf("[FAIL] cloud /status (%s): HTTP %d\n", statusURL, resp.StatusCode)
			failed = true
		} else {
			fmt.Printf("[ OK ] cloud /status (%s) version=%v region=%v online=%v\n", statusURL, st["version"], st["region"], st["onlinePeers"])
		}
	}

	// 2. /geo
	geoURL, _ := protocol.ResolveHTTPEndpoint(target, "/geo")
	if resp, err := httpClient.Get(geoURL); err != nil {
		fmt.Printf("[FAIL] cloud /geo (%s): %v\n", geoURL, err)
		failed = true
	} else {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		_ = resp.Body.Close()
		var geo protocol.GeoReply
		if resp.StatusCode != 200 || json.Unmarshal(body, &geo) != nil || !geo.OK {
			fmt.Printf("[FAIL] cloud /geo (%s): HTTP %d\n", geoURL, resp.StatusCode)
			failed = true
		} else {
			fmt.Printf("[ OK ] cloud /geo (%s) observed=%s country=%s isCN=%v rec=%s\n", geoURL, geo.ObservedIP, geo.Country, geo.IsMainlandChina, geo.RecommendedNode)
		}
	}

	// 3. /ws/nat
	natWS, _ := protocol.ResolveWSEndpoint(target, "/ws/nat")
	if c, err := protocol.DialWebSocketStream(natWS, 8*time.Second); err != nil {
		fmt.Printf("[FAIL] cloud WS NAT (%s): %v\n", natWS, err)
		failed = true
	} else {
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		mt, raw, err := protocol.ReadFrame(c, protocol.MaxSignalingFrame)
		_ = c.Close()
		var nat protocol.NatReply
		if err != nil || mt != protocol.MsgJSON || json.Unmarshal(raw, &nat) != nil || nat.ObservedIP == "" {
			fmt.Printf("[FAIL] cloud WS NAT (%s): bad reply %v\n", natWS, err)
			failed = true
		} else {
			fmt.Printf("[ OK ] cloud WS NAT (%s) observed=%s:%d\n", natWS, nat.ObservedIP, nat.ObservedPort)
		}
	}

	// 4. /ws/hbbs
	hbbsWS, _ := protocol.ResolveWSEndpoint(target, "/ws/hbbs")
	if c, err := protocol.DialWebSocketStream(hbbsWS, 8*time.Second); err != nil {
		fmt.Printf("[FAIL] cloud WS hbbs (%s): %v\n", hbbsWS, err)
		failed = true
	} else {
		req, _ := json.Marshal(protocol.RendezvousMsg{
			Type:    "online.query",
			Payload: map[string]any{"ids": []string{"123456789"}, "serverKey": serverKey},
		})
		_ = c.SetDeadline(time.Now().Add(6 * time.Second))
		if err := protocol.WriteFrame(c, protocol.MsgJSON, req); err != nil {
			fmt.Printf("[FAIL] cloud WS hbbs write (%s): %v\n", hbbsWS, err)
			failed = true
		} else if mt, raw, err := protocol.ReadFrame(c, protocol.MaxSignalingFrame); err != nil || mt != protocol.MsgJSON {
			fmt.Printf("[FAIL] cloud WS hbbs read (%s): %v\n", hbbsWS, err)
			failed = true
		} else {
			var env protocol.RendezvousMsg
			if json.Unmarshal(raw, &env) != nil || env.Type != "online.query.res" {
				fmt.Printf("[FAIL] cloud WS hbbs unexpected msg (%s)\n", hbbsWS)
				failed = true
			} else {
				fmt.Printf("[ OK ] cloud WS hbbs (%s)\n", hbbsWS)
			}
		}
		_ = c.Close()
	}

	// 5. /ws/hbbr two-leg blind relay pairing test
	hbbrWS, _ := protocol.ResolveWSEndpoint(target, "/ws/hbbr")
	c1, err1 := protocol.DialWebSocketStream(hbbrWS, 8*time.Second)
	c2, err2 := protocol.DialWebSocketStream(hbbrWS, 8*time.Second)
	if err1 != nil || err2 != nil {
		if c1 != nil {
			_ = c1.Close()
		}
		if c2 != nil {
			_ = c2.Close()
		}
		fmt.Printf("[FAIL] cloud WS hbbr (%s): leg1=%v leg2=%v\n", hbbrWS, err1, err2)
		failed = true
	} else {
		uuid := protocol.RandomHex(16)
		jr, _ := json.Marshal(protocol.RelayJoinReq{ServerKey: serverKey, SessionUUID: uuid})
		_ = c1.SetDeadline(time.Now().Add(6 * time.Second))
		_ = c2.SetDeadline(time.Now().Add(6 * time.Second))
		_ = protocol.WriteFrame(c1, protocol.MsgJSON, jr)
		_ = protocol.WriteFrame(c2, protocol.MsgJSON, jr)
		var a1, a2 [1]byte
		_, rerr1 := io.ReadFull(c1, a1[:])
		_, rerr2 := io.ReadFull(c2, a2[:])
		_ = c1.Close()
		_ = c2.Close()
		if rerr1 != nil || rerr2 != nil || a1[0] != 0x01 || a2[0] != 0x01 {
			fmt.Printf("[FAIL] cloud WS hbbr pairing (%s): err1=%v err2=%v\n", hbbrWS, rerr1, rerr2)
			failed = true
		} else {
			fmt.Printf("[ OK ] cloud WS hbbr blind relay pairing (%s)\n", hbbrWS)
		}
	}

	return !failed
}

func doctorTCPUDP(host string) bool {
	failed := false
	checkTCP := func(name, port string, readNat bool) {
		addr := net.JoinHostPort(host, port)
		conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
		if err != nil {
			fmt.Printf("[FAIL] %s (%s): %v\n", name, addr, err)
			failed = true
			return
		}
		defer conn.Close()
		if readNat {
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			mt, raw, err := protocol.ReadFrame(conn, protocol.MaxSignalingFrame)
			if err != nil || mt != protocol.MsgJSON {
				fmt.Printf("[FAIL] %s (%s): NAT reply error: %v\n", name, addr, err)
				failed = true
				return
			}
			var nat protocol.NatReply
			if json.Unmarshal(raw, &nat) != nil || nat.ObservedIP == "" {
				fmt.Printf("[FAIL] %s (%s): invalid NAT JSON\n", name, addr)
				failed = true
				return
			}
			fmt.Printf("[ OK ] %s (%s) observed=%s:%d\n", name, addr, nat.ObservedIP, nat.ObservedPort)
			return
		}
		fmt.Printf("[ OK ] %s (%s)\n", name, addr)
	}
	checkTCP("hbbs NAT test", "21115", true)
	checkTCP("hbbs TCP rendezvous", "21116", false)
	checkTCP("hbbr TCP relay", "21117", false)

	udpAddr, err := net.ResolveUDPAddr("udp", net.JoinHostPort(host, "21116"))
	if err != nil {
		fmt.Printf("[FAIL] hbbs UDP (21116): %v\n", err)
		failed = true
	} else {
		uc, err := net.DialUDP("udp", nil, udpAddr)
		if err != nil {
			fmt.Printf("[FAIL] hbbs UDP (%s): %v\n", udpAddr, err)
			failed = true
		} else {
			defer uc.Close()
			raw, _ := json.Marshal(protocol.RegisterPeerUDP{Type: "nat"})
			_, _ = uc.Write(raw)
			_ = uc.SetReadDeadline(time.Now().Add(3 * time.Second))
			buf := make([]byte, 1024)
			n, err := uc.Read(buf)
			if err != nil {
				fmt.Printf("[FAIL] hbbs UDP (%s): %v\n", udpAddr, err)
				failed = true
			} else {
				var nat protocol.NatReply
				if json.Unmarshal(buf[:n], &nat) != nil || nat.ObservedIP == "" {
					fmt.Printf("[FAIL] hbbs UDP (%s): invalid NAT reply\n", udpAddr)
					failed = true
				} else {
					fmt.Printf("[ OK ] hbbs UDP (%s) observed=%s:%d\n", udpAddr, nat.ObservedIP, nat.ObservedPort)
				}
			}
		}
	}
	return !failed
}

func usage() {
	fmt.Println("Usage: pulsedesk-utils <command>")
	fmt.Println("  genkey [-data DIR]                         Generate or load Ed25519 key pair")
	fmt.Println("  validate-key <pubKey> <privKey>            Validate matching Ed25519 keys")
	fmt.Println("  doctor <host|https://url> [-k pubKey]      Probe VPS TCP/UDP or Google Cloud HTTPS/WSS node")
}

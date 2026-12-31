package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"net"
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
			fmt.Fprintf(os.Stderr, "usage: pulsedesk-utils doctor <host>\n")
			os.Exit(2)
		}
		host := strings.TrimSpace(os.Args[2])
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
		if failed {
			os.Exit(1)
		}
		fmt.Println("PulseDesk server doctor: ALL CHECKS PASSED")

	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Println("Usage: pulsedesk-utils <command>")
	fmt.Println("  genkey [-data DIR]                   Generate or load Ed25519 key pair")
	fmt.Println("  validate-key <pubKey> <privKey>      Validate matching Ed25519 keys")
	fmt.Println("  doctor <host>                        Probe TCP 21115/21116/21117 and UDP 21116")
}

package main

import (
	"flag"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"pulsedesk/internal/server"
)

var version = "1.2.0"

func main() {
	port := flag.Int("p", 21116, "Rendezvous TCP/UDP port (NAT probe uses port-1)")
	natPort := flag.Int("nat-port", 0, "TCP NAT test port (default: port-1)")
	bind := flag.String("b", "", "Bind IP address (default: all interfaces)")
	adminBind := flag.String("admin", "127.0.0.1:21114", "Loopback status HTTP bind (empty to disable)")
	relays := flag.String("r", "", "Comma-separated relay servers (e.g. vps.example.com:21117)")
	key := flag.String("k", "", "Server key: '_' to auto-load/generate id_ed25519(.pub), explicit base64 pubkey, or empty")
	dataDir := flag.String("data", "./data", "Directory for id_ed25519, id_ed25519.pub, and peers.json")
	alwaysRelay := flag.Bool("always-relay", false, "Force all sessions through hbbr relay")
	flag.Parse()

	if env := os.Getenv("ALWAYS_USE_RELAY"); strings.EqualFold(env, "Y") || strings.EqualFold(env, "true") || env == "1" {
		*alwaysRelay = true
	}
	if *relays == "" {
		*relays = os.Getenv("RELAY_SERVERS")
	}

	reqKey, kp, err := server.ResolveServerKey(*key, *dataDir)
	if err != nil {
		log.Fatalf("[hbbs] key error: %v", err)
	}

	var relayList []string
	for _, r := range strings.Split(*relays, ",") {
		r = strings.TrimSpace(r)
		if r != "" {
			relayList = append(relayList, r)
		}
	}

	srv, err := server.NewHBBSServer(server.HBBSConfig{
		Bind:         *bind,
		Port:         *port,
		NatPort:      *natPort,
		AdminBind:    *adminBind,
		RelayServers: relayList,
		ServerKey:    reqKey,
		KeyPair:      kp,
		AlwaysRelay:  *alwaysRelay,
		DataDir:      *dataDir,
		Version:      version,
	})
	if err != nil {
		log.Fatalf("[hbbs] init error: %v", err)
	}
	if err := srv.Start(); err != nil {
		log.Fatalf("[hbbs] start error: %v", err)
	}
	if kp != nil {
		log.Printf("[hbbs] public key (client -k): %s", kp.PubB64)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	log.Printf("[hbbs] shutting down")
	srv.Stop()
}

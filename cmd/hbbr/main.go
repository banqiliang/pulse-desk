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

func main() {
	port := flag.Int("p", 21117, "Relay TCP port")
	bind := flag.String("b", "", "Bind IP address (default: all interfaces)")
	key := flag.String("k", "", "Server key: '_' to load/generate id_ed25519.pub, explicit base64 pubkey, or empty")
	dataDir := flag.String("data", "./data", "Directory for id_ed25519(.pub)")
	limitMbps := flag.Int("limit-mbps", 32, "Per-session bandwidth cap (Mbps)")
	totalMbps := flag.Int("total-mbps", 256, "Global bandwidth cap (Mbps)")
	blocklistFlag := flag.String("blocklist", "", "Comma-separated blocked client IPs")
	flag.Parse()

	reqKey, _, err := server.ResolveServerKey(*key, *dataDir)
	if err != nil {
		log.Fatalf("[hbbr] key error: %v", err)
	}

	blocklist := make(map[string]bool)
	for _, ip := range strings.Split(*blocklistFlag, ",") {
		ip = strings.TrimSpace(ip)
		if ip != "" {
			blocklist[ip] = true
		}
	}

	srv := server.NewHBBRServer(server.HBBRConfig{
		Bind:      *bind,
		Port:      *port,
		ServerKey: reqKey,
		LimitMbps: *limitMbps,
		TotalMbps: *totalMbps,
		Blocklist: blocklist,
	})
	if err := srv.Start(); err != nil {
		log.Fatalf("[hbbr] start error: %v", err)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	log.Printf("[hbbr] shutting down")
	srv.Stop()
}

package main

import (
	"flag"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"pulsedesk/internal/server"
)

var (
	version             = "1.2.0"
	defaultCNBridgeHBBS = ""
	defaultCNBridgeHBBR = ""
	defaultCNBridgeKey  = ""
)

func main() {
	defaultPort := 8080
	if envPort := strings.TrimSpace(os.Getenv("PORT")); envPort != "" {
		if p, err := strconv.Atoi(envPort); err == nil && p > 0 {
			defaultPort = p
		}
	}
	defaultBind := "127.0.0.1"
	defaultData := "./data"
	if os.Getenv("K_SERVICE") != "" {
		defaultBind = "0.0.0.0"
		defaultData = "/tmp/pulsedesk-data"
	}

	port := flag.Int("p", defaultPort, "HTTP & WebSocket listen port (defaults to $PORT or 8080)")
	bind := flag.String("b", defaultBind, "Bind IP address")
	relays := flag.String("r", "", "Optional comma-separated relay URLs/hosts override")
	key := flag.String("k", "", "Optional server key: '_' to auto-load/generate, explicit base64 pubkey, or empty for TLS-authenticated cloud node")
	dataDir := flag.String("data", defaultData, "Directory for peer registry and keys")
	alwaysRelay := flag.Bool("always-relay", false, "Force all sessions through blind relay")
	limitMbps := flag.Int("limit-mbps", 32, "Per-session relay cap (Mbps)")
	totalMbps := flag.Int("total-mbps", 256, "Global relay cap (Mbps)")
	regionLabel := flag.String("region", "global", "Node region label exposed on /status and /geo")
	cnHBBS := flag.String("cn-hbbs", defaultCNBridgeHBBS, "Optional pinned Mainland China VPS hbbs host:port for Web PWA bridge")
	cnHBBR := flag.String("cn-hbbr", defaultCNBridgeHBBR, "Optional pinned Mainland China VPS hbbr host:port for Web PWA bridge")
	cnKey := flag.String("cn-key", defaultCNBridgeKey, "Optional Mainland China VPS Ed25519 public key (base64)")
	flag.Parse()

	if env := os.Getenv("ALWAYS_USE_RELAY"); strings.EqualFold(env, "Y") || strings.EqualFold(env, "true") || strings.EqualFold(env, "1") {
		*alwaysRelay = true
	}
	if *relays == "" {
		*relays = os.Getenv("RELAY_SERVERS")
	}

	reqKey, kp, err := server.ResolveServerKey(*key, *dataDir)
	if err != nil {
		log.Fatalf("[pulsedesk-cloud] key error: %v", err)
	}

	var relayList []string
	for _, r := range strings.Split(*relays, ",") {
		r = strings.TrimSpace(r)
		if r != "" {
			relayList = append(relayList, r)
		}
	}

	srv, err := server.NewCloudServer(server.CloudConfig{
		Bind:         *bind,
		Port:         *port,
		ServerKey:    reqKey,
		KeyPair:      kp,
		RelayServers: relayList,
		AlwaysRelay:  *alwaysRelay,
		DataDir:      *dataDir,
		LimitMbps:    *limitMbps,
		TotalMbps:    *totalMbps,
		RegionLabel:  *regionLabel,
		Version:      version,
		CNBridgeHBBS: *cnHBBS,
		CNBridgeHBBR: *cnHBBR,
		CNBridgeKey:  *cnKey,
	})
	if err != nil {
		log.Fatalf("[pulsedesk-cloud] init error: %v", err)
	}
	if err := srv.Start(); err != nil {
		log.Fatalf("[pulsedesk-cloud] start error: %v", err)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	log.Printf("[pulsedesk-cloud] shutting down")
	srv.Stop()
}

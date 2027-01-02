package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"pulsedesk/internal/client"
	"pulsedesk/internal/protocol"
)

// Optionally baked at build time via -ldflags
var (
	version             = "1.1.1"
	defaultServer       = ""
	defaultRelay        = ""
	defaultKey          = ""
	defaultCNServer     = ""
	defaultCNRelay      = ""
	defaultCNKey        = ""
	defaultGlobalServer = ""
	defaultGlobalRelay  = ""
	defaultGlobalKey    = ""
)

func firstDef(a, b string) string {
	if s := strings.TrimSpace(a); s != "" {
		return s
	}
	return strings.TrimSpace(b)
}

func main() {
	region := flag.String("region", "", "Server routing mode: auto (CN->VPS, Overseas->Google), cn, global, or custom")
	cnServer := flag.String("cn-server", firstDef(defaultCNServer, defaultServer), "Mainland China VPS hbbs server host:port")
	cnRelay := flag.String("cn-relay", firstDef(defaultCNRelay, defaultRelay), "Mainland China VPS hbbr relay host:port")
	cnKey := flag.String("cn-key", firstDef(defaultCNKey, defaultKey), "Mainland China VPS Ed25519 public key (base64)")
	globalServer := flag.String("global-server", defaultGlobalServer, "Overseas Google Cloud server URL (https://... or wss://...)")
	globalRelay := flag.String("global-relay", defaultGlobalRelay, "Optional Overseas relay override")
	globalKey := flag.String("global-key", defaultGlobalKey, "Optional Overseas Ed25519 public key (base64)")
	server := flag.String("server", defaultServer, "Custom single hbbs ID server override (sets region=custom when passed)")
	relay := flag.String("relay", defaultRelay, "Optional custom hbbr relay override")
	key := flag.String("key", defaultKey, "Custom server Ed25519 public key (base64)")
	password := flag.String("password", "", "Optional fixed unattended password (kept in memory only)")
	root := flag.String("root", "", "File manager sandbox root directory (defaults to home)")
	directPort := flag.Int("direct-port", 21118, "Local TCP direct/P2P listener port (0 for random)")
	alwaysRelay := flag.Bool("always-relay", false, "Force all outgoing connections through server relay")
	allowTerminal := flag.Bool("allow-terminal", false, "Allow incoming remote terminal sessions")
	allowTunnel := flag.Bool("allow-tunnel", false, "Allow incoming TCP port forwarding tunnels")
	allowFullFS := flag.Bool("allow-full-fs", false, "Disable file manager directory jail")
	fps := flag.Int("fps", 12, "Default screen stream FPS (1-30)")
	quality := flag.Int("quality", 68, "Default JPEG quality (25-95)")
	ephemeral := flag.Bool("ephemeral", false, "Do not persist identity or config under ~/.pulsedesk")
	headless := flag.Bool("headless", false, "Run without launching a desktop GUI window")
	noBrowser := flag.Bool("no-browser", false, "Start local console server without opening browser window")
	showVer := flag.Bool("version", false, "Print version and exit")
	flag.Parse()

	if *showVer {
		fmt.Printf("PulseDesk Client %s\n", version)
		return
	}

	client.ClaimSingleInstance(*ephemeral)
	defer client.ClearRunningInstance(*ephemeral)

	var serverExplicit, regionExplicit bool
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "server":
			serverExplicit = true
		case "region":
			regionExplicit = true
		}
	})

	cfgStore, err := client.NewConfigStoreDual(*ephemeral, client.DefaultRoutingConfig{
		RegionMode:     *region,
		RegionExplicit: regionExplicit,
		ServerExplicit: serverExplicit,
		CNServer:       *cnServer,
		CNRelay:        *cnRelay,
		CNKey:          *cnKey,
		GlobalServer:   *globalServer,
		GlobalRelay:    *globalRelay,
		GlobalKey:      *globalKey,
		CustomServer:   *server,
		CustomRelay:    *relay,
		CustomKey:      *key,
		AlwaysRelay:    *alwaysRelay,
	})
	if err != nil {
		log.Fatalf("[pulsedesk] init config failed: %v", err)
	}

	host, err := client.NewHostEngine(client.HostOptions{
		RootDir:       *root,
		AllowFullFS:   *allowFullFS,
		DirectPort:    *directPort,
		AllowTerminal: *allowTerminal,
		AllowTunnel:   *allowTunnel,
		FixedPass:     *password,
		FPS:           *fps,
		Quality:       *quality,
		Ephemeral:     *ephemeral,
		Server:        *server,
		Relay:         *relay,
		ServerKey:     *key,
		AlwaysRelay:   *alwaysRelay,
	}, cfgStore)
	if err != nil {
		log.Fatalf("[pulsedesk] init host failed: %v", err)
	}
	ctrl := client.NewControllerManagerWithHost(cfgStore, host)

	exitCh := make(chan struct{}, 1)
	triggerExit := func() {
		select {
		case exitCh <- struct{}{}:
		default:
		}
	}

	var gui *client.LocalGUI
	if !*headless {
		gui, err = client.StartLocalGUI(host, ctrl, triggerExit)
		if err != nil {
			log.Fatalf("[pulsedesk] local GUI failed: %v", err)
		}
		client.SaveRunningInstance(*ephemeral, gui.Addr(), gui.Token(), version)
		fmt.Printf("PulseDesk 本地控制台: %s\n", gui.URL())
		if !*noBrowser {
			go func() {
				time.Sleep(120 * time.Millisecond)
				client.OpenAppWindow(gui.URL())
			}()
		}
	}

	snap := host.StatusSnapshot()
	fmt.Printf("PulseDesk %s 已启动 | 识别码: %s | 临时密码: %s | 节点: %v | 直连端口: %d\n",
		version, protocol.FormatID(host.Identity().ID), snap["tempPass"], snap["activeNodeShort"], host.DirectPort())

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	select {
	case <-sigCh:
	case <-exitCh:
	}

	if gui != nil {
		gui.Close()
	}
	ctrl.CloseAll()
	host.Stop()
}

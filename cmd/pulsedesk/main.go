package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"pulsedesk/internal/client"
	"pulsedesk/internal/protocol"
)

// Optionally baked at build time via -ldflags
var (
	version       = "1.0.0"
	defaultServer = ""
	defaultRelay  = ""
	defaultKey    = ""
)

func main() {
	server := flag.String("server", defaultServer, "VPS hbbs ID server host or host:port")
	relay := flag.String("relay", defaultRelay, "Optional VPS hbbr relay host:port override")
	key := flag.String("key", defaultKey, "VPS Ed25519 public key (base64)")
	password := flag.String("password", "", "Optional fixed unattended password (kept in memory only)")
	root := flag.String("root", "", "File manager sandbox root directory (defaults to home)")
	directPort := flag.Int("direct-port", 21118, "Local TCP direct/P2P listener port (0 for random)")
	alwaysRelay := flag.Bool("always-relay", false, "Force all outgoing connections through VPS relay")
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

	cfgStore, err := client.NewConfigStore(*ephemeral, *server, *relay, *key, *alwaysRelay)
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
	ctrl := client.NewControllerManager(cfgStore, host.Rendezvous())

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
		fmt.Printf("PulseDesk 本地控制台: %s\n", gui.URL())
		if !*noBrowser {
			go func() {
				time.Sleep(120 * time.Millisecond)
				client.OpenAppWindow(gui.URL())
			}()
		}
	}

	snap := host.StatusSnapshot()
	fmt.Printf("PulseDesk %s 已启动 | 识别码: %s | 临时密码: %s | 直连端口: %d\n",
		version, protocol.FormatID(host.Identity().ID), snap["tempPass"], host.DirectPort())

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

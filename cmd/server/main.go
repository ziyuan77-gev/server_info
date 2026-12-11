// Command server_info-server is the dashboard server for the ServerInfo probe.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ziyuan77-gev/server_info/internal/protocol"
	"github.com/ziyuan77-gev/server_info/internal/server"
)

func main() {
	log.SetFlags(log.LstdFlags)
	args := os.Args[1:]
	if len(args) > 0 {
		switch args[0] {
		case "version", "-version", "--version":
			fmt.Println("server_info-server", protocol.Version)
			return
		case "help", "-h", "--help":
			usage()
			return
		case "token", "keys":
			runToken(args[1:])
			return
		case "run", "serve":
			runServer(args[1:])
			return
		}
	}
	runServer(args)
}

func usage() {
	fmt.Printf(`server_info-server %s — ServerInfo dashboard server

Usage:
  server_info-server run [flags]           start the HTTP server (default)
  server_info-server token create [flags]  create an agent key
  server_info-server token list [flags]    list agent keys
  server_info-server token reset [flags]   unbind a key from its node
  server_info-server token delete [flags]  delete an agent key
  server_info-server version               print the version

Run flags:
  -listen string          listen address (default ":8080", env SERVERINFO_LISTEN)
  -data string            state directory (default "./data", env SERVERINFO_DATA)
  -dist string            directory served at /download (default "./dist")
  -admin-token string     admin API token (env SERVERINFO_ADMIN_TOKEN)
  -offline-after duration mark nodes offline after this silence (default 90s)
  -history int            history samples kept per node (default 240)
  -history-max-mb int     history storage budget in MB (default 128, hard max 128)
  -interval int           seconds expected between agent pushes (default 15)
  -public-url string      public base URL used in install snippets
  -tls-cert / -tls-key    serve HTTPS with the given certificate pair
  -v                      verbose request logging

Token flags:
  -data string   state directory
  -name string   human readable label (create)
  -id string     explicit key id (create/reset/delete)
  -url string    server URL used in the printed install commands
  -plain         print only the token string (for automation)
`, protocol.Version)
}

func runServer(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	listen := fs.String("listen", envStr("SERVERINFO_LISTEN", ":8080"), "listen address")
	dataDir := fs.String("data", envStr("SERVERINFO_DATA", "./data"), "state directory")
	distDir := fs.String("dist", envStr("SERVERINFO_DIST", "./dist"), "download directory")
	adminToken := fs.String("admin-token", envStr("SERVERINFO_ADMIN_TOKEN", ""), "admin API token")
	offline := fs.Duration("offline-after", envDuration("SERVERINFO_OFFLINE_AFTER", 90*time.Second), "offline threshold")
	history := fs.Int("history", envInt("SERVERINFO_HISTORY", 240), "history samples per node")
	historyMB := fs.Int("history-max-mb", envInt("SERVERINFO_HISTORY_MAX_MB", 128), "history storage budget in MB (hard max 128)")
	interval := fs.Int("interval", envInt("SERVERINFO_INTERVAL", 5), "agent push interval hint (seconds)")
	publicURL := fs.String("public-url", envStr("SERVERINFO_PUBLIC_URL", ""), "public base url")
	tlsCert := fs.String("tls-cert", envStr("SERVERINFO_TLS_CERT", ""), "TLS certificate file")
	tlsKey := fs.String("tls-key", envStr("SERVERINFO_TLS_KEY", ""), "TLS key file")
	verbose := fs.Bool("v", false, "verbose logging")
	_ = fs.Parse(args)

	maxHistoryBytes := int64(*historyMB) << 20
	if maxHistoryBytes > server.MaxHistoryBytesCeiling {
		log.Printf("[server] -history-max-mb is capped at 128")
		maxHistoryBytes = server.MaxHistoryBytesCeiling
	}
	if maxHistoryBytes < 8<<20 {
		maxHistoryBytes = 8 << 20
	}
	srv, err := server.New(server.Config{
		Listen:          *listen,
		DataDir:         *dataDir,
		DownloadDir:     *distDir,
		AdminToken:      *adminToken,
		OfflineAfter:    *offline,
		MaxHistory:      *history,
		MaxHistoryBytes: maxHistoryBytes,
		Interval:        *interval,
		PublicURL:       *publicURL,
		TLSCert:         *tlsCert,
		TLSKey:          *tlsKey,
		Verbose:         *verbose,
	})
	if err != nil {
		log.Fatalf("[server] init failed: %v", err)
	}

	scheme := "http"
	if *tlsCert != "" {
		scheme = "https"
	}
	listenDisplay := *listen
	if strings.HasPrefix(listenDisplay, ":") {
		listenDisplay = "0.0.0.0" + listenDisplay
	}
	admin := "disabled (read-only dashboard; create keys with `server_info-server token create`)"
	if *adminToken != "" {
		admin = "enabled"
	}
	fmt.Printf(`--------------------------------------------------------------
  ServerInfo %s  ·  dashboard server
  listen      : %s://%s
  data dir    : %s
  downloads   : %s
  admin API   : %s
  visibility  : public read-only dashboard, agents sign with HMAC
--------------------------------------------------------------
`, protocol.Version, scheme, listenDisplay, *dataDir, srv.DownloadDir(), admin)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := srv.Run(ctx); err != nil {
		log.Fatalf("[server] %v", err)
	}
	log.Printf("[server] stopped")
}

func runToken(args []string) {
	if len(args) == 0 {
		usage()
		os.Exit(2)
	}
	cmd, rest := args[0], args[1:]
	fs := flag.NewFlagSet("token "+cmd, flag.ExitOnError)
	dataDir := fs.String("data", envStr("SERVERINFO_DATA", "./data"), "state directory")
	name := fs.String("name", "", "label for the new key")
	id := fs.String("id", "", "explicit key id")
	url := fs.String("url", envStr("SERVERINFO_PUBLIC_URL", "http://127.0.0.1:8080"), "server url for install snippets")
	plain := fs.Bool("plain", false, "print only the id.secret token (for scripts)")
	_ = fs.Parse(rest)

	store, err := server.NewTokenStore(*dataDir)
	if err != nil {
		log.Fatalf("[token] %v", err)
	}
	switch cmd {
	case "create", "new":
		tok, tokenString, err := store.Create(*name, *id)
		if err != nil {
			log.Fatalf("[token] %v", err)
		}
		if *plain {
			fmt.Println(tokenString)
			return
		}
		base := strings.TrimRight(*url, "/")
		fmt.Printf(`created agent key

  id     : %s
  label  : %s
  token  : %s

Keep the token secret — it is only printed once.

Agent:
  server_info-agent -server %s -token '%s'

Linux one-liner:
  curl -fsSL %s/download/install.sh -o install.sh && sudo bash install.sh --mode agent --server %s --token '%s'

Windows (PowerShell as Administrator):
  iwr %s/download/install.ps1 -OutFile install.ps1
  powershell -ExecutionPolicy Bypass -File .\install.ps1 -Mode agent -ServerUrl %s -Token '%s'
`, tok.ID, tok.Label, tokenString, base, tokenString, base, base, tokenString, base, base, tokenString)
	case "list", "ls":
		tokens := store.List()
		if len(tokens) == 0 {
			fmt.Println("no agent keys yet")
			return
		}
		fmt.Printf("%-20s %-24s %-20s %s\n", "ID", "LABEL", "CREATED", "NODES")
		for _, t := range tokens {
			nodes := strings.Join(t.Nodes, ",")
			if nodes == "" {
				nodes = "-"
			}
			fmt.Printf("%-20s %-24s %-20s %s\n", t.ID, t.Label, t.Created.Format(time.RFC3339), nodes)
		}
	case "reset":
		if *id == "" {
			log.Fatal("[token] -id is required")
		}
		if err := store.ResetNodes(*id); err != nil {
			log.Fatalf("[token] %v", err)
		}
		fmt.Printf("node binding for key %q cleared\n", *id)
	case "delete", "rm":
		if *id == "" {
			log.Fatal("[token] -id is required")
		}
		if err := store.Delete(*id); err != nil {
			log.Fatalf("[token] %v", err)
		}
		fmt.Printf("key %q deleted\n", *id)
	default:
		log.Fatalf("[token] unknown command %q (use create|list|reset|delete)", cmd)
	}
}

func envStr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func envDuration(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

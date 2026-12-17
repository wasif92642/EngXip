// Command engxip runs the PBX.
package main

import (
	"context"
	"errors"
	"flag"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	engxipapi "engxip/api"
	"engxip/internal/api"
	"engxip/internal/config"
	"engxip/internal/events"
	"engxip/internal/pbx"
	"engxip/internal/store"
	"engxip/web"
)

func main() {
	configPath := flag.String("config", "engxip.yaml", "path to the configuration file")
	debug := flag.Bool("debug", false, "log call events")
	pprofAddr := flag.String("pprof", "", "serve Go profiles on this loopback address, e.g. 127.0.0.1:6060 (off by default)")
	flag.Parse()

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))

	if *pprofAddr != "" {
		if err := servePprof(*pprofAddr); err != nil {
			slog.Error(err.Error())
			os.Exit(1)
		}
	}
	if err := run(*configPath); err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}
}

func run(configPath string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(cfg.DataDir, "state.json"))
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	bus := events.New()
	for _, w := range cfg.Webhooks {
		go bus.Webhook(ctx, w.URL, w.Secret)
	}
	p := pbx.New(cfg, st, bus)
	if err := p.Start(ctx); err != nil {
		return err
	}

	site, err := fs.Sub(web.Files, "static")
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              cfg.API.Listen,
		Handler:           api.Handler(p, cfg.API.Key, site, engxipapi.OpenAPI),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(c)
	}()
	slog.Info("Engxip running", "api", cfg.API.Listen, "sip_udp", cfg.SIP.UDP, "sip_ws", cfg.SIP.WS, "data", cfg.DataDir)
	if cfg.API.Cert != "" {
		err = srv.ListenAndServeTLS(cfg.API.Cert, cfg.API.CertK)
	} else {
		err = srv.ListenAndServe()
	}
	if errors.Is(err, http.ErrServerClosed) {
		time.Sleep(500 * time.Millisecond) // let trunks unregister
		return nil
	}
	return err
}

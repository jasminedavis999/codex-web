package main

import (
	"embed"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
)

//go:embed web
var webFS embed.FS

func main() {
	logger := log.New(os.Stdout, "codex-web ", log.LstdFlags)

	cfg, err := loadConfig()
	if err != nil {
		logger.Fatalf("failed to load config: %v", err)
	}

	staticFS, err := fs.Sub(webFS, "web/assets")
	if err != nil {
		logger.Fatalf("failed to prepare static assets: %v", err)
	}

	app, err := newApp(cfg, logger, staticFS)
	if err != nil {
		logger.Fatalf("failed to initialize app: %v", err)
	}

	server := &http.Server{
		Addr:    cfg.ListenAddr,
		Handler: app.routes(),
	}

	logger.Printf("listening on %s", cfg.ListenAddr)
	logger.Printf("default dir: %s", cfg.DefaultDir)
	logger.Printf("browse root: %s", cfg.BrowseRoot)

	if cfg.DefaultUser != "" {
		logger.Printf("unchecked sessions will run as %s", cfg.DefaultUser)
	} else if os.Geteuid() == 0 {
		logger.Printf("server is running as root; set CODEX_RUN_USER if unchecked sessions should use a non-root account")
	}

	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Fatalf("server failed: %v", err)
	}
}

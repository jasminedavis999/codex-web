package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/gorilla/websocket"
)

const defaultScrollbackBytes = 2 * 1024 * 1024

type config struct {
	ListenAddr      string
	BrowseRoot      string
	DefaultDir      string
	DefaultUser     string
	ScrollbackBytes int
}

type app struct {
	logger     *log.Logger
	staticFS   fs.FS
	manager    *sessionManager
	browseRoot string
	defaultDir string
	wsUpgrader websocket.Upgrader
}

type directoryEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type directoryResponse struct {
	Path    string           `json:"path"`
	Parent  string           `json:"parent,omitempty"`
	Entries []directoryEntry `json:"entries"`
}

type createSessionRequest struct {
	Dir    string `json:"dir"`
	AsRoot bool   `json:"as_root"`
}

func loadConfig() (config, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return config{}, err
	}

	browseRoot, err := cleanAbsPath(valueOrDefault("CODEX_BROWSE_ROOT", string(os.PathSeparator)))
	if err != nil {
		return config{}, fmt.Errorf("resolve CODEX_BROWSE_ROOT: %w", err)
	}

	defaultDir, err := cleanAbsPath(valueOrDefault("CODEX_DEFAULT_DIR", cwd))
	if err != nil {
		return config{}, fmt.Errorf("resolve CODEX_DEFAULT_DIR: %w", err)
	}

	if !pathWithinRoot(browseRoot, defaultDir) {
		defaultDir = browseRoot
	}

	return config{
		ListenAddr:      valueOrDefault("LISTEN_ADDR", ":8080"),
		BrowseRoot:      browseRoot,
		DefaultDir:      defaultDir,
		DefaultUser:     resolveDefaultUser(),
		ScrollbackBytes: intEnvOrDefault("CODEX_SCROLLBACK_BYTES", defaultScrollbackBytes),
	}, nil
}

func newApp(cfg config, logger *log.Logger, staticFS fs.FS) (*app, error) {
	codexPath, err := exec.LookPath("codex")
	if err != nil {
		return nil, fmt.Errorf("locate codex binary: %w", err)
	}

	if cfg.DefaultUser != "" {
		if _, err := user.Lookup(cfg.DefaultUser); err != nil {
			return nil, fmt.Errorf("lookup CODEX_RUN_USER %q: %w", cfg.DefaultUser, err)
		}
	}

	return &app{
		logger:     logger,
		staticFS:   staticFS,
		manager:    newSessionManager(logger, codexPath, cfg.DefaultUser, cfg.ScrollbackBytes),
		browseRoot: cfg.BrowseRoot,
		defaultDir: cfg.DefaultDir,
		wsUpgrader: websocket.Upgrader{
			CheckOrigin: func(*http.Request) bool {
				return true
			},
		},
	}, nil
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", a.serveIndex)
	mux.Handle("/assets/", http.StripPrefix("/assets/", http.FileServer(http.FS(a.staticFS))))
	mux.HandleFunc("/api/directories", a.handleDirectories)
	mux.HandleFunc("/api/sessions", a.handleSessions)
	mux.HandleFunc("/api/sessions/", a.handleSessionByID)
	return mux
}

func (a *app) serveIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	page, err := fs.ReadFile(webFS, "web/index.html")
	if err != nil {
		http.Error(w, "failed to load page", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(page)
}

func (a *app) handleDirectories(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}

	dir, err := a.resolveExistingDirectory(r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	entries, err := a.listDirectories(dir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	response := directoryResponse{
		Path:    dir,
		Parent:  parentPath(a.browseRoot, dir),
		Entries: entries,
	}

	writeJSON(w, http.StatusOK, response)
}

func (a *app) handleSessions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"sessions": a.manager.List(),
		})
	case http.MethodPost:
		var request createSessionRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}

		dir, err := a.resolveExistingDirectory(request.Dir)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}

		info, err := a.manager.Create(dir, request.AsRoot)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}

		writeJSON(w, http.StatusCreated, info)
	default:
		writeMethodNotAllowed(w, http.MethodGet, http.MethodPost)
	}
}

func (a *app) handleSessionByID(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/sessions/"), "/")
	if trimmed == "" {
		http.NotFound(w, r)
		return
	}

	parts := strings.Split(trimmed, "/")
	id := parts[0]

	if len(parts) == 1 {
		if r.Method != http.MethodDelete {
			writeMethodNotAllowed(w, http.MethodDelete)
			return
		}

		if !a.manager.Remove(id) {
			http.NotFound(w, r)
			return
		}

		w.WriteHeader(http.StatusNoContent)
		return
	}

	if len(parts) == 2 && parts[1] == "ws" {
		if r.Method != http.MethodGet {
			writeMethodNotAllowed(w, http.MethodGet)
			return
		}

		session, ok := a.manager.Get(id)
		if !ok {
			http.NotFound(w, r)
			return
		}

		conn, err := a.wsUpgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}

		session.Attach(conn, a.logger)
		return
	}

	http.NotFound(w, r)
}

func (a *app) resolveExistingDirectory(requested string) (string, error) {
	resolved, err := a.resolvePath(requested)
	if err != nil {
		return "", err
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}

	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", resolved)
	}

	return resolved, nil
}

func (a *app) resolvePath(requested string) (string, error) {
	target := strings.TrimSpace(requested)
	if target == "" {
		target = a.defaultDir
	}

	if !filepath.IsAbs(target) {
		target = filepath.Join(a.browseRoot, target)
	}

	resolved, err := cleanAbsPath(target)
	if err != nil {
		return "", err
	}

	if !pathWithinRoot(a.browseRoot, resolved) {
		return "", fmt.Errorf("path %s is outside browse root %s", resolved, a.browseRoot)
	}

	return resolved, nil
}

func (a *app) listDirectories(dir string) ([]directoryEntry, error) {
	items, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	entries := make([]directoryEntry, 0, len(items))
	for _, item := range items {
		if !item.IsDir() {
			continue
		}

		entries = append(entries, directoryEntry{
			Name: item.Name(),
			Path: filepath.Join(dir, item.Name()),
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		left := strings.ToLower(entries[i].Name)
		right := strings.ToLower(entries[j].Name)
		if left == right {
			return entries[i].Name < entries[j].Name
		}

		return left < right
	})

	return entries, nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{
		"error": message,
	})
}

func writeMethodNotAllowed(w http.ResponseWriter, methods ...string) {
	w.Header().Set("Allow", strings.Join(methods, ", "))
	writeError(w, http.StatusMethodNotAllowed, "method not allowed")
}

func cleanAbsPath(value string) (string, error) {
	abs, err := filepath.Abs(value)
	if err != nil {
		return "", err
	}

	return filepath.Clean(abs), nil
}

func pathWithinRoot(root, target string) bool {
	if root == string(os.PathSeparator) {
		return true
	}

	relative, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}

	return relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator))
}

func parentPath(root, current string) string {
	if current == root || current == string(os.PathSeparator) {
		return ""
	}

	parent := filepath.Dir(current)
	if parent == current {
		return ""
	}

	if !pathWithinRoot(root, parent) {
		return ""
	}

	return parent
}

func intEnvOrDefault(key string, fallback int) int {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}

	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return fallback
	}

	return parsed
}

func resolveDefaultUser() string {
	candidate := strings.TrimSpace(os.Getenv("CODEX_RUN_USER"))
	if candidate != "" && candidate != "root" {
		return candidate
	}

	sudoUser := strings.TrimSpace(os.Getenv("SUDO_USER"))
	if sudoUser != "" && sudoUser != "root" {
		return sudoUser
	}

	return ""
}

func valueOrDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}

	return fallback
}

package web

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yan5xu/memex/internal/app"
	"github.com/yan5xu/memex/internal/showcase"
	"github.com/yan5xu/memex/internal/store"
)

//go:embed dist/*
var embeddedDist embed.FS

type Server struct {
	Root     string
	Addr     string
	ReadOnly bool
}

type RunRequest struct {
	Argv  []string `json:"argv"`
	Vault string   `json:"vault,omitempty"`
	Stdin *string  `json:"stdin,omitempty"`
}

type plantUMLRequest struct {
	Source string `json:"source"`
}

func (s Server) ListenAndServe() error {
	if s.Addr == "" {
		s.Addr = "127.0.0.1:8765"
	}
	root, err := filepath.Abs(s.Root)
	if err != nil {
		return err
	}
	s.Root = root
	fmt.Printf("Memex web listening on http://%s\nDefault vault: %s\n", s.Addr, s.Root)
	return http.ListenAndServe(s.Addr, s.routes())
}

func (s Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/run", s.runHandler())
	mux.HandleFunc("/api/info", s.infoHandler())
	mux.HandleFunc("/api/assets", s.assetUploadHandler())
	mux.HandleFunc("/api/file", s.vaultFileHandler())
	if !s.ReadOnly {
		mux.HandleFunc("/api/plantuml", plantUMLHandler)
	}
	mux.Handle("/", staticHandler())
	return mux
}

func (s Server) runHandler() http.HandlerFunc {
	runner := app.NewRunner(s.Root)
	runner.ReadOnly = s.ReadOnly
	locks := &vaultLocks{locks: make(map[string]*sync.Mutex)}
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req RunRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, app.Fail("bad_request", err.Error()))
			return
		}
		if s.ReadOnly && !sameVault(req.Vault, s.Root) {
			writeErrorJSON(w, http.StatusForbidden, "read_only", "read-only mode only allows the default vault")
			return
		}
		if s.ReadOnly && !readOnlyCommand(req.Argv) {
			writeErrorJSON(w, http.StatusForbidden, "read_only", "read-only mode does not allow this command")
			return
		}
		reqRunner := runner
		if req.Vault != "" && !sameVault(req.Vault, s.Root) {
			reqRunner = app.NewRunner(req.Vault)
		}
		if req.Stdin != nil {
			reqRunner.Stdin = strings.NewReader(*req.Stdin)
		}
		unlock := locks.lock(reqRunner.Root)
		defer unlock()
		result := reqRunner.Run(context.Background(), req.Argv)
		writeJSON(w, result)
	}
}

func (s Server) infoHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		root, err := filepath.Abs(s.Root)
		if err != nil {
			writeJSON(w, app.Fail("path_failed", err.Error()))
			return
		}
		info, statErr := os.Stat(filepath.Join(root, store.DBPath))
		showcaseRoot, showcaseErr := showcase.DefaultRoot()
		showcaseInfo, showcaseStatErr := os.Stat(filepath.Join(showcaseRoot, store.DBPath))
		writeJSON(w, app.OK(map[string]any{
			"product":               "Memex",
			"default_vault":         root,
			"vault_exists":          statErr == nil && !info.IsDir(),
			"showcase_vault":        showcaseRoot,
			"showcase_exists":       showcaseErr == nil && showcaseStatErr == nil && !showcaseInfo.IsDir(),
			"showcase_start_object": "workspace.memex",
			"read_only":             s.ReadOnly,
		}))
	}
}

func plantUMLHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req plantUMLRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
		writeJSON(w, app.Fail("bad_request", err.Error()))
		return
	}
	svg, err := renderPlantUMLSVG(r.Context(), req.Source)
	if err != nil {
		writeJSON(w, app.Fail("plantuml_failed", err.Error()))
		return
	}
	writeJSON(w, app.OK(map[string]string{"svg": svg}))
}

func renderPlantUMLSVG(parent context.Context, source string) (string, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		return "", fmt.Errorf("PlantUML source is required")
	}
	if len(source) > 200<<10 {
		return "", fmt.Errorf("PlantUML source is too large")
	}
	bin := strings.TrimSpace(os.Getenv("PLANTUML_BIN"))
	if bin == "" {
		bin = "plantuml"
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-tsvg", "-pipe")
	cmd.Stdin = strings.NewReader(source)
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("PlantUML render timed out")
	}
	if err != nil {
		message := strings.TrimSpace(string(out))
		if message == "" {
			message = err.Error()
		}
		return "", fmt.Errorf("%s", message)
	}
	svg := strings.TrimSpace(string(out))
	start := strings.Index(svg, "<svg")
	if start < 0 {
		return "", fmt.Errorf("PlantUML did not return SVG")
	}
	return svg[start:], nil
}

func (s Server) assetUploadHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if s.ReadOnly {
			writeErrorJSON(w, http.StatusForbidden, "read_only", "read-only mode does not allow asset uploads")
			return
		}
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			writeJSON(w, app.Fail("bad_request", err.Error()))
			return
		}
		root := s.Root
		if vault := strings.TrimSpace(r.FormValue("vault")); vault != "" {
			root = vault
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			writeJSON(w, app.Fail("bad_request", "file is required"))
			return
		}
		defer file.Close()
		asset, err := store.ImportAsset(root, file, header.Filename)
		if err != nil {
			writeJSON(w, app.Fail("write_failed", err.Error()))
			return
		}
		writeJSON(w, app.OK(asset))
	}
}

func (s Server) vaultFileHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		root := s.Root
		if vault := strings.TrimSpace(r.URL.Query().Get("vault")); vault != "" {
			if s.ReadOnly && !sameVault(vault, s.Root) {
				writeErrorJSON(w, http.StatusForbidden, "read_only", "read-only mode only allows the default vault")
				return
			}
			root = vault
		}
		target := strings.TrimSpace(r.URL.Query().Get("path"))
		if target == "" || isRemoteAsset(target) {
			http.NotFound(w, r)
			return
		}
		for _, candidate := range vaultFileCandidates(root, r.URL.Query().Get("base"), target) {
			info, err := os.Stat(candidate)
			if err == nil && !info.IsDir() {
				http.ServeFile(w, r, candidate)
				return
			}
		}
		http.NotFound(w, r)
	}
}

func vaultFileCandidates(root, base, target string) []string {
	target = cleanVaultPath(target)
	base = cleanVaultPath(base)
	var candidates []string
	if base != "" {
		if joined, ok := safeVaultJoin(root, filepath.Dir(base), target); ok {
			candidates = append(candidates, joined)
		}
	}
	if joined, ok := safeVaultJoin(root, target); ok {
		candidates = append(candidates, joined)
	}
	return candidates
}

func cleanVaultPath(value string) string {
	value = strings.ReplaceAll(value, "\\", "/")
	return strings.TrimLeft(value, "/")
}

func safeVaultJoin(root string, parts ...string) (string, bool) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", false
	}
	joinedParts := append([]string{absRoot}, parts...)
	target, err := filepath.Abs(filepath.Join(joinedParts...))
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(absRoot, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", false
	}
	return target, true
}

func isRemoteAsset(value string) bool {
	lower := strings.ToLower(value)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "data:") || strings.HasPrefix(lower, "blob:")
}

type vaultLocks struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func (v *vaultLocks) lock(root string) func() {
	v.mu.Lock()
	lock, ok := v.locks[root]
	if !ok {
		lock = &sync.Mutex{}
		v.locks[root] = lock
	}
	v.mu.Unlock()
	lock.Lock()
	return lock.Unlock
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeErrorJSON(w http.ResponseWriter, status int, kind, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(app.Fail(kind, message))
}

func sameVault(candidate, root string) bool {
	if strings.TrimSpace(candidate) == "" {
		return true
	}
	candidateAbs, candidateErr := filepath.Abs(candidate)
	rootAbs, rootErr := filepath.Abs(root)
	return candidateErr == nil && rootErr == nil && candidateAbs == rootAbs
}

func readOnlyCommand(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	switch argv[0] {
	case "status", "get", "query", "links", "backlinks", "issues":
		return true
	case "vault":
		return len(argv) == 2 && argv[1] == "info"
	case "type":
		return len(argv) >= 1 && (len(argv) == 1 || argv[1] == "list" || argv[1] == "show")
	case "field":
		return len(argv) >= 2 && argv[1] == "list"
	case "object":
		return len(argv) >= 2 && (argv[1] == "get" || argv[1] == "list")
	case "graph":
		if len(argv) < 2 {
			return false
		}
		switch argv[1] {
		case "export", "query":
			return true
		case "views":
			return len(argv) == 2 || (len(argv) == 3 && argv[2] == "list")
		case "view":
			return len(argv) >= 3 && argv[2] == "validate"
		default:
			return false
		}
	case "body":
		return len(argv) >= 2 && argv[1] == "path"
	default:
		return false
	}
}

func staticHandler() http.Handler {
	dist, err := fs.Sub(embeddedDist, "dist")
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		})
	}
	fileServer := http.FileServer(http.FS(dist))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			fileServer.ServeHTTP(w, r)
			return
		}
		r.URL.Path = "/"
		fileServer.ServeHTTP(w, r)
	})
}

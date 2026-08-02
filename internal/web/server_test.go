package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yan5xu/memex/internal/app"
	"github.com/yan5xu/memex/internal/store"
)

func TestStaticHandlerRejectsPOST(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/retired-api", strings.NewReader(`{}`))
	res := httptest.NewRecorder()

	staticHandler().ServeHTTP(res, req)

	if res.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusMethodNotAllowed)
	}
}

func TestInfoHandlerReturnsAbsoluteDefaultVault(t *testing.T) {
	root := t.TempDir()
	showcaseRoot := filepath.Join(t.TempDir(), "showcase")
	t.Setenv("MEMEX_SHOWCASE_VAULT", showcaseRoot)
	showcaseStore, err := store.Init(showcaseRoot)
	if err != nil {
		t.Fatal(err)
	}
	_ = showcaseStore.Close()
	s, err := store.Init(root)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	req := httptest.NewRequest(http.MethodGet, "/api/info", nil)
	res := httptest.NewRecorder()
	Server{Root: root}.infoHandler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d", res.Code)
	}
	var result app.Result
	if err := json.NewDecoder(res.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if !result.OK {
		t.Fatalf("result = %+v", result)
	}
	data, ok := result.Data.(map[string]any)
	if !ok {
		t.Fatalf("data = %#v", result.Data)
	}
	if data["default_vault"] != root || data["vault_exists"] != true || data["showcase_vault"] != showcaseRoot || data["showcase_exists"] != true || data["showcase_start_object"] != "workspace.memex" {
		t.Fatalf("data = %#v", data)
	}
}

func TestReadOnlyServerRejectsWriteCommandsAndExternalVaults(t *testing.T) {
	root := t.TempDir()
	s, err := store.Init(root)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	server := Server{Root: root, ReadOnly: true}
	handler := server.runHandler()
	for _, body := range []string{
		`{"argv":["init"]}`,
		`{"argv":["query","note"],"vault":"/tmp/other-vault"}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/run", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want %d for %s", res.Code, http.StatusForbidden, body)
		}
	}
}

func TestReadOnlyServerRejectsGraphViewWrites(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "memex.graph-views.json")
	original := "{\n  \"version\": 1,\n  \"views\": []\n}\n"
	if err := os.WriteFile(path, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	server := Server{Root: root, ReadOnly: true}
	req := httptest.NewRequest(http.MethodPost, "/api/run", strings.NewReader(`{"argv":["graph","views","write","--stdin"],"stdin":"{\\\"version\\\":1,\\\"views\\\":[]}"}`))
	res := httptest.NewRecorder()
	server.runHandler().ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusForbidden)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != original {
		t.Fatalf("graph views file changed: %q", data)
	}
}

func TestReadOnlyServerReadsStoredIssuesWithoutRevalidation(t *testing.T) {
	root := t.TempDir()
	s, err := store.Init(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateType("note"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddField("note", "name", "text", true, false, nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateObject("note", "note.one", "One", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`DELETE FROM issues`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	server := Server{Root: root, ReadOnly: true}
	handler := server.runHandler()
	for _, argv := range []string{`["issues"]`, `["status"]`} {
		req := httptest.NewRequest(http.MethodPost, "/api/run", strings.NewReader(`{"argv":`+argv+`}`))
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d for %s", res.Code, http.StatusOK, argv)
		}
	}
	readOnlyStore, err := store.OpenReadOnly(root)
	if err != nil {
		t.Fatal(err)
	}
	defer readOnlyStore.Close()
	issues, err := readOnlyStore.Issues()
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 0 {
		t.Fatalf("issues = %#v, want no stored issues", issues)
	}
}

func TestReadOnlyServerDoesNotRegisterPlantUML(t *testing.T) {
	server := Server{Root: t.TempDir(), ReadOnly: true}
	req := httptest.NewRequest(http.MethodPost, "/api/plantuml", strings.NewReader(`{"source":"@startuml\n@enduml"}`))
	res := httptest.NewRecorder()
	server.routes().ServeHTTP(res, req)
	if res.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusMethodNotAllowed)
	}
}

func TestReadOnlyServerAllowsReadCommands(t *testing.T) {
	root := t.TempDir()
	s, err := store.Init(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateType("note"); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	server := Server{Root: root, ReadOnly: true}
	req := httptest.NewRequest(http.MethodPost, "/api/run", strings.NewReader(`{"argv":["type","list"],"vault":"`+root+`"}`))
	res := httptest.NewRecorder()
	server.runHandler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusOK)
	}
	var result app.Result
	if err := json.NewDecoder(res.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if !result.OK {
		t.Fatalf("result = %+v", result)
	}
}

func TestReadOnlyServerRejectsAssetUploads(t *testing.T) {
	root := t.TempDir()
	server := Server{Root: root, ReadOnly: true}
	req := httptest.NewRequest(http.MethodPost, "/api/assets", nil)
	res := httptest.NewRecorder()
	server.assetUploadHandler().ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusForbidden)
	}
}

func TestRenderPlantUMLSVG(t *testing.T) {
	if _, err := exec.LookPath("plantuml"); err != nil {
		t.Skip("plantuml is not installed")
	}
	svg, err := renderPlantUMLSVG(context.Background(), "@startuml\nAlice -> Bob: Hi\n@enduml\n")
	if err != nil {
		t.Fatalf("render PlantUML: %v", err)
	}
	if !strings.Contains(svg, "<svg") || !strings.Contains(svg, "Alice") || !strings.Contains(svg, "Bob") {
		t.Fatalf("unexpected SVG output: %.200s", svg)
	}
}

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SwufeFox/newBeing/desktop/internal/mcp"
	"github.com/SwufeFox/newBeing/desktop/internal/runtimeapi"
	"github.com/SwufeFox/newBeing/desktop/internal/store"
	"github.com/SwufeFox/newBeing/desktop/internal/workstation"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestToolsDiscovery(t *testing.T) {
	var output bytes.Buffer
	if err := listTools(t.Context(), nil, &output, "arbitrage", true); err != nil {
		t.Fatal(err)
	}
	var tools []struct {
		Name        string         `json:"name"`
		InputSchema map[string]any `json:"inputSchema"`
	}
	if err := json.Unmarshal(output.Bytes(), &tools); err != nil {
		t.Fatal(err)
	}
	foundRun, foundImport := false, false
	for _, tool := range tools {
		if !strings.Contains(tool.Name, "arbitrage") {
			t.Errorf("unexpected tool in arbitrage group: %s", tool.Name)
		}
		switch tool.Name {
		case "run_arbitrage_experiment":
			foundRun = true
			properties, _ := tool.InputSchema["properties"].(map[string]any)
			for _, name := range []string{"spec_id", "resume", "stop_after_events", "checkpoint_every"} {
				if _, ok := properties[name]; !ok {
					t.Errorf("run_arbitrage_experiment missing %s", name)
				}
			}
		case "import_arbitrage_dataset":
			foundImport = true
			if tool.InputSchema["type"] != "object" || tool.InputSchema["additionalProperties"] != true {
				t.Errorf("import_arbitrage_dataset schema changed: %v", tool.InputSchema)
			}
		}
	}
	if !foundRun || !foundImport {
		t.Fatal("arbitrage group missing run or import tool")
	}
}

func TestCallTool(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	service := workstation.Service{DB: db}

	var output bytes.Buffer
	if err := callTool(t.Context(), service, nil, &output, "get_workspace_context", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	var workspace struct {
		Mode string `json:"mode"`
	}
	if err := json.Unmarshal(output.Bytes(), &workspace); err != nil || workspace.Mode != "paper" {
		t.Fatalf("unexpected workspace result %s, error %v", output.Bytes(), err)
	}

	output.Reset()
	if err := callTool(t.Context(), service, nil, &output, "import_arbitrage_dataset", json.RawMessage(`{"typo":true}`)); err == nil || !strings.Contains(err.Error(), `unknown field "typo"`) {
		t.Fatalf("expected a readable unknown-field error, got %v", err)
	}
	if output.Len() != 0 {
		t.Fatalf("tool error appeared on stdout: %s", output.Bytes())
	}
}

func TestConnectedTools(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	server := mcp.NewServer(workstation.Service{DB: db})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
	})
	const token = "cli-test"
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer listener.Close()
	remote, err := runtimeapi.NewClient(listener.URL, token)
	if err != nil {
		t.Fatal(err)
	}

	var output bytes.Buffer
	if err := listTools(t.Context(), remote, &output, "alpha", true); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(output.Bytes(), []byte(`"list_alpha_runs"`)) {
		t.Fatal("remote discovery omitted list_alpha_runs")
	}
	output.Reset()
	if err := callTool(t.Context(), workstation.Service{}, remote, &output, "get_workspace_context", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(output.Bytes(), []byte(`"mode":"paper"`)) {
		t.Fatalf("unexpected remote workspace result %s", output.Bytes())
	}
}

package runtimehost

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/runtimeapi"
	"github.com/SwufeFox/newBeing/desktop/internal/store"
	"github.com/SwufeFox/newBeing/desktop/internal/workstation"
)

func TestServeAuthenticatesAndStopsWithParent(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	parent, keepAlive := io.Pipe()
	defer keepAlive.Close()
	announcement, ready := io.Pipe()
	defer announcement.Close()
	const token = "runtime-test-token"
	exited := make(chan error, 1)
	go func() {
		defer ready.Close()
		exited <- Serve(ctx, workstation.Service{DB: db}, "127.0.0.1:0", token, parent, ready)
	}()
	results := make(chan runtimeapi.Ready, 1)
	errs := make(chan error, 1)
	go func() {
		var record runtimeapi.Ready
		if err := json.NewDecoder(announcement).Decode(&record); err != nil {
			errs <- err
			return
		}
		results <- record
	}()
	var record runtimeapi.Ready
	select {
	case record = <-results:
	case err := <-errs:
		t.Fatalf("announced readiness: %v", err)
	case err := <-exited:
		t.Fatalf("Serve exited before readiness: %v", err)
	case <-ctx.Done():
		t.Fatal("runtime did not announce readiness")
	}
	if record.Protocol != runtimeapi.ProtocolVersion {
		t.Fatalf("readiness protocol = %d", record.Protocol)
	}
	client, err := runtimeapi.NewClient(record.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Health(ctx); err != nil {
		t.Fatal(err)
	}
	if activity, err := runtimeapi.Activity.Call(ctx, client, runtimeapi.Empty{}); err != nil || activity.ReplayID != "" {
		t.Fatalf("authenticated activity: %+v, %v", activity, err)
	}

	httpClient := &http.Client{Timeout: 2 * time.Second}
	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
	for _, tc := range []struct {
		name, path, bearer, origin string
		status                     int
	}{
		{"health", runtimeapi.HealthPath, "", "", http.StatusUnauthorized},
		{"control", "/v1/command/workspace-activity", "wrong", "", http.StatusUnauthorized},
		{"mcp", "/mcp", "", "", http.StatusUnauthorized},
		{"mcp foreign origin", "/mcp", token, "https://example.com", http.StatusForbidden},
		{"mcp initialize", "/mcp", token, record.URL, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			method, body := http.MethodGet, ""
			if tc.path == "/mcp" {
				method, body = http.MethodPost, initialize
			}
			req, err := http.NewRequestWithContext(ctx, method, record.URL+tc.path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			if tc.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+tc.bearer)
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			resp, err := httpClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.status {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
				t.Fatalf("status = %d, want %d: %s", resp.StatusCode, tc.status, body)
			}
		})
	}
	if err := keepAlive.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("runtime did not exit at parent EOF")
	}
	if err := client.Health(ctx); err == nil {
		t.Fatal("runtime answered health after shutdown")
	}
}

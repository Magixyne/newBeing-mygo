package runtimehost

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/mcp"
	"github.com/SwufeFox/newBeing/desktop/internal/runtimeapi"
	"github.com/SwufeFox/newBeing/desktop/internal/workstation"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCP imports carry JSON-RPC framing around a dataset of up to 128 MiB.
const maxMCPRequestBytes = 129 << 20

// Serve announces a listening runtime before serving requests. When present,
// parent is a dedicated liveness pipe and Serve closes it on return if possible.
func Serve(ctx context.Context, service workstation.Service, address, token string, parent io.Reader, ready io.Writer) error {
	return serve(ctx, service, address, token, parent, ready, false)
}

// ServeExecution serves authenticated market and Paper commands on loopback.
func ServeExecution(ctx context.Context, service workstation.Service, address, token string, parent io.Reader, ready io.Writer) error {
	return serve(ctx, service, address, token, parent, ready, true)
}

func serve(ctx context.Context, service workstation.Service, address, token string, parent io.Reader, ready io.Writer, executionOnly bool) error {
	if parent, ok := parent.(io.Closer); ok {
		defer parent.Close()
	}
	bind, err := netip.ParseAddrPort(address)
	if err != nil || !bind.Addr().IsLoopback() || bind.Addr().Zone() != "" {
		return errors.New("runtime listen address must be a numeric loopback IP and port")
	}
	if err := runtimeapi.ValidateToken(token); err != nil {
		return err
	}
	if ready == nil {
		return errors.New("runtime readiness requires a writer")
	}
	bind = netip.AddrPortFrom(bind.Addr().Unmap(), bind.Port())
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", bind.String())
	if err != nil {
		return fmt.Errorf("listen for runtime requests: %w", err)
	}
	defer listener.Close()
	bound := listener.Addr().(*net.TCPAddr).AddrPort()
	baseURL := "http://" + bound.String()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if parent != nil {
		go func() {
			_, _ = io.Copy(io.Discard, parent)
			cancel()
		}()
	}

	commands := http.NewServeMux()
	bindWorkspace(commands, service)
	mux := http.NewServeMux()
	mux.HandleFunc(runtimeapi.HealthPath, runtimeapi.ServeHealth)
	mux.Handle("/v1/", commands)
	if !executionOnly {
		bindReplayAndDrafts(commands, service)
		bindBacktest(commands, service)
		bindExperiments(commands, service)
		mcpServer := mcp.NewServer(service)
		mcpHTTP := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return mcpServer }, &sdk.StreamableHTTPOptions{
			Stateless:    true,
			JSONResponse: true,
		})
		mux.Handle(runtimeapi.MCPPath, http.MaxBytesHandler(mcpHTTP, maxMCPRequestBytes))
	}
	server := &http.Server{
		Handler:           guard(bound, baseURL, token, mux),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       2 * time.Minute,
		WriteTimeout:      2*time.Minute + 5*time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}

	if err := json.NewEncoder(ready).Encode(runtimeapi.Ready{URL: baseURL, Protocol: runtimeapi.ProtocolVersion}); err != nil {
		return fmt.Errorf("write runtime readiness: %w", err)
	}
	serving := make(chan error, 1)
	go func() { serving <- server.Serve(listener) }()
	select {
	case err := <-serving:
		return err
	case <-ctx.Done():
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
			return fmt.Errorf("shut down runtime: %w", err)
		}
		if err := <-serving; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

func guard(bound netip.AddrPort, origin, token string, next http.Handler) http.Handler {
	secret := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		authorization := r.Header.Values("Authorization")
		if len(authorization) != 1 || !matchesBearer(authorization[0], secret) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			runtimeapi.WriteError(w, http.StatusUnauthorized, "unauthorized", "runtime bearer authentication is required")
			return
		}
		host, err := netip.ParseAddrPort(r.Host)
		if err != nil || host != bound {
			runtimeapi.WriteError(w, http.StatusForbidden, "invalid_host", "runtime requests must use the listening loopback address")
			return
		}
		if origins := r.Header.Values("Origin"); len(origins) != 0 && (len(origins) != 1 || origins[0] != origin) {
			runtimeapi.WriteError(w, http.StatusForbidden, "invalid_origin", "runtime requests must originate at the listening loopback address")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func matchesBearer(header string, secret [sha256.Size]byte) bool {
	scheme, token, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	digest := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(digest[:], secret[:]) == 1
}

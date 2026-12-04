package runtimeapi

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/model"
)

func TestCommandRoundTrip(t *testing.T) {
	type input struct {
		Name string `json:"name"`
	}
	const command Command[input, string] = "round-trip"
	const upload Upload[int64] = "file-upload"
	mux := http.NewServeMux()
	mux.HandleFunc(HealthPath, ServeHealth)
	Bind(mux, command, func(_ context.Context, in input) (string, error) { return in.Name, nil })
	BindUpload(mux, upload, func(_ context.Context, source io.Reader) (int64, error) {
		return io.Copy(io.Discard, source)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client, err := NewClient(server.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Health(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := command.Call(t.Context(), client, input{Name: "market"}); err != nil || got != "market" {
		t.Fatalf("Call = %q, %v", got, err)
	}
	if got, err := upload.Call(t.Context(), client, strings.NewReader("unencoded\x00body")); err != nil || got != 14 {
		t.Fatalf("Upload = %d, %v", got, err)
	}
}

func TestCommandRemoteErrors(t *testing.T) {
	cases := []struct {
		cause  error
		want   error
		status int
	}{
		{model.ErrReplay, model.ErrReplay, http.StatusConflict},
		{model.ErrConflict, model.ErrConflict, http.StatusConflict},
		{model.ErrNoNext, model.ErrNoNext, http.StatusConflict},
		{model.ErrPriceMoved, model.ErrPriceMoved, http.StatusConflict},
		{model.ErrAlphaCorrelation, model.ErrAlphaCorrelation, http.StatusConflict},
		{model.ErrResearchBusy, model.ErrResearchBusy, http.StatusServiceUnavailable},
		{sql.ErrNoRows, ErrNotFound, http.StatusNotFound},
		{context.Canceled, context.Canceled, http.StatusRequestTimeout},
		{context.DeadlineExceeded, context.DeadlineExceeded, http.StatusGatewayTimeout},
	}
	mux := http.NewServeMux()
	for i, tc := range cases {
		command := Command[Empty, Empty](fmt.Sprintf("failure-%d", i))
		Bind(mux, command, func(context.Context, Empty) (Empty, error) {
			return Empty{}, fmt.Errorf("command detail: %w", tc.cause)
		})
	}
	server := httptest.NewServer(mux)
	defer server.Close()
	client, err := NewClient(server.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	for i, tc := range cases {
		t.Run(tc.want.Error(), func(t *testing.T) {
			command := Command[Empty, Empty](fmt.Sprintf("failure-%d", i))
			_, err := command.Call(t.Context(), client, Empty{})
			var remote *RemoteError
			if !errors.Is(err, tc.want) || !errors.As(err, &remote) || remote.StatusCode != tc.status {
				t.Fatalf("Call = %v, want %v with HTTP %d", err, tc.want, tc.status)
			}
			if !strings.HasPrefix(remote.Message, "command detail: ") {
				t.Fatalf("Call message = %q", remote.Message)
			}
		})
	}
}

func TestCommandRequestConstraints(t *testing.T) {
	const command Command[Empty, Empty] = "constraints"
	mux := http.NewServeMux()
	Bind(mux, command, func(context.Context, Empty) (Empty, error) {
		t.Error("invalid request reached the command")
		return Empty{}, nil
	})
	for _, tc := range []struct {
		name, method, contentType, body string
		length                          int64
		status                          int
	}{
		{"method", http.MethodGet, jsonMediaType, "{}", 0, http.StatusMethodNotAllowed},
		{"content type", http.MethodPost, "text/plain", "{}", 0, http.StatusUnsupportedMediaType},
		{"unknown fields", http.MethodPost, jsonMediaType, `{"unexpected":true}`, 0, http.StatusBadRequest},
		{"trailing JSON", http.MethodPost, jsonMediaType, "{}{}", 0, http.StatusBadRequest},
		{"declared size", http.MethodPost, jsonMediaType, "", maxCommandBytes + 1, http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, commandPrefix+string(command), strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			if tc.length != 0 {
				req.ContentLength = tc.length
			}
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, req)
			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", response.Code, tc.status, response.Body)
			}
		})
	}
}

// The predecessor's 95816ee request-limit fix covered declared and streamed bodies.
func TestCommandBodySizeBoundary(t *testing.T) {
	const command Command[Empty, Empty] = "body-boundary"
	for _, length := range []int{maxCommandBytes - 1, maxCommandBytes, maxCommandBytes + 1} {
		for _, knownLength := range []bool{false, true} {
			for _, valid := range []bool{false, true} {
				name := fmt.Sprintf("bytes-%d/declared-%t/valid-%t", length, knownLength, valid)
				t.Run(name, func(t *testing.T) {
					called := false
					mux := http.NewServeMux()
					Bind(mux, command, func(context.Context, Empty) (Empty, error) {
						called = true
						return Empty{}, nil
					})
					end := "{}"
					if !valid {
						end = "{ "
					}
					body := strings.Repeat(" ", length-len(end)) + end
					req := httptest.NewRequest(http.MethodPost, commandPrefix+string(command), strings.NewReader(body))
					req.Header.Set("Content-Type", jsonMediaType)
					if !knownLength {
						req.ContentLength = -1
					}
					resp := httptest.NewRecorder()
					mux.ServeHTTP(resp, req)
					want := http.StatusOK
					if length > maxCommandBytes {
						want = http.StatusRequestEntityTooLarge
					} else if !valid {
						want = http.StatusBadRequest
					}
					if resp.Code != want || called != (want == http.StatusOK) {
						t.Fatalf("status = %d, want %d, handler called = %t: %s", resp.Code, want, called, resp.Body)
					}
				})
			}
		}
	}
}

func TestClientDoesNotFollowRedirect(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("client followed a redirect to another listener")
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	client, err := NewClient(server.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	var response *RemoteError
	if err := client.Health(t.Context()); !errors.As(err, &response) || response.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("Health = %v, want redirect status", err)
	}
	if _, err := NewClient("http://localhost:1234", "test-token"); err == nil {
		t.Fatal("NewClient accepted a hostname")
	}
}

func TestCommandPropagatesCancellation(t *testing.T) {
	const command Command[Empty, Empty] = "cancellable"
	mux := http.NewServeMux()
	entered, stopped := make(chan struct{}), make(chan struct{})
	Bind(mux, command, func(ctx context.Context, _ Empty) (Empty, error) {
		close(entered)
		select {
		case <-ctx.Done():
			close(stopped)
			return Empty{}, ctx.Err()
		case <-time.After(4 * time.Second):
			return Empty{}, errors.New("handler context was not canceled")
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client, err := NewClient(server.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := command.Call(ctx, client, Empty{})
		done <- err
	}()
	select {
	case <-entered:
		cancel()
	case <-ctx.Done():
		t.Fatal("command did not start")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Call = %v, want context.Canceled", err)
	}
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not observe cancellation")
	}
}

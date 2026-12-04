package runtimeapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/model"
)

const (
	ProtocolVersion = 1
	HealthPath      = "/v1/health"
	MCPPath         = "/mcp"

	commandPrefix    = "/v1/command/"
	jsonMediaType    = "application/json"
	uploadMediaType  = "application/octet-stream"
	maxCommandBytes  = 1 << 20
	maxUploadBytes   = 128 << 20
	maxResponseBytes = 128 << 20
	maxErrorBytes    = 64 << 10
	commandTimeout   = 2 * time.Minute
)

// Empty is the input or output of a command with no fields.
type Empty struct{}

// Ready is the daemon's single startup record on stdout.
type Ready struct {
	URL      string `json:"url"`
	Protocol int    `json:"protocol"`
}

type health struct {
	Protocol int `json:"protocol"`
}

// Command names are 1–64 ASCII letters, digits, dots, underscores or hyphens
// and start with a letter or digit. They identify a single POST endpoint.
type Command[I, O any] string

// Upload uses the same command namespace and sends an unencoded byte stream.
type Upload[O any] string

type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// ValidateToken checks the bearer credential syntax used by the daemon and client.
func ValidateToken(token string) error {
	value := strings.TrimRight(token, "=")
	if value == "" || strings.ContainsFunc(value, func(c rune) bool {
		return !alphanumeric(c) && !strings.ContainsRune("-._~+/", c)
	}) {
		return errors.New("a nonempty runtime bearer token is required")
	}
	return nil
}

func NewClient(baseURL, token string) (*Client, error) {
	if err := ValidateToken(token); err != nil {
		return nil, err
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Opaque != "" || u.ForceQuery || u.RawQuery != "" ||
		strings.Contains(baseURL, "#") || u.RawPath != "" || u.Path != "" && u.Path != "/" {
		return nil, errors.New("runtime URL must be an HTTP numeric loopback address with a port")
	}
	addr, err := netip.ParseAddrPort(u.Host)
	if err != nil || addr.Port() == 0 || !addr.Addr().IsLoopback() || addr.Addr().Zone() != "" {
		return nil, errors.New("runtime URL must be an HTTP numeric loopback address with a port")
	}
	addr = netip.AddrPortFrom(addr.Addr().Unmap(), addr.Port())
	return &Client{
		baseURL: "http://" + addr.String(),
		token:   token,
		http: &http.Client{
			Transport: &http.Transport{
				DialContext:            (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
				IdleConnTimeout:        30 * time.Second,
				MaxResponseHeaderBytes: 16 << 10,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Timeout:       commandTimeout,
		},
	}, nil
}

func (c *Client) Health(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var version health
	if err := c.request(ctx, http.MethodGet, HealthPath, "", nil, &version); err != nil {
		return err
	}
	if version.Protocol != ProtocolVersion {
		return fmt.Errorf("runtime protocol %d is incompatible with client protocol %d", version.Protocol, ProtocolVersion)
	}
	return nil
}

// MCPTransport supplies the same authenticated loopback connection to an MCP client.
func (c *Client) MCPTransport() (string, *http.Client) {
	endpoint := c.baseURL + MCPPath
	client := *c.http
	client.Transport = mcpTransport{endpoint: endpoint, token: c.token, next: c.http.Transport}
	return endpoint, &client
}

type mcpTransport struct {
	endpoint string
	token    string
	next     http.RoundTripper
}

func (t mcpTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.String() != t.endpoint {
		return nil, errors.New("MCP request must use the configured runtime endpoint")
	}
	request := req.Clone(req.Context())
	request.Header.Set("Authorization", "Bearer "+t.token)
	return t.next.RoundTrip(request)
}

func (c Command[I, O]) Call(ctx context.Context, client *Client, input I) (out O, err error) {
	path, err := commandPath(string(c))
	if err != nil {
		return out, err
	}
	body, err := json.Marshal(input)
	if err != nil {
		return out, fmt.Errorf("encode runtime command: %w", err)
	}
	if len(body) > maxCommandBytes {
		return out, errors.New("runtime command exceeds 1 MiB")
	}
	err = client.request(ctx, http.MethodPost, path, jsonMediaType, bytes.NewReader(body), &out)
	return out, err
}

func (u Upload[O]) Call(ctx context.Context, client *Client, input io.Reader) (out O, err error) {
	path, err := commandPath(string(u))
	if err != nil {
		return out, err
	}
	if input == nil {
		return out, errors.New("runtime upload requires a reader")
	}
	err = client.request(ctx, http.MethodPost, path, uploadMediaType, io.LimitReader(input, maxUploadBytes+1), &out)
	return out, err
}

func (c *Client) request(ctx context.Context, method, path, contentType string, body io.Reader, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", jsonMediaType)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		failure := &RemoteError{StatusCode: resp.StatusCode}
		if err := decodeResponse(resp.Body, maxErrorBytes, failure); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			return &RemoteError{StatusCode: resp.StatusCode}
		}
		return failure
	}
	if err := decodeResponse(resp.Body, maxResponseBytes, out); err != nil {
		return fmt.Errorf("read runtime response: %w", err)
	}
	return nil
}

func decodeResponse(body io.Reader, limit int64, value any) error {
	bounded := &io.LimitedReader{R: body, N: limit + 1}
	err := decodeJSON(json.NewDecoder(bounded), value)
	if bounded.N == 0 {
		return errors.New("runtime response exceeds its size limit")
	}
	return err
}

func decodeJSON(decoder *json.Decoder, value any) error {
	if err := decoder.Decode(value); err != nil {
		return err
	}
	var extra struct{}
	switch err := decoder.Decode(&extra); err {
	case io.EOF:
		return nil
	case nil:
		return errors.New("expected a single JSON value")
	default:
		return err
	}
}

func alphanumeric(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func commandPath(name string) (string, error) {
	if len(name) == 0 || len(name) > 64 || !alphanumeric(rune(name[0])) || strings.ContainsFunc(name, func(c rune) bool {
		return !alphanumeric(c) && c != '.' && c != '_' && c != '-'
	}) {
		return "", fmt.Errorf("invalid runtime command name %q", name)
	}
	return commandPrefix + name, nil
}

func Bind[I, O any](mux *http.ServeMux, command Command[I, O], call func(context.Context, I) (O, error)) {
	path, err := commandPath(string(command))
	if err != nil {
		panic(err)
	}
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		body := commandBody(w, r, jsonMediaType, maxCommandBytes)
		if body == nil {
			return
		}
		defer body.Close()
		ctx, cancel := context.WithTimeout(r.Context(), commandTimeout)
		defer cancel()
		var input I
		decoder := json.NewDecoder(body)
		decoder.DisallowUnknownFields()
		if err := decodeJSON(decoder, &input); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				writeRequestTooLarge(w)
				return
			}
			WriteError(w, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
		output, err := call(ctx, input)
		writeResult(w, output, err)
	})
}

// BindUpload registers a raw upload whose callback reads through EOF before
// committing data. MaxBytesReader consumes at most one byte beyond the limit.
func BindUpload[O any](mux *http.ServeMux, upload Upload[O], call func(context.Context, io.Reader) (O, error)) {
	path, err := commandPath(string(upload))
	if err != nil {
		panic(err)
	}
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		body := commandBody(w, r, uploadMediaType, maxUploadBytes)
		if body == nil {
			return
		}
		defer body.Close()
		ctx, cancel := context.WithTimeout(r.Context(), commandTimeout)
		defer cancel()
		source := &uploadReader{Reader: body}
		output, err := call(ctx, source)
		if source.exceeded {
			writeRequestTooLarge(w)
			return
		}
		writeResult(w, output, err)
	})
}

type uploadReader struct {
	io.Reader
	exceeded bool
}

func (r *uploadReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		r.exceeded = true
	}
	return n, err
}

func commandBody(w http.ResponseWriter, r *http.Request, contentType string, limit int64) io.ReadCloser {
	if !allowMethod(w, r, http.MethodPost) {
		return nil
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != contentType {
		WriteError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "expected "+contentType)
		return nil
	}
	if r.ContentLength > limit {
		writeRequestTooLarge(w)
		return nil
	}
	return http.MaxBytesReader(w, r.Body, limit)
}

func allowMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	WriteError(w, http.StatusMethodNotAllowed, "method_not_allowed", "expected "+method)
	return false
}

func ServeHealth(w http.ResponseWriter, r *http.Request) {
	if allowMethod(w, r, http.MethodGet) {
		w.Header().Set("Content-Type", jsonMediaType)
		_ = json.NewEncoder(w).Encode(health{Protocol: ProtocolVersion})
	}
}

// ErrNotFound denotes an absent record, independent of the runtime's storage.
var ErrNotFound = errors.New("runtime record not found")

// RemoteError preserves the HTTP status and identifies supported domain errors.
type RemoteError struct {
	StatusCode int    `json:"-"`
	Code       string `json:"code"`
	Message    string `json:"message"`
}

func (e *RemoteError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("runtime HTTP %d %s", e.StatusCode, http.StatusText(e.StatusCode))
}

func (e *RemoteError) Unwrap() error {
	for _, kind := range errorKinds {
		if e.Code == kind.code {
			return kind.cause
		}
	}
	return nil
}

var errorKinds = [...]struct {
	cause  error
	code   string
	status int
}{
	{model.ErrReplay, "replay", http.StatusConflict},
	{model.ErrConflict, "conflict", http.StatusConflict},
	{model.ErrNoNext, "no_next", http.StatusConflict},
	{model.ErrPriceMoved, "price_moved", http.StatusConflict},
	{model.ErrAlphaCorrelation, "alpha_correlation", http.StatusConflict},
	{model.ErrResearchBusy, "research_busy", http.StatusServiceUnavailable},
	{ErrNotFound, "not_found", http.StatusNotFound},
	{context.Canceled, "canceled", http.StatusRequestTimeout},
	{context.DeadlineExceeded, "deadline_exceeded", http.StatusGatewayTimeout},
}

func writeResult(w http.ResponseWriter, result any, err error) {
	if err == nil {
		w.Header().Set("Content-Type", jsonMediaType)
		stream := &responseStream{ResponseWriter: w, remaining: maxResponseBytes}
		if err := json.NewEncoder(stream).Encode(result); err != nil && !stream.started {
			WriteError(w, http.StatusInternalServerError, "response_failed", err.Error())
		}
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		WriteError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	for _, kind := range errorKinds {
		if errors.Is(err, kind.cause) {
			WriteError(w, kind.status, kind.code, err.Error())
			return
		}
	}
	WriteError(w, http.StatusInternalServerError, "command_failed", err.Error())
}

type responseStream struct {
	http.ResponseWriter
	started   bool
	remaining int
}

func (w *responseStream) Write(p []byte) (int, error) {
	if len(p) > w.remaining {
		return 0, errors.New("runtime response exceeds its size limit")
	}
	w.started = true
	n, err := w.ResponseWriter.Write(p)
	w.remaining -= n
	return n, err
}

func writeRequestTooLarge(w http.ResponseWriter) {
	WriteError(w, http.StatusRequestEntityTooLarge, "request_too_large", "runtime request exceeds its size limit")
}

func WriteError(w http.ResponseWriter, status int, code, message string) {
	if len(message) > 4096 {
		message = message[:4096] + "…"
	}
	w.Header().Set("Content-Type", jsonMediaType)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(RemoteError{Code: code, Message: message})
}

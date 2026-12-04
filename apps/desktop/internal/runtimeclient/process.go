package runtimeclient

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/runtimeapi"
)

const (
	startupTimeout = 15 * time.Second
	gracePeriod    = 6 * time.Second
	killWait       = time.Second
)

// Process owns a runtime child. Close releases the child's liveness pipe and
// waits for it to exit.
type Process struct {
	Client *runtimeapi.Client

	cmd       *exec.Cmd
	parent    io.Closer
	done      chan struct{}
	waitErr   error
	closeOnce sync.Once
	closeErr  error
}

// Start launches the requested runtime or the sibling newbeing-runtime binary.
// Its context bounds startup. The caller owns the returned process until Close.
func Start(ctx context.Context, path string) (*Process, error) {
	ctx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if path == "" {
		executable, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("locate the newbeing binary: %w", err)
		}
		name := "newbeing-runtime"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		path = filepath.Join(filepath.Dir(executable), name)
	}

	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return nil, fmt.Errorf("create runtime bearer token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(secret[:])
	cmd := exec.Command(path, "serve", "--listen", "127.0.0.1:0", "--parent")
	cmd.Env = append(os.Environ(), "NEWBEING_RUNTIME_TOKEN="+token)
	cmd.Stderr = os.Stderr
	parent, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("open runtime liveness pipe: %w", err)
	}
	stdout, ready, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("open runtime readiness pipe: %w", err)
	}
	cmd.Stdout = ready
	err = cmd.Start()
	_ = ready.Close()
	if err != nil {
		_ = stdout.Close()
		_ = parent.Close()
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound) {
			return nil, fmt.Errorf("install newbeing-runtime beside newbeing or configure its executable path: %w", err)
		}
		return nil, fmt.Errorf("start newbeing-runtime: %w", err)
	}

	process := &Process{cmd: cmd, parent: parent, done: make(chan struct{})}
	go func() {
		process.waitErr = cmd.Wait()
		close(process.done)
	}()
	client, err := waitReady(ctx, stdout, token)
	_ = stdout.Close()
	if err != nil {
		return nil, errors.Join(err, process.Close())
	}
	process.Client = client
	return process, nil
}

func waitReady(ctx context.Context, stdout io.Reader, token string) (*runtimeapi.Client, error) {
	type announcement struct {
		ready runtimeapi.Ready
		err   error
	}
	announced := make(chan announcement, 1)
	go func() {
		line, err := bufio.NewReaderSize(stdout, 4096).ReadSlice('\n')
		var ready runtimeapi.Ready
		if err == nil {
			err = json.Unmarshal(line, &ready)
		}
		announced <- announcement{ready: ready, err: err}
	}()
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for newbeing-runtime readiness: %w", ctx.Err())
	case result := <-announced:
		if result.err != nil {
			return nil, fmt.Errorf("read newbeing-runtime readiness: %w", result.err)
		}
		if result.ready.Protocol != runtimeapi.ProtocolVersion {
			return nil, fmt.Errorf("newbeing-runtime announced protocol %d, expected %d", result.ready.Protocol, runtimeapi.ProtocolVersion)
		}
		client, err := runtimeapi.NewClient(result.ready.URL, token)
		if err != nil {
			return nil, fmt.Errorf("read newbeing-runtime address: %w", err)
		}
		if err := client.Health(ctx); err != nil {
			return nil, fmt.Errorf("check newbeing-runtime health: %w", err)
		}
		return client, nil
	}
}

func (p *Process) Close() error {
	p.closeOnce.Do(func() {
		_ = p.parent.Close()
		grace := time.NewTimer(gracePeriod)
		defer grace.Stop()
		select {
		case <-p.done:
			if p.waitErr != nil {
				p.closeErr = fmt.Errorf("newbeing-runtime exited: %w", p.waitErr)
			}
			return
		case <-grace.C:
		}

		if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			p.closeErr = fmt.Errorf("terminate newbeing-runtime: %w", err)
			return
		}
		reaped := time.NewTimer(killWait)
		defer reaped.Stop()
		select {
		case <-p.done:
			p.closeErr = errors.New("newbeing-runtime exceeded its shutdown deadline")
		case <-reaped.C:
			p.closeErr = errors.New("newbeing-runtime did not exit after termination")
		}
	})
	return p.closeErr
}

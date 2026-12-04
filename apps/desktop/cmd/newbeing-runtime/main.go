package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/market"
	"github.com/SwufeFox/newBeing/desktop/internal/mcp"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/SwufeFox/newBeing/desktop/internal/runtimeapi"
	"github.com/SwufeFox/newBeing/desktop/internal/runtimehost"
	"github.com/SwufeFox/newBeing/desktop/internal/store"
	"github.com/SwufeFox/newBeing/desktop/internal/workstation"
)

const usage = `Usage
  newbeing-runtime serve [--listen 127.0.0.1:0] [--parent] [--execution-only | --research-workers N]
  newbeing-runtime mcp [--research-workers N]
  newbeing-runtime tools [--json] [alpha|arbitrage]
  newbeing-runtime call TOOL [JSON_FILE|-]
  newbeing-runtime import alpha|arbitrage FILE

serve starts the local HTTP runtime and writes its address as JSON. The default
listen address uses an available loopback port. Set NEWBEING_RUNTIME_TOKEN for
bearer authentication. With --parent, closing stdin shuts down the runtime.
With --execution-only, serve exposes market and Paper commands on /v1/ and
omits Replay mutations, draft commands, research and MCP.
mcp serves the same tools over stdio.
tools lists tool names, descriptions and input schemas. With --json it emits
an array of MCP tool definitions. Use a group to filter the list.
call reads a single JSON object from a file or, with -, stdin. With no file it
uses {}. The tool result is JSON on stdout. Errors go to stderr.
import reads a raw AlphaLab panel or an arbitrage capture with events and
optional instruments, then prints the frozen dataset metadata as JSON.

Set NEWBEING_RUNTIME_URL to use the running daemon for tools, call and import.
Use the daemon's loopback address and set NEWBEING_RUNTIME_TOKEN to match.
NEWBEING_DATA_DIR selects the directory containing newbeing-v2.sqlite. It
otherwise uses newBeing in the operating system's user configuration directory.
NEWBEING_RESEARCH_WORKERS sets the worker count from 1 to 8 and defaults to 1.

Examples
  newbeing-runtime tools --json alpha
  newbeing-runtime call list_alpha_datasets
  newbeing-runtime call get_arbitrage_run request.json
  newbeing-runtime import alpha panel.json
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "newbeing-runtime:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprint(os.Stdout, usage)
		return err
	}

	command := args[0]
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	address := "127.0.0.1:0"
	workers := os.Getenv("NEWBEING_RESEARCH_WORKERS")
	if workers == "" {
		workers = "1"
	}
	var parent, toolsJSON, executionOnly bool
	switch command {
	case "serve":
		flags.StringVar(&address, "listen", address, "numeric loopback address and port")
		flags.BoolVar(&parent, "parent", false, "shut down when stdin closes")
		flags.BoolVar(&executionOnly, "execution-only", false, "serve market and Paper commands without research, Replay commands or MCP")
	case "tools":
		flags.BoolVar(&toolsJSON, "json", false, "write MCP tool definitions as JSON")
	case "mcp", "call", "import":
	default:
		return fmt.Errorf("unknown command %q (see --help)", command)
	}
	if command == "serve" || command == "mcp" {
		flags.StringVar(&workers, "research-workers", workers, "maximum simultaneous research operations")
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err := fmt.Fprint(os.Stdout, usage)
			return err
		}
		return fmt.Errorf("%s: %w", command, err)
	}
	args = flags.Args()

	var token string
	var arguments json.RawMessage
	group := ""
	switch command {
	case "serve":
		if len(args) != 0 {
			return errors.New("serve accepts flags only (see --help)")
		}
		token = os.Getenv("NEWBEING_RUNTIME_TOKEN")
		if token == "" {
			return errors.New("serve requires NEWBEING_RUNTIME_TOKEN")
		}
	case "mcp":
		if len(args) != 0 {
			return errors.New("mcp takes no arguments (see --help)")
		}
	case "tools":
		if len(args) == 1 {
			group = args[0]
		}
		if len(args) > 1 || len(args) == 1 && group != "alpha" && group != "arbitrage" {
			return errors.New("usage: newbeing-runtime tools [--json] [alpha|arbitrage]")
		}
	case "call":
		if len(args) < 1 || len(args) > 2 || args[0] == "" {
			return errors.New("usage: newbeing-runtime call TOOL [JSON_FILE|-]")
		}
		arguments = json.RawMessage(`{}`)
		if len(args) == 2 {
			var err error
			arguments, err = readToolArguments(args[1])
			if err != nil {
				return err
			}
		}
	case "import":
		if len(args) != 2 || args[0] != "alpha" && args[0] != "arbitrage" {
			return errors.New("usage: newbeing-runtime import alpha|arbitrage FILE")
		}
	}

	var remote *runtimeapi.Client
	switch command {
	case "tools", "call", "import":
		if address := os.Getenv("NEWBEING_RUNTIME_URL"); address != "" {
			var err error
			remote, err = runtimeapi.NewClient(address, os.Getenv("NEWBEING_RUNTIME_TOKEN"))
			if err != nil {
				return fmt.Errorf("configure runtime connection: %w", err)
			}
		}
	}
	if command == "tools" {
		return listTools(ctx, remote, os.Stdout, group, toolsJSON)
	}

	var service workstation.Service
	if remote == nil {
		var research *workstation.ResearchGate
		if !executionOnly {
			workerCount, err := strconv.Atoi(workers)
			if err != nil || workerCount < 1 || workerCount > 8 {
				return errors.New("research worker count must be an integer from 1 to 8")
			}
			research = workstation.NewResearchGate(workerCount)
		}
		dir, err := dataDir()
		if err != nil {
			return err
		}
		db, err := store.Open(dir)
		if err != nil {
			return err
		}
		defer db.Close()
		service = workstation.Service{DB: db, Feed: market.New(), Research: research}
	}

	switch command {
	case "serve":
		var input io.Reader
		if parent {
			input = os.Stdin
		}
		if executionOnly {
			return runtimehost.ServeExecution(ctx, service, address, token, input, os.Stdout)
		}
		return runtimehost.Serve(ctx, service, address, token, input, os.Stdout)
	case "mcp":
		return mcp.Serve(ctx, service)
	case "call":
		return callTool(ctx, service, remote, os.Stdout, args[0], arguments)
	case "import":
		return importEvidence(ctx, service, remote, os.Stdout, args[0], args[1])
	}
	return fmt.Errorf("unknown command %q", command)
}

func dataDir() (string, error) {
	if dir := os.Getenv("NEWBEING_DATA_DIR"); dir != "" {
		return dir, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("select data directory: %w", err)
	}
	return filepath.Join(dir, "newBeing"), nil
}

func importEvidence(ctx context.Context, service workstation.Service, remote *runtimeapi.Client, output io.Writer, kind, path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	encoder := json.NewEncoder(output)
	switch kind {
	case "alpha":
		var dataset model.AlphaDatasetSummary
		if remote == nil {
			dataset, err = service.ImportAlphaDataset(ctx, file)
		} else {
			dataset, err = runtimeapi.ImportAlpha.Call(ctx, remote, file)
		}
		if err != nil {
			return fmt.Errorf("import AlphaLab panel: %w", err)
		}
		return encoder.Encode(map[string]any{"dataset": dataset})
	case "arbitrage":
		var manifest model.ArbDataset
		if remote == nil {
			manifest, err = service.ImportArbDataset(ctx, file)
		} else {
			manifest, err = runtimeapi.ImportArbitrage.Call(ctx, remote, file)
		}
		if err != nil {
			return fmt.Errorf("import arbitrage capture: %w", err)
		}
		return encoder.Encode(map[string]any{"manifest": manifest})
	default:
		return fmt.Errorf("unknown evidence type %q", kind)
	}
}

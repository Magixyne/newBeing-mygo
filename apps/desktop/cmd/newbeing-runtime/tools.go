package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/SwufeFox/newBeing/desktop/internal/mcp"
	"github.com/SwufeFox/newBeing/desktop/internal/runtimeapi"
	"github.com/SwufeFox/newBeing/desktop/internal/workstation"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func toolSession(ctx context.Context, service workstation.Service, remote *runtimeapi.Client) (*sdk.ClientSession, func(), error) {
	client := sdk.NewClient(&sdk.Implementation{Name: "newbeing-runtime", Version: "2.0.0"}, nil)
	if remote != nil {
		endpoint, httpClient := remote.MCPTransport()
		session, err := client.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: endpoint, HTTPClient: httpClient, MaxRetries: -1}, nil)
		if err != nil {
			httpClient.CloseIdleConnections()
			return nil, nil, fmt.Errorf("connect to runtime MCP: %w", err)
		}
		return session, func() {
			_ = session.Close()
			httpClient.CloseIdleConnections()
		}, nil
	}

	serverTransport, clientTransport := sdk.NewInMemoryTransports()
	serverSession, err := mcp.NewServer(service).Connect(ctx, serverTransport, nil)
	if err != nil {
		return nil, nil, err
	}
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		_ = serverSession.Close()
		return nil, nil, err
	}
	return session, func() {
		_ = session.Close()
		_ = serverSession.Close()
	}, nil
}

func listTools(ctx context.Context, remote *runtimeapi.Client, output io.Writer, group string, asJSON bool) error {
	// Only the registry is needed for discovery, so this does not open SQLite.
	session, closeSession, err := toolSession(ctx, workstation.Service{}, remote)
	if err != nil {
		return err
	}
	defer closeSession()

	tools := []*sdk.Tool{}
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return err
		}
		if group == "" || strings.Contains("_"+tool.Name+"_", "_"+group+"_") {
			tools = append(tools, tool)
		}
	}
	if asJSON {
		encoder := json.NewEncoder(output)
		encoder.SetIndent("", "  ")
		return encoder.Encode(tools)
	}
	for _, tool := range tools {
		schema, err := json.MarshalIndent(tool.InputSchema, "  ", "  ")
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(output, "%s\n  %s\n  %s\n\n", tool.Name, tool.Description, schema); err != nil {
			return err
		}
	}
	return nil
}

func readToolArguments(path string) (json.RawMessage, error) {
	file := os.Stdin
	if path != "-" {
		var err error
		file, err = os.Open(path)
		if err != nil {
			return nil, err
		}
		defer file.Close()
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, fmt.Errorf("read tool arguments: %w", err)
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' || !json.Valid(data) {
		return nil, errors.New("tool arguments must be a single JSON object")
	}
	return json.RawMessage(data), nil
}

func callTool(ctx context.Context, service workstation.Service, remote *runtimeapi.Client, output io.Writer, name string, arguments json.RawMessage) error {
	session, closeSession, err := toolSession(ctx, service, remote)
	if err != nil {
		return err
	}
	defer closeSession()

	result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if result.IsError {
		for _, content := range result.Content {
			if text, ok := content.(*sdk.TextContent); ok {
				return fmt.Errorf("%s: %s", name, text.Text)
			}
		}
		return fmt.Errorf("%s failed", name)
	}
	if result.StructuredContent == nil {
		return fmt.Errorf("%s returned no structured result", name)
	}
	return json.NewEncoder(output).Encode(result.StructuredContent)
}

package mcp

import (
	"context"
	"errors"
	"strings"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/SwufeFox/newBeing/desktop/internal/workstation"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const workflowGuide = `# newBeing local research
1. Read get_workspace_context and list_strategies. Reviewed strategies execute in the Go engine. Custom source drafts are text.
2. Use get_market_data or a frozen dataset. Preserve source, visible UTC range, market, strategy version, and assumptions in the report. Keep validation and final-test evidence distinct.
3. For multi-leg research capture or import an event dataset, verify its quality and lot rules, then freeze the experiment. Read recorded fills and reconciliation before comparing paired stress runs.
4. For cross-asset AlphaLab research, freeze a point-in-time panel, run an expression and review its local screening results. Compare PnL on matching session dates when a reference is available.
5. During Replay only matching revealed data and the isolated wallet are accessible. Paper previews require confirmation in the native window.
`
const boundariesGuide = `# Data and execution
The app uses a local SQLite file. MCP is available through the runtime over stdio or authenticated local HTTP. Your MCP client decides whether to transmit evidence to a model provider. All fills are local Paper simulations. Saved expressions and draft source cannot submit orders. An unreconciled result, unknown funding, or missing FX remains unavailable evidence.
`

func registerGuidance(server *sdk.Server) {
	for _, definition := range []struct{ uri, name, content string }{
		{"newbeing://agent-guide/v2", "agent-guide", workflowGuide}, {"newbeing://safety/v2", "safety", boundariesGuide},
	} {
		d := definition
		server.AddResource(&sdk.Resource{URI: d.uri, Name: d.name, MIMEType: "text/markdown"},
			func(_ context.Context, _ *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
				return &sdk.ReadResourceResult{Contents: []*sdk.ResourceContents{{URI: d.uri, MIMEType: "text/markdown", Text: d.content}}}, nil
			})
	}
	prompt := func(name, title, arg string, body func(string, map[string]string) string, extra ...*sdk.PromptArgument) {
		args := []*sdk.PromptArgument{}
		if arg != "" {
			args = append(args, &sdk.PromptArgument{Name: arg, Required: true})
		}
		args = append(args, extra...)
		server.AddPrompt(&sdk.Prompt{Name: name, Title: title, Arguments: args}, func(_ context.Context, r *sdk.GetPromptRequest) (*sdk.GetPromptResult, error) {
			v := strings.TrimSpace(r.Params.Arguments[arg])
			if arg != "" && (v == "" || len(v) > 2000) {
				return nil, errors.New("missing or oversized prompt argument")
			}
			return &sdk.GetPromptResult{Messages: []*sdk.PromptMessage{{Role: "user", Content: &sdk.TextContent{Text: body(v, r.Params.Arguments)}}}}, nil
		})
	}
	prompt("research_question", "Plan research from evidence", "question", func(v string, _ map[string]string) string { return "Research question\n" + v + "\n\n" + workflowGuide })
	prompt("explain_result", "Explain a saved research artifact", "result_id", func(v string, args map[string]string) string {
		lookup := map[string]string{"backtest": "get_backtest_result", "sweep": "get_research_sweep", "arbitrage-dataset": "get_arbitrage_dataset",
			"alpha-run": "get_alpha_run", "arbitrage-experiment": "get_arbitrage_experiment", "arbitrage-run": "get_arbitrage_run", "arbitrage-stress": "get_arbitrage_stress"}
		tool := lookup[args["research_type"]]
		if tool == "" {
			tool = "the read tool corresponding to the artifact type"
		}
		return "Read " + v + " with " + tool + ". " + model.ResearchPrompt("Evidence summary")
	}, &sdk.PromptArgument{Name: "research_type"})
	prompt("replay_review", "Review revealed Replay evidence", "", func(_ string, _ map[string]string) string {
		return "Read the active Replay context and matching released bars. Review its isolated Paper portfolio. Respect the released cursor."
	})
}

func registerWorkspace(server *sdk.Server, s workstation.Service) {
	registerGuidance(server)
	add(server, "get_strategy", "Read a reviewed built-in or a local text draft.", true, false,
		func(ctx context.Context, in struct {
			ID string `json:"strategy_id"`
		}) (record, error) {
			for _, item := range engine.Strategies() {
				if item.ID == in.ID {
					return record{"strategy": item, "executable": true}, nil
				}
			}
			d, err := s.DB.Draft(ctx, in.ID)
			return record{"strategy": d, "executable": false}, err
		})
	for _, name := range []string{"create_strategy", "update_strategy"} {
		action := name
		add(server, action, "Save a research source draft as text. Built-in strategies are the only executable strategies.", false, false,
			func(ctx context.Context, in struct {
				ID          string         `json:"id"`
				Name        string         `json:"name"`
				Description string         `json:"description,omitempty"`
				Source      string         `json:"source"`
				Parameters  map[string]any `json:"parameters,omitempty"`
				Revision    int            `json:"revision,omitempty"`
			}) (record, error) {
				d := model.StrategyDraft{ID: in.ID, Name: in.Name, Description: in.Description, Source: in.Source, Parameters: in.Parameters, Revision: in.Revision}
				if action == "update_strategy" && (d.ID == "" || d.Revision < 1) {
					return nil, errors.New("update_strategy requires the draft id and its current revision")
				}
				if action == "create_strategy" && (d.ID != "" || d.Revision != 0) {
					return nil, errors.New("create_strategy assigns a new id and revision")
				}
				out, err := s.DB.SaveDraft(ctx, d)
				return record{"strategy": out, "executable": false}, err
			})
	}
	add(server, "open_workspace_view", "Open native navigation or a saved historical result.", false, false,
		func(ctx context.Context, in struct {
			Workspace string `json:"workspace"`
			ResultID  string `json:"result_id,omitempty"`
			ReplayID  string `json:"replay_id,omitempty"`
		}) (record, error) {
			n, err := s.DB.RequestNavigation(ctx, model.Navigation{Workspace: in.Workspace, ResultID: in.ResultID, ReplayID: in.ReplayID})
			return record{"state": n}, err
		})
	add(server, "prepare_order", "Prepare a spot Paper order for human review in the desktop Accounts panel.", false, true,
		func(ctx context.Context, in struct {
			selection
			Side       string `json:"side"`
			Quantity   string `json:"quantity"`
			Protection string `json:"price_protection,omitempty"`
		}) (record, error) {
			qty, err := eventFee(in.Quantity)
			if err != nil || qty == nil || qty.Sign() <= 0 {
				return nil, errors.New("quantity must be a positive decimal string")
			}
			protection, err := eventFee(in.Protection)
			if err != nil || protection != nil && protection.Sign() <= 0 {
				return nil, errors.New("price_protection must be a positive decimal string")
			}
			if in.Side != "buy" && in.Side != "sell" {
				return nil, errors.New("side must be buy or sell")
			}
			m, err := requestMarket(ctx, s, in.selection, "")
			if err != nil {
				return nil, err
			}
			p, err := s.PrepareOrder(ctx, m, in.Side, *qty, protection)
			return record{"preview": p, "confirmation": "Accounts → Orders awaiting review"}, err
		})
	add(server, "validate_factor", "Evaluate a bounded single-series expression against the active replay prefix or a verified saved candle dataset.", true, false,
		func(ctx context.Context, in struct {
			Expression string `json:"expression"`
			Dataset    string `json:"dataset_id,omitempty"`
		}) (record, error) {
			var bars []engine.Candle
			replay, err := s.DB.ActiveReplay(ctx)
			if err != nil {
				return nil, err
			}
			if replay != nil {
				if in.Dataset != "" {
					return nil, model.ErrReplay
				}
				bars = replay.Bars
			} else if in.Dataset != "" {
				d, err := s.DB.ResearchDataset(ctx, in.Dataset)
				if err != nil {
					return nil, err
				}
				bars = d.History.Bars
			}
			r := engine.EvaluateFactor(in.Expression, bars)
			return record{"factor": r, "bars": len(bars)}, nil
		})
}

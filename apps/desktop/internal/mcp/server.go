package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/SwufeFox/newBeing/desktop/internal/workstation"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/shopspring/decimal"
)

type selection struct {
	Exchange  string `json:"exchange,omitempty"`
	Symbol    string `json:"symbol,omitempty"`
	Timeframe string `json:"timeframe,omitempty"`
}

func (v selection) apply(m engine.Market) engine.Market {
	if v.Exchange != "" {
		m.Exchange = v.Exchange
	}
	if v.Symbol != "" {
		m.Symbol = v.Symbol
	}
	if v.Timeframe != "" {
		m.Timeframe = v.Timeframe
	}
	return m
}

type marketRequest struct {
	selection
	Limit       int    `json:"limit,omitempty"`
	IncludeBars bool   `json:"include_bars,omitempty"`
	Start       string `json:"start_at,omitempty"`
	End         string `json:"end_at,omitempty"`
}

type backtestRequest struct {
	selection
	Limit      int               `json:"limit,omitempty"`
	Strategy   string            `json:"strategy_id"`
	Parameters engine.Parameters `json:"parameters,omitempty"`
	Capital    *float64          `json:"initial_capital,omitempty"`
	Fraction   *float64          `json:"position_fraction,omitempty"`
	Fee        *float64          `json:"fee_rate,omitempty"`
	Slippage   *float64          `json:"slippage_rate,omitempty"`
	StopLoss   *float64          `json:"stop_loss_pct,omitempty"`
	TakeProfit *float64          `json:"take_profit_pct,omitempty"`
	Start      string            `json:"start_at,omitempty"`
	End        string            `json:"end_at,omitempty"`
	Dataset    string            `json:"dataset_id,omitempty"`
	Open       bool              `json:"open_in_workspace,omitempty"`
}

func (r backtestRequest) config() engine.Config {
	c := engine.DefaultConfig()
	for dst, src := range map[*float64]*float64{
		&c.InitialCapital: r.Capital, &c.PositionFraction: r.Fraction, &c.FeeRate: r.Fee, &c.SlippageRate: r.Slippage,
	} {
		if src != nil {
			*dst = *src
		}
	}
	c.StopLoss, c.TakeProfit = r.StopLoss, r.TakeProfit
	return c
}

type sweepRequest struct {
	backtestRequest
	Sweep engine.SweepInput `json:"sweep"`
}

type instrumentsRequest struct {
	Kind  string `json:"kind"`
	Query string `json:"query,omitempty"`
}
type contractRequest struct {
	ID string `json:"instrument_id"`
}
type contractAccountRequest struct {
	Venue  string `json:"venue"`
	Settle string `json:"settle"`
}
type opportunityRequest struct {
	DatasetID string `json:"dataset_id"`
	BuyFee    string `json:"buy_taker_fee,omitempty"`
	SellFee   string `json:"sell_taker_fee,omitempty"`
}

func eventFee(raw string) (*decimal.Decimal, error) {
	if raw == "" {
		return nil, nil
	}
	if len(raw) > 24 || strings.ContainsAny(raw, "eE+") {
		return nil, errors.New("invalid taker fee decimal fraction")
	}
	d, err := decimal.NewFromString(raw)
	return &d, err
}

type resultRequest struct {
	ID string `json:"result_id"`
}
type sweepIDRequest struct {
	ID string `json:"sweep_id"`
}
type record map[string]any

func limitOr(n, fallback int) (int, error) {
	if n == 0 {
		return fallback, nil
	}
	if n < 2 || n > model.MaxLatestBars {
		return 0, errors.New("limit must be between 2 and 1000")
	}
	return n, nil
}

func parseWindow(count int, start, end, dataset string) (model.CandleWindow, error) {
	w := model.CandleWindow{Count: count, DatasetID: dataset}
	if dataset != "" && (start != "" || end != "") {
		return w, errors.New("use a frozen dataset or a date range")
	}
	if start == "" && end != "" {
		return w, errors.New("end_at requires start_at")
	}
	var err error
	if start != "" {
		w.Start, err = time.Parse(time.RFC3339, start)
		if err != nil {
			return w, err
		}
	}
	if end != "" {
		w.End, err = time.Parse(time.RFC3339, end)
	}
	return w, err
}
func (in backtestRequest) window() (model.CandleWindow, error) {
	if in.Limit != 0 && (in.Dataset != "" || in.Start != "") {
		return model.CandleWindow{}, errors.New("limit cannot be combined with a frozen dataset or date range")
	}
	n, err := limitOr(in.Limit, 280)
	if err != nil {
		return model.CandleWindow{}, err
	}
	return parseWindow(n, in.Start, in.End, in.Dataset)
}
func requestMarket(ctx context.Context, s workstation.Service, requested selection, dataset string) (engine.Market, error) {
	if dataset != "" {
		d, err := s.DB.ResearchDataset(ctx, dataset)
		return requested.apply(d.Market), err
	}
	m, err := s.DB.Market(ctx)
	return requested.apply(m), err
}

func add[In any](server *sdk.Server, name, description string, readOnly, external bool, do func(context.Context, In) (record, error)) {
	addTool(server, name, description, readOnly, external, nil, do)
}

func addJSON(server *sdk.Server, name, description string, readOnly, external bool, do func(context.Context, json.RawMessage) (record, error)) {
	// Preserve the open object schema used by these tools. Their decoders accept
	// wire types that Go schema inference cannot represent, including decimals.
	schema := json.RawMessage(`{"type":"object","additionalProperties":true}`)
	addTool(server, name, description, readOnly, external, schema, do)
}

func addTool[In any](server *sdk.Server, name, description string, readOnly, external bool, schema any, do func(context.Context, In) (record, error)) {
	timeout := 50 * time.Second
	switch name {
	case "capture_alpha_daily", "capture_arbitrage_dataset", "import_alpha_dataset", "import_arbitrage_dataset",
		"run_alpha", "run_arbitrage_experiment", "run_arbitrage_stress", "run_backtest", "rerun_backtest",
		"run_research_sweep", "rerun_backtest_sweep", "run_research_evaluation":
		timeout = 2 * time.Minute
	}
	destructive := false
	sdk.AddTool(server, &sdk.Tool{Name: name, Description: description, InputSchema: schema, Annotations: &sdk.ToolAnnotations{
		ReadOnlyHint: readOnly, OpenWorldHint: &external, DestructiveHint: &destructive,
	}}, func(ctx context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, record, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		result, err := do(ctx, in)
		if errors.Is(err, model.ErrResearchBusy) {
			log.Printf("MCP tool %s: %v", name, err)
		}
		return nil, result, err
	})
}

func Serve(ctx context.Context, service workstation.Service) error {
	err := NewServer(service).Run(ctx, &sdk.StdioTransport{})
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// NewServer registers the research tools, prompts, and resources for any MCP transport.
func NewServer(s workstation.Service) *sdk.Server {
	server := sdk.NewServer(&sdk.Implementation{Name: "newbeing-desktop-research", Version: "2.0.0"}, nil)
	add(server, "get_workspace_context", "Read the active local market, Paper mode and Replay cursor.", true, false,
		func(ctx context.Context, _ struct{}) (record, error) {
			r, err := s.DB.ActiveReplay(ctx)
			if err != nil {
				return nil, err
			}
			if r != nil {
				return record{"mode": "replay", "market": r.Market, "sessionId": r.ID, "cursor": r.Cursor, "futureBarsLoaded": 0}, nil
			}
			m, err := s.DB.Market(ctx)
			return record{"mode": "paper", "market": m}, err
		})
	add(server, "list_strategies", "List reviewed executable Go built-ins and non-executable source drafts.", true, false,
		func(ctx context.Context, _ struct{}) (record, error) {
			items := engine.Strategies()
			drafts, err := s.DB.Drafts(ctx)
			if errors.Is(err, model.ErrReplay) {
				err = nil
			}
			if err != nil {
				return nil, err
			}
			all := make([]any, 0, len(items)+len(drafts))
			for _, i := range items {
				all = append(all, i)
			}
			for _, i := range drafts {
				all = append(all, i)
			}
			return record{"items": all, "strategies": all}, nil
		})

	add(server, "get_market_data", "Read completed public OHLCV or only the matching revealed Replay prefix.", true, true,
		func(ctx context.Context, in marketRequest) (record, error) {
			n, err := limitOr(in.Limit, 100)
			if err != nil {
				return nil, err
			}
			r, err := s.DB.ActiveReplay(ctx)
			if err != nil {
				return nil, err
			}
			var candles []engine.Candle
			var source string
			var m engine.Market
			if r != nil {
				m = in.selection.apply(r.Market)
				if r.Market != m || in.Start != "" || in.End != "" {
					return nil, model.ErrReplay
				}
				candles = r.Bars[max(0, len(r.Bars)-n):]
				source = "Frozen Replay · revealed bars only"
			} else {
				m, err = s.DB.Market(ctx)
				if err != nil {
					return nil, err
				}
				m = in.selection.apply(m)
				w, err := parseWindow(n, in.Start, in.End, "")
				if err != nil {
					return nil, err
				}
				history, err := s.ResearchHistory(ctx, m, w)
				if err != nil {
					return nil, err
				}
				candles, source = history.History.Bars, history.History.Source
			}
			summary := record{"bars": len(candles)}
			if len(candles) > 0 {
				summary["startAt"] = candles[0].Timestamp
				summary["endAtExclusive"] = candles[len(candles)-1].Timestamp + model.Interval(m.Timeframe).Milliseconds()
			}
			out := record{"market": m, "exchange": m.Exchange, "symbol": m.Symbol, "timeframe": m.Timeframe, "source": source, "summary": summary, "futureBarsLoaded": 0}
			if in.IncludeBars {
				out["candles"] = candles
			}
			return out, nil
		})
	add(server, "get_portfolio", "Read the spot Paper account for the selected venue and quote currency, or the active Replay wallet.", true, false,
		func(ctx context.Context, in selection) (record, error) {
			r, err := s.DB.ActiveReplay(ctx)
			if err != nil {
				return nil, err
			}
			if r != nil {
				if in.apply(r.Market) != r.Market {
					return nil, model.ErrReplay
				}
				return record{"mode": "replay", "portfolio": r.Wallet, "market": r.Market}, nil
			}
			m, err := requestMarket(ctx, s, in, "")
			if err != nil {
				return nil, err
			}
			if err := model.ValidateMarket(m); err != nil {
				return nil, err
			}
			_, quote, _ := strings.Cut(m.Symbol, "/")
			account, err := s.DB.SharedSpot(ctx, m.Exchange, quote)
			return record{"mode": "paper", "market": m, "account": account}, err
		})
	add(server, "run_backtest", "Backtest reviewed Go strategies on completed public candles or a frozen dataset.", false, true,
		func(ctx context.Context, in backtestRequest) (record, error) {
			w, err := in.window()
			if err != nil {
				return nil, err
			}
			m, err := requestMarket(ctx, s, in.selection, w.DatasetID)
			if err != nil {
				return nil, err
			}
			r, err := s.BacktestWindow(ctx, m, in.Strategy, in.Parameters, in.config(), w)
			if err != nil {
				return nil, err
			}
			if in.Open {
				if _, err := s.DB.RequestNavigation(ctx, model.Navigation{Workspace: "research", ResultID: r.ResultID}); err != nil {
					return record{"result": r, "navigationError": err.Error()}, nil
				}
			}
			return record{"result": r, "resultId": r.ResultID, "datasetId": r.DatasetID, "metrics": r.Metrics}, nil
		})
	add(server, "list_experiments", "List up to 30 saved Go backtest summaries.", true, false,
		func(ctx context.Context, _ struct{}) (record, error) {
			results, err := s.DB.Results(ctx)
			if err != nil {
				return nil, err
			}
			items := make([]record, 0, len(results))
			for _, r := range results {
				items = append(items, record{"resultId": r.ResultID, "datasetId": r.DatasetID, "market": r.Market,
					"strategyId": r.StrategyID, "createdAt": r.CreatedAt, "metrics": r.Metrics})
			}
			return record{"items": items}, nil
		})
	add(server, "get_backtest_result", "Read an existing Go backtest.", true, false,
		func(ctx context.Context, in resultRequest) (record, error) {
			out, err := s.DB.Result(ctx, in.ID)
			return record{"result": out}, err
		})
	add(server, "rerun_backtest", "Verify and republish a saved Go backtest against the same frozen data.", false, false,
		func(ctx context.Context, in resultRequest) (record, error) {
			saved, err := s.DB.Result(ctx, in.ID)
			if err != nil {
				return nil, err
			}
			out, err := s.Rerun(ctx, saved)
			return record{"result": out}, err
		})
	add(server, "run_research_sweep", "Run a bounded in-sample or training-selected walk-forward parameter sweep.", false, true,
		func(ctx context.Context, in sweepRequest) (record, error) {
			w, err := in.window()
			if err != nil {
				return nil, err
			}
			m, err := requestMarket(ctx, s, in.selection, w.DatasetID)
			if err != nil {
				return nil, err
			}
			out, err := s.SweepWindow(ctx, m, in.Strategy, in.Parameters, in.config(), in.Sweep, w)
			return record{"sweep": out, "sweepId": out.ID, "datasetId": out.DatasetID}, err
		})
	add(server, "get_research_sweep", "Read a saved Go parameter sweep.", true, false,
		func(ctx context.Context, in sweepIDRequest) (record, error) {
			out, err := s.DB.Sweep(ctx, in.ID)
			return record{"sweep": out}, err
		})
	add(server, "rerun_backtest_sweep", "Verify and republish a saved sweep using its immutable data.", false, false,
		func(ctx context.Context, in sweepIDRequest) (record, error) {
			saved, err := s.DB.Sweep(ctx, in.ID)
			if err != nil {
				return nil, err
			}
			out, err := s.RerunSweep(ctx, saved)
			return record{"sweep": out}, err
		})
	add(server, "list_derivative_instruments", "Find active public OKX and Deribit products.", true, true,
		func(ctx context.Context, in instrumentsRequest) (record, error) {
			f, err := s.Contracts(ctx)
			if err != nil {
				return nil, err
			}
			items, partial := f.Instruments(ctx, in.Kind, in.Query)
			if err := s.DB.LiveAllowed(ctx); err != nil {
				return nil, err
			}
			if partial != nil && len(items) == 0 {
				return nil, partial
			}
			out := record{"items": items, "source": "public REST"}
			if partial != nil {
				out["partialError"] = partial.Error()
			}
			return out, nil
		})
	add(server, "get_derivative_market", "Read an active native derivative and fresh public bid/ask.", true, true,
		func(ctx context.Context, in contractRequest) (record, error) {
			f, err := s.Contracts(ctx)
			if err != nil {
				return nil, err
			}
			i, err := f.Instrument(ctx, in.ID)
			if err != nil {
				return nil, err
			}
			q, err := f.ContractQuote(ctx, i)
			if err != nil {
				return nil, err
			}
			return record{"instrument": i, "quote": q, "source": "public REST"}, s.DB.LiveAllowed(ctx)
		})
	add(server, "get_derivative_portfolio", "Read a local isolated derivatives Paper account.", true, false,
		func(ctx context.Context, in contractAccountRequest) (record, error) {
			a, err := s.DB.ContractAccount(ctx, in.Venue, in.Settle)
			return record{"account": a, "mode": "paper"}, err
		})
	add(server, "run_research_evaluation", "Select from fixed candidates on training return only and score the untouched chronological holdout.", false, false,
		func(ctx context.Context, in engine.HoldoutInput) (record, error) {
			out, err := s.Evaluate(ctx, in)
			return record{"evaluation": out}, err
		})
	add(server, "get_research_evaluation", "Read a saved, fixed-split holdout evaluation.", true, false,
		func(ctx context.Context, in struct {
			ID string `json:"report_id"`
		}) (record, error) {
			out, err := s.DB.Evaluation(ctx, in.ID)
			return record{"evaluation": out}, err
		})
	registerArbitrage(server, s)
	registerWorkspace(server, s)
	registerAlpha(server, s)
	return server
}

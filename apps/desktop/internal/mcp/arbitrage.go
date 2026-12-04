package mcp

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/SwufeFox/newBeing/desktop/internal/workstation"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func readInput[T any](source json.RawMessage) (T, error) {
	var out T
	d := json.NewDecoder(bytes.NewReader(source))
	d.DisallowUnknownFields()
	err := d.Decode(&out)
	return out, err
}

func pageLimit(n int) int {
	if n == 0 {
		return 20
	}
	return max(1, min(n, 100))
}

func registerArbitrage(server *sdk.Server, s workstation.Service) {
	add(server, "list_arbitrage_datasets", "List immutable native event datasets.", true, false,
		func(ctx context.Context, in struct {
			Limit int `json:"limit,omitempty"`
		}) (record, error) {
			items, err := s.DB.ArbDatasets(ctx)
			if err != nil {
				return nil, err
			}
			return record{"datasets": items[:min(len(items), pageLimit(in.Limit))]}, nil
		})
	add(server, "get_arbitrage_dataset", "Read dataset identity, provenance, quality and observed event kinds.", true, false,
		func(ctx context.Context, in struct {
			ID string `json:"dataset_id"`
		}) (record, error) {
			meta, events, err := s.DB.ArbDataset(ctx, in.ID)
			if err != nil {
				return nil, err
			}
			kinds := map[string]map[string]int{}
			for _, e := range events {
				if kinds[e.Instrument] == nil {
					kinds[e.Instrument] = map[string]int{}
				}
				kinds[e.Instrument][e.Kind]++
			}
			return record{"manifest": meta, "eventCount": len(events), "eventKindsByInstrument": kinds}, nil
		})
	add(server, "get_arbitrage_opportunities", "Compare frozen books in matching currencies, optionally net of two taker fees.", true, false,
		func(ctx context.Context, in opportunityRequest) (record, error) {
			buy, err := eventFee(in.BuyFee)
			if err != nil {
				return nil, err
			}
			sell, err := eventFee(in.SellFee)
			if err != nil {
				return nil, err
			}
			result, err := s.ArbOpportunities(ctx, in.DatasetID, buy, sell)

			fees := "not applied"
			if buy != nil && sell != nil {
				fees = "applied"
			}
			return record{"report": result, "items": result.Items, "feeBasis": fees}, err
		})
	addJSON(server, "import_arbitrage_dataset", "Import a JSON capture containing events and optional instruments.", false, false,
		func(ctx context.Context, in json.RawMessage) (record, error) {
			if _, err := readInput[struct {
				Events []engine.MarketEvent    `json:"events"`
				Rules  []engine.InstrumentRule `json:"instruments,omitempty"`
			}](in); err != nil {
				return nil, err
			}
			meta, err := s.ImportArbDataset(ctx, bytes.NewReader(in))
			return record{"manifest": meta}, err
		})
	add(server, "capture_arbitrage_dataset", "Record public spot depth and linear derivative evidence with a bounded budget.", false, true,
		func(ctx context.Context, in struct {
			Spot       string `json:"spot_symbol,omitempty"`
			Exchange   string `json:"spot_exchange,omitempty"`
			Derivative string `json:"derivative_instrument_id,omitempty"`
			Duration   int64  `json:"max_duration_ms,omitempty"`
			Interval   int64  `json:"interval_ms,omitempty"`
			Events     int    `json:"max_events,omitempty"`
			Bytes      int    `json:"max_bytes,omitempty"`
		}) (record, error) {
			request := model.CaptureInput{Derivative: in.Derivative, DurationMS: in.Duration, IntervalMS: in.Interval, MaxEvents: in.Events, MaxBytes: in.Bytes}
			if in.Spot != "" {
				m, err := s.DB.Market(ctx)
				if err != nil {
					return nil, err
				}
				m.Symbol = in.Spot
				if in.Exchange != "" {
					m.Exchange = in.Exchange
				}
				m.Timeframe = "15m"
				request.Spot = &m
			}
			out, err := s.CaptureArb(ctx, request)
			return record{"manifest": out.Dataset, "stopReason": out.Stop, "warnings": out.Warnings}, err
		})
	add(server, "list_arbitrage_instruments", "List source-backed rules or look up an immutable revision.", true, false,
		func(ctx context.Context, in struct {
			Key     string `json:"instrument_key,omitempty"`
			Hash    string `json:"content_hash,omitempty"`
			Version int    `json:"version,omitempty"`
		}) (record, error) {
			items, err := s.DB.ArbRules(ctx, in.Key)
			if err != nil {
				return nil, err
			}
			if in.Key == "" && in.Hash == "" && in.Version == 0 {
				return record{"items": items}, nil
			}
			for _, r := range items {
				if (in.Hash == "" || in.Hash == r.Hash || "sha256:"+in.Hash == r.Hash) && (in.Version == 0 || in.Version == r.Rule.Version) {
					return record{"spec": r.Rule, "contentHash": r.Hash}, nil
				}
			}
			return nil, sql.ErrNoRows
		})
	addJSON(server, "publish_arbitrage_instrument", "Publish a versioned rule with its exchange source and observation time. Pass the rule as spec.", false, false,
		func(ctx context.Context, in json.RawMessage) (record, error) {
			request, err := readInput[struct {
				Spec engine.InstrumentRule `json:"spec"`
			}](in)
			if err != nil {
				return nil, err
			}
			out, err := s.DB.PublishArbRule(ctx, request.Spec)
			return record{"spec": out.Rule, "contentHash": out.Hash}, err
		})
	addJSON(server, "freeze_arbitrage_experiment", "Publish a multi-leg experiment bound to immutable evidence. Pass the experiment as draft.", false, false,
		func(ctx context.Context, in json.RawMessage) (record, error) {
			request, err := readInput[struct {
				Draft engine.ArbDraft `json:"draft"`
			}](in)
			if err != nil {
				return nil, err
			}
			out, err := s.FreezeArb(ctx, request.Draft)
			return record{"spec": out}, err
		})
	add(server, "list_arbitrage_experiments", "List native frozen experiments.", true, false,
		func(ctx context.Context, in struct {
			Limit int `json:"limit,omitempty"`
		}) (record, error) {
			items, err := s.DB.ArbSpecs(ctx)
			if err != nil {
				return nil, err
			}
			return record{"experiments": items[:min(len(items), pageLimit(in.Limit))]}, nil
		})
	add(server, "get_arbitrage_experiment", "Read an immutable experiment by spec identifier.", true, false,
		func(ctx context.Context, in struct {
			ID string `json:"spec_id"`
		}) (record, error) {
			out, err := s.DB.ArbSpec(ctx, in.ID)
			return record{"spec": out}, err
		})
	add(server, "run_arbitrage_experiment", "Run, pause, or resume deterministic event-level matching.", false, false,
		func(ctx context.Context, in struct {
			ID string `json:"spec_id"`
			model.ArbRunOptions
		}) (record, error) {
			out, err := s.RunArb(ctx, in.ID, in.ArbRunOptions)
			if err != nil {
				return nil, err
			}
			if out.Report != nil {
				return record{"report": out.Report, "status": out.Status, "runId": out.RunID}, nil
			}
			return record{"status": out.Status, "runId": out.RunID, "eventCursor": out.EventCursor, "appliedEvents": out.Applied}, nil
		})
	add(server, "get_arbitrage_run", "Read a run's checkpoint or report and optionally page its ordered fills.", true, false,
		func(ctx context.Context, in struct {
			ID      string `json:"run_id"`
			Include bool   `json:"include_fills,omitempty"`
			Cursor  int    `json:"fill_cursor,omitempty"`
			Limit   int    `json:"fill_limit,omitempty"`
		}) (record, error) {
			out, err := s.DB.ArbRun(ctx, in.ID)
			if err != nil {
				return nil, err
			}
			r := record{"run": out, "report": out.Report}
			if in.Include && out.Report != nil {
				fills, err := s.DB.ArbFills(ctx, in.ID, in.Cursor, pageLimit(in.Limit))
				if err != nil {
					return nil, err
				}
				r["fills"] = fills
			}
			return r, nil
		})
	add(server, "list_arbitrage_runs", "List saved run statuses and report identities.", true, false,
		func(ctx context.Context, in struct {
			Limit int `json:"limit,omitempty"`
		}) (record, error) {
			items, err := s.DB.ArbRuns(ctx)
			if err != nil {
				return nil, err
			}
			out := []record{}
			for _, r := range items[:min(len(items), pageLimit(in.Limit))] {
				row := record{"runId": r.RunID, "status": r.Status, "eventCursor": r.EventCursor}
				if r.Report != nil {
					row["outcomeId"] = r.Report.OutcomeID
				}
				out = append(out, row)
			}
			return record{"runs": out}, nil
		})
	addJSON(server, "run_arbitrage_stress", "Replay changed costs, latency, recorded depth or order size against a finished baseline. Pass spec_id and scenario.", false, false,
		func(ctx context.Context, in json.RawMessage) (record, error) {
			request, err := readInput[struct {
				ID       string           `json:"spec_id"`
				Scenario engine.ArbStress `json:"scenario"`
			}](in)
			if err != nil {
				return nil, err
			}
			out, err := s.RunArbStress(ctx, request.ID, request.Scenario)
			return record{"scenario": out.Scenario, "outcome": out.Outcome, "netPnlDelta": out.Delta}, err
		})
	add(server, "get_arbitrage_stress", "Read a baseline and its saved paired stress comparisons.", true, false,
		func(ctx context.Context, in struct {
			ID     string `json:"spec_id"`
			Cursor int    `json:"cursor,omitempty"`
			Limit  int    `json:"limit,omitempty"`
		}) (record, error) {
			out, err := s.DB.ArbComparison(ctx, in.ID, in.Cursor, pageLimit(in.Limit))
			return record{"comparison": out, "baseline": out.Baseline, "scenarios": out.Scenarios, "selectedScenario": out.Selected, "nextCursor": out.Next}, err
		})
}

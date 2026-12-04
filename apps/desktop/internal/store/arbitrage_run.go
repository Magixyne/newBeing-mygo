package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/shopspring/decimal"
)

func (s *Store) FreezeArb(ctx context.Context, draft engine.ArbDraft) (engine.ArbSpec, error) {
	if !engine.ValidHypothesis(draft.Hypothesis) {
		return engine.ArbSpec{}, errors.New("hypothesis must have 10–1000 characters")
	}
	var spec engine.ArbSpec
	err := s.writeLive(ctx, func(tx *sql.Tx) error {
		meta, events, err := readArbDataset(ctx, tx, draft.DatasetID)
		if err != nil {
			return err
		}
		if !hasArbProvenance(meta, draft.Evidence.Dataset) {
			return errors.New("experiment requires a valid dataset and matching provenance")
		}
		if draft.Sample == nil {
			draft.Sample = &engine.Sample{StartAt: meta.StartAt, EndAt: meta.EndAt}
		}
		if _, err := selectArbSample(meta, events, draft.Sample); err != nil {
			return err
		}
		if len(draft.InstrumentKeys) == 0 {
			draft.InstrumentKeys = nil
			for _, leg := range draft.Legs {
				draft.InstrumentKeys = append(draft.InstrumentKeys, leg.Instrument)
			}
			for _, capital := range draft.Capital {
				for _, inventory := range capital.Inventory {
					draft.InstrumentKeys = append(draft.InstrumentKeys, inventory.Instrument)
				}
			}
		} else {
			draft.InstrumentKeys = slices.Clone(draft.InstrumentKeys)
		}
		slices.Sort(draft.InstrumentKeys)
		draft.InstrumentKeys = slices.Compact(draft.InstrumentKeys)
		if len(draft.InstrumentKeys) > 16 {
			return errors.New("too many frozen instruments")
		}
		rules := map[string]engine.InstrumentRule{}
		refs := map[string]string{}
		for _, key := range draft.InstrumentKeys {
			candidates, err := arbRules(ctx, tx, key)
			if err != nil {
				return err
			}
			for _, c := range candidates {
				if engine.RuleVisible(c.Rule, draft.Sample.StartAt) {
					rules[key], refs[key] = c.Rule, c.Hash
					break
				}
			}
			if _, ok := rules[key]; !ok {
				return fmt.Errorf("no applicable instrument rule: %s", key)
			}
		}
		if draft.ParentID != nil {
			if _, err := readArbSpec(ctx, tx, *draft.ParentID); err != nil {
				return fmt.Errorf("parent spec: %w", err)
			}
		}
		spec = engine.ArbSpec{ArbDraft: draft, Implementation: engine.ArbImplementation(), RuleHashes: refs}
		if _, err := engine.NewArbEngine(spec, rules, meta.Quality.HasDepth); err != nil {
			return err
		}
		spec, err = putArbSpec(ctx, tx, spec)
		return err
	})
	return spec, err
}

func identifyArbSpec(spec engine.ArbSpec) (string, error) {
	spec.ID, spec.CreatedAt = "", ""
	raw, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	return datasetID(raw), nil
}

func putArbSpec(ctx context.Context, tx *sql.Tx, spec engine.ArbSpec) (engine.ArbSpec, error) {
	id, err := identifyArbSpec(spec)
	if err != nil {
		return spec, err
	}
	existing, err := readArbSpec(ctx, tx, id)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return spec, err
	}
	spec.ID, spec.CreatedAt = id, time.Now().UTC().Format(time.RFC3339Nano)
	payload, err := json.Marshal(spec)
	if err != nil {
		return spec, err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO desktop_arb_specs VALUES (?,?,?,?,?)", spec.ID, spec.ParentID, spec.DatasetID, spec.CreatedAt, payload)
	return spec, err
}

const selectArbSpecs = `SELECT s.id, s.parent_id, s.dataset_id, s.created_at, s.payload FROM desktop_arb_specs s`

// Dropping the final Z makes canonical UTC RFC3339Nano timestamps sort chronologically.
const orderArbSpecs = ` ORDER BY rtrim(s.created_at,'Z') DESC,s.id`

func readArbSpec(ctx context.Context, q queryer, id string) (engine.ArbSpec, error) {
	return scanArbSpec(q.QueryRowContext(ctx, selectArbSpecs+` WHERE s.id=?`, id))
}

func scanArbSpec(row rowScanner) (engine.ArbSpec, error) {
	var id, dataset, created string
	var parent sql.NullString
	var payload []byte
	var spec engine.ArbSpec
	if err := row.Scan(&id, &parent, &dataset, &created, &payload); err != nil {
		return spec, err
	}
	if err := json.Unmarshal(payload, &spec); err != nil {
		return spec, err
	}
	hash, err := identifyArbSpec(spec)
	if err != nil {
		return spec, err
	}
	if hash != id || spec.ID != id || spec.DatasetID != dataset || spec.CreatedAt != created ||
		(spec.ParentID != nil) != parent.Valid || parent.Valid && *spec.ParentID != parent.String {
		return spec, errors.New("frozen experiment fails its digest validation")
	}
	return spec, nil
}

func (s *Store) ArbSpec(ctx context.Context, id string) (engine.ArbSpec, error) {
	return readLocal(ctx, s, func() (engine.ArbSpec, error) { return readArbSpec(ctx, s.db, id) })
}
func (s *Store) ArbSpecs(ctx context.Context) ([]engine.ArbSpec, error) {
	return readLocalRows(ctx, s, scanArbSpec, selectArbSpecs+orderArbSpecs+` LIMIT 100`)
}

func (s *Store) ArbBaselines(ctx context.Context) ([]engine.ArbSpec, error) {
	return readLocalRows(ctx, s, scanArbSpec, selectArbSpecs+`
		WHERE json_extract(CAST(s.payload AS TEXT),'$.stressScenario') IS NULL`+orderArbSpecs+` LIMIT 100`)
}

func selectArbSample(meta model.ArbDataset, events []engine.MarketEvent, sample *engine.Sample) ([]engine.MarketEvent, error) {
	if sample == nil || sample.StartAt < meta.StartAt || sample.EndAt > meta.EndAt || sample.EndAt <= sample.StartAt {
		return nil, errors.New("sample must be an increasing interval inside the recorded dataset")
	}
	start := sort.Search(len(events), func(i int) bool { return events[i].ObservedAt >= sample.StartAt })
	end := sort.Search(len(events), func(i int) bool { return events[i].ObservedAt > sample.EndAt })
	if start >= end {
		return nil, errors.New("sample contains no recorded events")
	}
	return events[start:end], nil
}

func (s *Store) boundRules(ctx context.Context, spec engine.ArbSpec) (map[string]engine.InstrumentRule, error) {
	rules := map[string]engine.InstrumentRule{}
	for key, hash := range spec.RuleHashes {
		var raw []byte
		if err := s.db.QueryRowContext(ctx, "SELECT payload FROM desktop_arb_rules WHERE hash=? AND instrument=?", hash, key).Scan(&raw); err != nil {
			return nil, err
		}
		if datasetID(raw) != hash {
			return nil, errors.New("frozen instrument rule hash mismatch")
		}
		var r engine.InstrumentRule
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, err
		}
		rules[key] = r
	}
	return rules, nil
}

func (s *Store) ArbRun(ctx context.Context, id string) (model.ArbRun, error) {
	return readLocal(ctx, s, func() (model.ArbRun, error) { return readArbRun(ctx, s.db, id) })
}

func readArbRun(ctx context.Context, q queryer, id string) (model.ArbRun, error) {
	var r model.ArbRun
	var raw []byte
	var revision int
	if err := q.QueryRowContext(ctx, "SELECT payload,revision FROM desktop_arb_runs WHERE spec_id=?", id).Scan(&raw, &revision); err != nil {
		return r, err
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return r, err
	}
	r.Revision = revision
	return r, nil
}

func (s *Store) ArbRuns(ctx context.Context, limit int) ([]model.ArbRunSummary, error) {
	if limit < 1 || limit > 100 {
		return nil, errors.New("invalid run list limit")
	}
	return readLocal(ctx, s, func() ([]model.ArbRunSummary, error) {
		rows, err := s.db.QueryContext(ctx, `SELECT spec_id,status,
			coalesce(json_extract(CAST(payload AS TEXT),'$.eventCursor'),''),
			json_extract(CAST(payload AS TEXT),'$.report.outcomeId')
			FROM desktop_arb_runs ORDER BY rowid DESC LIMIT ?`, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		items := make([]model.ArbRunSummary, 0, limit)
		for rows.Next() {
			var r model.ArbRunSummary
			if err := rows.Scan(&r.RunID, &r.Status, &r.EventCursor, &r.OutcomeID); err != nil {
				return nil, err
			}
			items = append(items, r)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return items, nil
	})
}

func (s *Store) RunArb(ctx context.Context, id string, options model.ArbRunOptions) (model.ArbRun, error) {
	if options.StopAfter < 0 || options.CheckpointEvery < 0 {
		return model.ArbRun{}, errors.New("checkpoint budget cannot be negative")
	}
	run, err := s.runArb(ctx, id, options)
	if errors.Is(err, model.ErrReplay) {
		return model.ArbRun{}, err
	}
	return run, err
}

func (s *Store) runArb(ctx context.Context, id string, options model.ArbRunOptions) (model.ArbRun, error) {
	spec, err := s.ArbSpec(ctx, id)
	if err != nil {
		return model.ArbRun{}, err
	}
	prior, err := s.ArbRun(ctx, id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return prior, err
	}
	if prior.Report != nil {
		return prior, nil
	}
	if options.Resume && prior.Revision == 0 {
		return prior, errors.New("this experiment has no resumable checkpoint")
	}
	if spec.Implementation != engine.ArbImplementation() {
		return prior, errors.New("engine implementation changed; freeze a new experiment on this build")
	}
	meta, events, err := s.ArbDataset(ctx, spec.DatasetID)
	if err != nil {
		return prior, err
	}
	if !hasArbProvenance(meta, spec.Evidence.Dataset) {
		return prior, errors.New("frozen dataset quality or provenance changed")
	}
	events, err = selectArbSample(meta, events, spec.Sample)
	if err != nil {
		return prior, err
	}
	rules, err := s.boundRules(ctx, spec)
	if err != nil {
		return prior, err
	}
	sim, err := engine.NewArbEngine(spec, rules, meta.Quality.HasDepth)
	if err != nil {
		return prior, err
	}
	revision := prior.Revision
	run := model.ArbRun{RunID: id, Status: "running", Revision: revision}
	prefix := sha256.New()
	prefix.Write([]byte("newbeing-arbitrage-prefix-v1\n"))
	filled := 0
	current := 0
	every := options.CheckpointEvery
	if every == 0 {
		every = 500
	}
	for i, event := range events {
		if err := ctx.Err(); err != nil {
			return run, err
		}
		if err := sim.Apply(event); err != nil {
			return run, err
		}
		run.Applied, run.EventCursor = i+1, event.ID
		fills := sim.FillsSince(filled)
		for _, fill := range fills {
			raw, err := json.Marshal(fill)
			if err != nil {
				return run, err
			}
			prefix.Write(raw)
			prefix.Write([]byte("\n"))
		}
		filled += len(fills)
		if options.Resume && run.Applied <= prior.Applied {
			if run.Applied == prior.Applied && (prior.EventCursor != event.ID || prior.PrefixHash != arbCheckpointHash(event.ID, i+1, prefix.Sum(nil), sim)) {
				return prior, errors.New("checkpoint prefix diverged; saved run was preserved")
			}
			continue
		}
		current++
		stopping := options.StopAfter > 0 && current >= options.StopAfter
		if stopping || current%every == 0 {
			run.Status = "running"
			if stopping {
				run.Status = "paused"
			}
			run.PrefixHash = arbCheckpointHash(event.ID, i+1, prefix.Sum(nil), sim)
			if err := s.putArbRun(ctx, &run, nil); err != nil {
				return run, err
			}
			if stopping {
				return run, nil
			}
		}
	}
	if options.Resume && prior.Applied > len(events) {
		return prior, errors.New("checkpoint exceeds the recorded sample")
	}
	report := sim.Finish()
	reportRaw, err := json.Marshal(report)
	if err != nil {
		return run, err
	}
	report.OutcomeID = datasetID(reportRaw)
	run.Report, run.Status = &report, report.Status
	run.PrefixHash = ""
	if err := s.putArbRun(ctx, &run, sim.Fills()); err != nil {
		return run, err
	}
	return run, nil
}

func arbCheckpointHash(cursor string, count int, encoded []byte, sim *engine.ArbEngine) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d\n%s\n", count, cursor)
	h.Write(encoded)
	h.Write(sim.CheckpointState())
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Store) putArbRun(ctx context.Context, run *model.ArbRun, fills []engine.ArbFill) error {
	raw, err := json.Marshal(run)
	if err != nil {
		return err
	}
	err = s.writeLive(ctx, func(tx *sql.Tx) error {
		revision := run.Revision + 1
		result, err := tx.ExecContext(ctx, `INSERT INTO desktop_arb_runs VALUES (?,?,?,?) ON CONFLICT(spec_id)
			DO UPDATE SET revision=excluded.revision,status=excluded.status,payload=excluded.payload
			WHERE revision=? AND status IN ('running','paused')`, run.RunID, revision, run.Status, raw, run.Revision)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return model.ErrConflict
		}
		if run.Report == nil {
			return nil
		}
		statement, err := tx.PrepareContext(ctx, "INSERT INTO desktop_arb_fills VALUES (?,?,?)")
		if err != nil {
			return err
		}
		defer statement.Close()
		for i, fill := range fills {
			encoded, err := json.Marshal(fill)
			if err != nil {
				return err
			}
			if _, err := statement.ExecContext(ctx, run.RunID, i, encoded); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		run.Revision++
	}
	return err
}

func (s *Store) ArbFills(ctx context.Context, id string, offset, limit int) (model.ArbFillPage, error) {
	if offset < 0 || limit < 1 || limit > 500 {
		return model.ArbFillPage{}, errors.New("invalid fill page")
	}
	if err := s.LiveAllowed(ctx); err != nil {
		return model.ArbFillPage{}, err
	}
	var status string
	if err := s.db.QueryRowContext(ctx, "SELECT status FROM desktop_arb_runs WHERE spec_id=?", id).Scan(&status); err != nil {
		return model.ArbFillPage{}, err
	}
	if status == "running" || status == "paused" {
		if err := s.LiveAllowed(ctx); err != nil {
			return model.ArbFillPage{}, err
		}
		return model.ArbFillPage{}, errors.New("fills are published with the completed report")
	}
	items, err := readLocalList[engine.ArbFill](ctx, s, "SELECT payload FROM desktop_arb_fills WHERE spec_id=? AND sequence>=? ORDER BY sequence LIMIT ?", id, offset, limit+1)
	if err != nil {
		return model.ArbFillPage{}, err
	}
	page := model.ArbFillPage{Items: items}
	if len(items) > limit {
		next := offset + limit
		page.Next = &next
		page.Items = items[:limit]
	}
	return page, nil
}

func (s *Store) RunArbStress(ctx context.Context, id string, input engine.ArbStress) (model.ArbStressResult, error) {
	input.Label = strings.TrimSpace(input.Label)
	if input.Label == "" || len(input.Label) > 80 || input.Maker == nil && input.Taker == nil && input.Delay == nil && input.Fraction == nil && input.Size == nil {
		return model.ArbStressResult{}, errors.New("stress requires a label and a changed assumption")
	}
	if input.Size != nil && (input.Size.Exponent() < -30 || input.Size.Exponent() > 30 || input.Size.Sign() <= 0 || input.Size.GreaterThan(decimal.NewFromInt(1000000))) {
		return model.ArbStressResult{}, errors.New("invalid size multiplier")
	}
	spec, err := s.ArbSpec(ctx, id)
	if err != nil {
		return model.ArbStressResult{}, err
	}
	if spec.Stress != nil {
		return model.ArbStressResult{}, errors.New("select the baseline experiment")
	}
	base, err := s.ArbRun(ctx, id)
	if err != nil {
		return model.ArbStressResult{}, err
	}
	if base.Report == nil {
		return model.ArbStressResult{}, errors.New("finish the baseline before stress testing")
	}
	if spec.Implementation != engine.ArbImplementation() {
		return model.ArbStressResult{}, errors.New("baseline engine implementation changed")
	}
	meta, events, err := s.ArbDataset(ctx, spec.DatasetID)
	if err != nil {
		return model.ArbStressResult{}, err
	}
	events, err = selectArbSample(meta, events, spec.Sample)
	if err != nil {
		return model.ArbStressResult{}, err
	}
	rules, err := s.boundRules(ctx, spec)
	if err != nil {
		return model.ArbStressResult{}, err
	}
	if input.Fraction != nil || input.Size != nil {
		for _, leg := range spec.Legs {
			ok := slices.ContainsFunc(events, func(e engine.MarketEvent) bool {
				if e.Instrument != leg.Instrument || e.Quality != "ok" {
					return false
				}
				if leg.PostOnly {
					return e.Kind == "trade" && e.Payload.Quantity.Sign() > 0
				}
				if e.Kind == "book-delta" {
					return e.Payload.Quantity.Sign() > 0
				}
				if e.Kind != "book-snapshot" {
					return false
				}
				if leg.Side == "buy" {
					return len(e.Payload.Asks) > 0
				}
				return len(e.Payload.Bids) > 0
			})
			if !ok {
				return model.ArbStressResult{}, fmt.Errorf("stress requires recorded size for leg %s", leg.ID)
			}
		}
	}
	spec.ParentID, spec.Stress = &id, &input
	if input.Maker != nil {
		spec.Execution.Maker = *input.Maker
	}
	if input.Taker != nil {
		spec.Execution.Taker = *input.Taker
	}
	if input.Delay != nil {
		spec.Execution.OrderDelay = *input.Delay
	}
	if input.Fraction != nil {
		spec.Execution.BookFraction = input.Fraction
	}
	if input.Size != nil {
		for i := range spec.Legs {
			spec.Legs[i].Quantity = spec.Legs[i].Quantity.Mul(*input.Size)
		}
	}
	if _, err := engine.NewArbEngine(spec, rules, meta.Quality.HasDepth); err != nil {
		return model.ArbStressResult{}, err
	}
	err = s.writeLive(ctx, func(tx *sql.Tx) error {
		var err error
		spec, err = putArbSpec(ctx, tx, spec)
		return err
	})
	if err != nil {
		return model.ArbStressResult{}, err
	}
	run, err := s.RunArb(ctx, spec.ID, model.ArbRunOptions{})
	if err != nil {
		return model.ArbStressResult{}, err
	}
	return model.ArbStressResult{Scenario: input, Outcome: run.Report, Delta: arbStressDelta(base.Report, run.Report)}, nil
}

func arbStressDelta(base, other *engine.ArbReport) *decimal.Decimal {
	if base == nil || other == nil || base.Status != "completed" || other.Status != "completed" ||
		base.Evidence.State == "invalid" || other.Evidence.State == "invalid" ||
		!base.PnL.Reconciled || !other.PnL.Reconciled || base.PnL.Net == nil || other.PnL.Net == nil ||
		base.PnL.Currency == nil || other.PnL.Currency == nil || *base.PnL.Currency != *other.PnL.Currency {
		return nil
	}
	delta := other.PnL.Net.Sub(*base.PnL.Net)
	return &delta
}

func (s *Store) ArbComparison(ctx context.Context, id string, offset, limit int) (model.ArbComparison, error) {
	if offset < 0 || limit < 1 || limit > 100 {
		return model.ArbComparison{}, errors.New("invalid stress page")
	}
	out, err := s.arbComparison(ctx, id, offset, limit)
	if errors.Is(err, model.ErrReplay) {
		return model.ArbComparison{}, err
	}
	return out, err
}

func (s *Store) arbComparison(ctx context.Context, id string, offset, limit int) (model.ArbComparison, error) {
	spec, err := s.ArbSpec(ctx, id)
	if err != nil {
		return model.ArbComparison{}, err
	}
	baselineID := id
	if spec.Stress != nil {
		baselineID = *spec.ParentID
	}
	base, err := s.ArbRun(ctx, baselineID)
	if err != nil {
		return model.ArbComparison{}, err
	}
	if base.Report == nil {
		return model.ArbComparison{}, errors.New("baseline report is unavailable")
	}
	out := model.ArbComparison{Baseline: base.Report, Scenarios: []model.ArbStressResult{}}
	children, err := readLocalRows(ctx, s, scanArbSpec, selectArbSpecs+` JOIN desktop_arb_runs r ON r.spec_id=s.id
		WHERE s.parent_id=? AND r.status NOT IN ('running','paused') AND json_extract(CAST(s.payload AS TEXT),'$.stressScenario') IS NOT NULL`+
		orderArbSpecs+` LIMIT ? OFFSET ?`, baselineID, limit+1, offset)
	if err != nil {
		return out, err
	}
	if len(children) > limit {
		next := offset + limit
		out.Next = &next
		children = children[:limit]
	}
	appendOutcome := func(child engine.ArbSpec) (model.ArbStressResult, error) {
		r, err := s.ArbRun(ctx, child.ID)
		if err != nil {
			return model.ArbStressResult{}, err
		}
		return model.ArbStressResult{Scenario: *child.Stress, Outcome: r.Report, Delta: arbStressDelta(base.Report, r.Report)}, nil
	}
	for _, child := range children {
		outcome, err := appendOutcome(child)
		if err != nil {
			return out, err
		}
		out.Scenarios = append(out.Scenarios, outcome)
	}
	if spec.Stress != nil {
		selected, err := appendOutcome(spec)
		if err != nil {
			return out, err
		}
		out.Selected = &selected
	}
	return out, nil
}

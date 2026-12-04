package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/shopspring/decimal"
)

const maxRecordedEvents = 50_000

func (s *Store) SaveArbEvidence(ctx context.Context, events []engine.MarketEvent, rules []engine.InstrumentRule) (model.ArbDataset, error) {
	if len(events) == 0 || len(events) > maxRecordedEvents {
		return model.ArbDataset{}, errors.New("invalid event dataset size")
	}
	for _, event := range events {
		if err := boundEventDecimals(event.Payload); err != nil {
			return model.ArbDataset{}, err
		}
	}
	payload, err := json.Marshal(events)
	if err != nil {
		return model.ArbDataset{}, err
	}
	if len(payload) > 64<<20 {
		return model.ArbDataset{}, errors.New("event dataset exceeds 64 MiB")
	}
	id := datasetID(payload)
	meta := model.ArbDataset{
		EventDatasetInfo: model.EventDatasetInfo{
			ID:      id,
			Events:  len(events),
			StartAt: events[0].ObservedAt,
			EndAt:   events[len(events)-1].ObservedAt,
		},
		CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Quality:   engine.InspectArbEvents(events),
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		for _, r := range rules {
			if _, err := putRule(ctx, tx, r); err != nil {
				return err
			}
		}
		existing, err := decode[model.ArbDataset](tx.QueryRowContext(ctx, "SELECT metadata FROM desktop_arb_datasets WHERE id=?", id))
		if err == nil {
			meta = existing
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		raw, err := json.Marshal(meta)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO desktop_arb_datasets VALUES (?,?,?,?)", id, meta.CreatedAt, raw, payload)
		return err
	})
	return meta, err
}

func boundEventDecimals(p engine.EventPayload) error {
	check := func(v decimal.Decimal) bool { return v.Exponent() >= -80 && v.Exponent() <= 80 && v.NumDigits() <= 80 }
	for _, v := range []decimal.Decimal{p.Price, p.Amount, p.Quantity, p.Rate} {
		if !check(v) {
			return errors.New("event decimal exceeds supported precision")
		}
	}
	for _, v := range []*decimal.Decimal{p.Bid, p.Ask} {
		if v != nil && !check(*v) {
			return errors.New("quote decimal exceeds supported precision")
		}
	}
	for _, side := range [][]engine.BookLevel{p.Bids, p.Asks} {
		if len(side) > 1000 {
			return errors.New("event depth exceeds 1000 levels per side")
		}
		for _, l := range side {
			if !check(l.Price) || !check(l.Quantity) {
				return errors.New("depth decimal exceeds supported precision")
			}
		}
	}
	return nil
}

func (s *Store) PublishArbRule(ctx context.Context, r engine.InstrumentRule) (model.PublishedRule, error) {
	var out model.PublishedRule
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		var err error
		out, err = putRule(ctx, tx, r)
		return err
	})
	return out, err
}

func putRule(ctx context.Context, tx *sql.Tx, r engine.InstrumentRule) (model.PublishedRule, error) {
	if err := engine.ValidateInstrument(r); err != nil {
		return model.PublishedRule{}, err
	}
	if r.Version == 0 {
		prior, err := decode[engine.InstrumentRule](tx.QueryRowContext(ctx, "SELECT payload FROM desktop_arb_rules WHERE instrument=? ORDER BY version DESC LIMIT 1", r.Key))
		switch {
		case err == nil:
			r.Version = prior.Version
			// Observation times are metadata; repeated captures reuse the same effective rule.
			candidate := r
			candidate.Source, candidate.EffectiveAt = prior.Source, prior.EffectiveAt
			candidateRaw, err := json.Marshal(candidate)
			if err != nil {
				return model.PublishedRule{}, err
			}
			priorRaw, err := json.Marshal(prior)
			if err != nil {
				return model.PublishedRule{}, err
			}
			if datasetID(candidateRaw) == datasetID(priorRaw) {
				return model.PublishedRule{Hash: datasetID(priorRaw), Rule: prior}, nil
			}
			r.Version++
		case errors.Is(err, sql.ErrNoRows):
			r.Version = 1
		default:
			return model.PublishedRule{}, err
		}
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return model.PublishedRule{}, err
	}
	hash := datasetID(raw)
	var existing string
	err = tx.QueryRowContext(ctx, "SELECT hash FROM desktop_arb_rules WHERE instrument=? AND version=?", r.Key, r.Version).Scan(&existing)
	switch {
	case err == nil:
		if existing != hash {
			return model.PublishedRule{}, errors.New("instrument rule version is immutable")
		}
	case errors.Is(err, sql.ErrNoRows):
		if _, err = tx.ExecContext(ctx, "INSERT INTO desktop_arb_rules VALUES (?,?,?,?)", hash, r.Key, r.Version, raw); err != nil {
			return model.PublishedRule{}, err
		}
	default:
		return model.PublishedRule{}, err
	}
	return model.PublishedRule{Hash: hash, Rule: r}, nil
}

func (s *Store) ArbRules(ctx context.Context, key string) ([]model.PublishedRule, error) {
	if err := s.LiveAllowed(ctx); err != nil {
		return nil, err
	}
	result, err := arbRules(ctx, s.db, key)
	if err != nil {
		return nil, err
	}
	return result, s.LiveAllowed(ctx)
}

type rowsQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func arbRules(ctx context.Context, q rowsQuery, key string) ([]model.PublishedRule, error) {
	rows, err := q.QueryContext(ctx, `SELECT hash,payload FROM desktop_arb_rules WHERE (?='' OR instrument=?) ORDER BY instrument,version DESC`, key, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.PublishedRule{}
	for rows.Next() {
		var r model.PublishedRule
		var payload []byte
		if err := rows.Scan(&r.Hash, &payload); err != nil {
			return nil, err
		}
		if datasetID(payload) != r.Hash {
			return nil, errors.New("instrument rule hash mismatch")
		}
		if err := json.Unmarshal(payload, &r.Rule); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) ArbDatasets(ctx context.Context) ([]model.ArbDataset, error) {
	return readLocalList[model.ArbDataset](ctx, s, `SELECT metadata FROM desktop_arb_datasets ORDER BY created_at DESC LIMIT 100`)
}

func (s *Store) ArbDataset(ctx context.Context, id string) (model.ArbDataset, []engine.MarketEvent, error) {
	if err := s.LiveAllowed(ctx); err != nil {
		return model.ArbDataset{}, nil, err
	}
	meta, events, err := readArbDataset(ctx, s.db, id)
	if err != nil {
		return meta, nil, err
	}
	return meta, events, s.LiveAllowed(ctx)
}

func readArbDataset(ctx context.Context, q queryer, id string) (model.ArbDataset, []engine.MarketEvent, error) {
	var raw, payload []byte
	if err := q.QueryRowContext(ctx, "SELECT metadata,events FROM desktop_arb_datasets WHERE id=?", id).Scan(&raw, &payload); err != nil {
		return model.ArbDataset{}, nil, err
	}
	var meta model.ArbDataset
	var events []engine.MarketEvent
	if err := json.Unmarshal(raw, &meta); err != nil {
		return meta, nil, err
	}
	if datasetID(payload) != id || meta.ID != id {
		return meta, nil, errors.New("event dataset hash mismatch")
	}
	if err := json.Unmarshal(payload, &events); err != nil {
		return meta, nil, err
	}
	if len(events) == 0 || len(events) != meta.Events || events[0].ObservedAt != meta.StartAt || events[len(events)-1].ObservedAt != meta.EndAt {
		return meta, nil, errors.New("event dataset metadata mismatch")
	}
	meta.Quality = engine.InspectArbEvents(events)
	return meta, events, nil
}

func readLocalList[T any](ctx context.Context, s *Store, query string, args ...any) ([]T, error) {
	if err := s.LiveAllowed(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []T{}
	for rows.Next() {
		var raw []byte
		var item T
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, s.LiveAllowed(ctx)
}

func (s *Store) RecordedOpportunities(ctx context.Context, id string, buy, sell *decimal.Decimal) (model.OpportunityReport, error) {
	meta, events, err := s.ArbDataset(ctx, id)
	if err != nil {
		return model.OpportunityReport{}, err
	}
	if !meta.Quality.Usable {
		return model.OpportunityReport{}, errors.New("recorded event dataset failed quality checks")
	}
	rules := []engine.InstrumentRule{}
	for _, key := range meta.Quality.Instruments {
		records, err := s.ArbRules(ctx, key)
		if err != nil {
			return model.OpportunityReport{}, err
		}
		for _, rec := range records {
			rules = append(rules, rec.Rule)
		}
	}
	ops, err := engine.RecordedOpportunities(events, rules, buy, sell)
	if err != nil {
		return model.OpportunityReport{}, err
	}
	return model.OpportunityReport{
		EventDatasetInfo: meta.EventDatasetInfo, Provenance: meta.Quality.Provenance, Items: ops,
	}, s.LiveAllowed(ctx)
}

// DecodeArbEvidence accepts the portable capture envelope and bounds the input
// before any records enter the immutable store.
func DecodeArbEvidence(r io.Reader) ([]engine.MarketEvent, []engine.InstrumentRule, error) {
	var data struct {
		Events []engine.MarketEvent    `json:"events"`
		Rules  []engine.InstrumentRule `json:"instruments"`
	}
	limited := &io.LimitedReader{R: r, N: (64 << 20) + 1}
	dec := json.NewDecoder(limited)
	if err := dec.Decode(&data); err != nil {
		if limited.N == 0 {
			return nil, nil, errors.New("recorded event JSON exceeds 64 MiB")
		}
		return nil, nil, err
	}
	err := dec.Decode(new(json.RawMessage))
	if limited.N == 0 {
		return nil, nil, errors.New("recorded event JSON exceeds 64 MiB")
	}
	if !errors.Is(err, io.EOF) {
		return nil, nil, errors.New("trailing data after event document")
	}
	if len(data.Events) == 0 || len(data.Rules) > 2000 {
		return nil, nil, fmt.Errorf("invalid capture envelope")
	}
	return data.Events, data.Rules, nil
}

func hasArbProvenance(meta model.ArbDataset, source string) bool {
	return meta.Quality.Usable && slices.Contains(meta.Quality.Provenance, source)
}

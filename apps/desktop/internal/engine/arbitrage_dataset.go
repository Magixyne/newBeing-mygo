package engine

import (
	"crypto/sha256"
	"embed"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

//go:embed arbitrage.go arbitrage_types.go arbitrage_evidence.go arbitrage_dataset.go opportunities.go
var arbitrageSources embed.FS

func ArbImplementation() string {
	sum := sha256.New()
	files, err := arbitrageSources.ReadDir(".")
	if err != nil {
		panic(err)
	}
	for _, file := range files {
		data, err := arbitrageSources.ReadFile(file.Name())
		if err != nil {
			panic(err)
		}
		io.WriteString(sum, file.Name()+"\x00")
		sum.Write(data)
	}
	return fmt.Sprintf("%s:%x", ArbitrageVersion, sum.Sum(nil))
}

type EventIssue struct {
	Code    string `json:"code"`
	EventID string `json:"eventId"`
	Detail  string `json:"detail"`
	State   string `json:"state"`
}

type EventQuality struct {
	Events      int          `json:"events"`
	Usable      bool         `json:"usable"`
	Issues      []EventIssue `json:"issues"`
	HasDepth    bool         `json:"hasDepth"`
	HasTrades   bool         `json:"hasTrades"`
	Funding     int          `json:"fundingSettlements"`
	Rules       int          `json:"rules"`
	Provenance  []string     `json:"provenance"`
	Instruments []string     `json:"instruments"`
}

func InspectArbEvents(events []MarketEvent) EventQuality {
	out := EventQuality{Events: len(events), Usable: len(events) > 0, Issues: []EventIssue{}}
	seen := map[string]bool{}
	streams := map[string]int64{}
	sources, keys := map[string]bool{}, map[string]bool{}
	var observed int64
	add := func(event, code, detail, state string) {
		out.Issues = append(out.Issues, EventIssue{code, event, detail, state})
		if state == "invalid" {
			out.Usable = false
		}
	}
	for _, e := range events {
		p := e.Payload
		sources[e.Provenance] = true
		keys[e.Instrument] = true
		if e.ID == "" || len(e.ID) > 200 || len(e.Instrument) > 200 || e.Kind != p.Kind || !slices.Contains(arbVenues, e.Venue) ||
			!strings.HasPrefix(e.Instrument, e.Venue+":") || !slices.Contains(arbProvenances, e.Provenance) ||
			!slices.Contains([]string{"ok", "stale", "suspect"}, e.Quality) || e.ObservedAt < 0 || e.ObservedAt > maxArbTime ||
			e.ExchangeTime != nil && (*e.ExchangeTime < 0 || *e.ExchangeTime > maxArbTime) ||
			e.TimePrecision != nil && *e.TimePrecision <= 0 || e.Sequence != nil && *e.Sequence < 0 {
			add(e.ID, "INVALID_EVENT", "Invalid event identity, time, venue or provenance.", "invalid")
			continue
		}
		if seen[e.ID] {
			add(e.ID, "DUPLICATE_EVENT", "Event ID repeats an earlier event.", "invalid")
			continue
		}
		seen[e.ID] = true
		if e.ObservedAt < observed {
			add(e.ID, "OUT_OF_ORDER", "Local receive time regresses.", "invalid")
		}
		observed = max(observed, e.ObservedAt)
		if e.TimePrecision == nil {
			add(e.ID, "UNKNOWN_PRECISION", "Source did not publish time precision.", "missing")
		}
		if e.Sequence != nil {
			stream := e.Instrument + ":" + e.Kind
			if prev, ok := streams[stream]; ok {
				switch {
				case *e.Sequence <= prev:
					add(e.ID, "OUT_OF_ORDER", "Sequence repeats or regresses.", "invalid")
				case *e.Sequence-prev > 1:
					add(e.ID, "SEQUENCE_GAP", "Sequence skipped recorded updates.", "missing")
				}
			}
			streams[stream] = *e.Sequence
			if e.Kind == "book-snapshot" {
				streams[e.Instrument+":book-delta"] = *e.Sequence
			}
		}
		valid := true
		switch p.Kind {
		case "book-snapshot":
			out.HasDepth = true
			for _, side := range [][]BookLevel{p.Bids, p.Asks} {
				prices := map[string]bool{}
				for _, level := range side {
					if !arbPrice(level.Price) || !arbNonnegative(level.Quantity) {
						valid = false
						break
					}
					price := level.Price.String()
					if prices[price] {
						valid = false
						break
					}
					prices[price] = true
				}
			}
		case "book-delta":
			out.HasDepth = true
			valid = (p.Side == "bid" || p.Side == "ask") && arbPrice(p.Price) && arbNonnegative(p.Quantity)
		case "trade":
			out.HasTrades = true
			valid = p.TradeID != "" && arbPrice(p.Price) && arbPrice(p.Quantity) && slices.Contains([]string{"buy", "sell", "unknown"}, p.Aggressor)
		case "quote":
			valid = arbPriceOrNil(p.Bid) && arbPriceOrNil(p.Ask) && (p.Bid == nil || p.Ask == nil || !p.Bid.GreaterThan(*p.Ask))
			if e.ExchangeTime != nil && e.ObservedAt-*e.ExchangeTime > 30_000 {
				add(e.ID, "STALE_QUOTE", "Quote arrived more than thirty seconds after publication.", "invalid")
			}
		case "mark", "index":
			valid = arbPrice(p.Price)
		case "official-settlement":
			valid = arbNonnegative(p.Price) && p.Currency != ""
		case "funding-settlement":
			out.Funding++
			valid = arbNumber(p.Rate) && arbNumber(p.Amount) && p.Currency != ""
		case "rule-change":
			out.Rules++
			valid = p.SpecKey != ""
		case "halt", "resume":
		default:
			valid = false
		}
		if !valid {
			add(e.ID, "INVALID_PAYLOAD", "Invalid or unsupported event payload.", "invalid")
		}
	}
	if sources["test-fixture"] && len(sources) > 1 {
		add("", "MIXED_PROVENANCE", "Fixture events cannot be mixed with recorded data.", "invalid")
	}
	out.Provenance = slices.Sorted(maps.Keys(sources))
	out.Instruments = slices.Sorted(maps.Keys(keys))
	return out
}

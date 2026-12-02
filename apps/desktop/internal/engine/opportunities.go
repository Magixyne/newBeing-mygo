package engine

import (
	"errors"
	"slices"
	"strings"

	"github.com/shopspring/decimal"
)

type BookLevel struct {
	Price    decimal.Decimal `json:"price"`
	Quantity decimal.Decimal `json:"quantity"`
}

type MarketEvent struct {
	ID            string       `json:"id"`
	Kind          string       `json:"kind"`
	Instrument    string       `json:"instrumentKey"`
	Venue         string       `json:"venue"`
	ObservedAt    int64        `json:"observedAt"`
	ExchangeTime  *int64       `json:"exchangeTime"`
	Sequence      *int64       `json:"sequence"`
	Quality       string       `json:"quality"`
	Provenance    string       `json:"provenance"`
	Payload       EventPayload `json:"payload"`
	TimePrecision *int64       `json:"timePrecisionMs"`
	Collector     string       `json:"collectorVersion"`
}

type EventPayload struct {
	Kind           string           `json:"kind"`
	Bids           []BookLevel      `json:"bids,omitempty"`
	Asks           []BookLevel      `json:"asks,omitempty"`
	Price          decimal.Decimal  `json:"price,omitempty,omitzero"`
	Quantity       decimal.Decimal  `json:"quantity,omitempty,omitzero"`
	Side           string           `json:"side,omitempty"`
	Bid            *decimal.Decimal `json:"bid,omitempty"`
	Ask            *decimal.Decimal `json:"ask,omitempty"`
	Aggressor      string           `json:"aggressor,omitempty"`
	TradeID        string           `json:"tradeId,omitempty"`
	Rate           decimal.Decimal  `json:"rate,omitempty,omitzero"`
	Amount         decimal.Decimal  `json:"amount,omitempty,omitzero"`
	Currency       string           `json:"currency,omitempty"`
	SettlementTime int64            `json:"settlementTime,omitempty"`
	SpecKey        string           `json:"specKey,omitempty"`
	Summary        string           `json:"summary,omitempty"`
	Reason         string           `json:"reason,omitempty"`
}

type InstrumentRule struct {
	Key             string           `json:"key"`
	Product         string           `json:"productId"`
	Venue           string           `json:"venue"`
	Underlying      string           `json:"underlying"`
	Quote           string           `json:"quoteCurrency"`
	Settle          string           `json:"settlementCurrency"`
	Multiplier      decimal.Decimal  `json:"contractMultiplier"`
	Version         int              `json:"version"`
	EffectiveAt     int64            `json:"effectiveAt"`
	SupersededAt    *int64           `json:"supersededAt"`
	Source          RuleSource       `json:"source"`
	MarketType      string           `json:"marketType"`
	QuantityUnit    string           `json:"quantityUnit"`
	QuantityStep    decimal.Decimal  `json:"quantityStep"`
	MinimumQuantity decimal.Decimal  `json:"minimumQuantity"`
	PriceTick       decimal.Decimal  `json:"priceTick"`
	MinimumNotional *decimal.Decimal `json:"minimumNotional"`
	MarginCurrency  *string          `json:"marginCurrency"`
	Funding         *FundingTerms    `json:"funding"`
	Expiry          *ExpiryTerms     `json:"expiry"`
	Conversion      *ConversionRule  `json:"conversion"`
}

type RuleSource struct {
	URI          string `json:"uri"`
	PublishedAt  *int64 `json:"publishedAt"`
	ObservedAt   int64  `json:"observedAt"`
	RawHash      string `json:"rawHash"`
	Confirmation string `json:"confirmation"`
}

type FundingTerms struct {
	Rate        decimal.Decimal `json:"rate"`
	Interval    int64           `json:"intervalMs"`
	Settlements []int64         `json:"settlements"`
}

type ExpiryTerms struct {
	At            int64            `json:"at"`
	Settlement    string           `json:"settlement"`
	OfficialPrice *decimal.Decimal `json:"officialPrice"`
}

type ConversionRule struct {
	Kind        string          `json:"kind"`
	Ratio       decimal.Decimal `json:"ratio"`
	EffectiveAt int64           `json:"effectiveAt"`
}

type OpportunityLeg struct {
	Instrument string          `json:"instrumentKey"`
	Venue      string          `json:"venue"`
	Price      decimal.Decimal `json:"price"`
	Units      decimal.Decimal `json:"quantityUnits"`
	ObservedAt int64           `json:"observedAt"`
}

type Opportunity struct {
	Buy        OpportunityLeg   `json:"buy"`
	Sell       OpportunityLeg   `json:"sell"`
	Underlying string           `json:"underlying"`
	Quote      string           `json:"quoteCurrency"`
	Settle     string           `json:"settlementCurrency"`
	Gross      decimal.Decimal  `json:"grossSpread"`
	Net        *decimal.Decimal `json:"netSpread"`
	Executable decimal.Decimal  `json:"executableUnits"`
	ObservedAt int64            `json:"observedAt"`
}

func RecordedOpportunities(events []MarketEvent, rules []InstrumentRule, buyFee, sellFee *decimal.Decimal) ([]Opportunity, error) {
	if (buyFee == nil) != (sellFee == nil) || buyFee != nil && (buyFee.Sign() < 0 || sellFee.Sign() < 0 ||
		buyFee.GreaterThan(decimal.New(1, -1)) || sellFee.GreaterThan(decimal.New(1, -1))) {
		return nil, errors.New("supply both taker fees between zero and 10%, or omit both")
	}
	if len(events) == 0 {
		return nil, errors.New("an event dataset is required")
	}
	latest := make(map[string]MarketEvent)
	seen := make(map[string]bool)
	sequence := make(map[string]int64)
	var prev int64
	fixture := events[0].Provenance == "test-fixture"
	for _, e := range events {
		if e.ID == "" || e.Instrument == "" || e.Venue == "" || seen[e.ID] || e.ObservedAt < prev ||
			e.Kind != e.Payload.Kind || (e.Provenance == "test-fixture") != fixture {
			return nil, errors.New("invalid event identity, arrival order or mixed fixture provenance")
		}
		seen[e.ID], prev = true, e.ObservedAt
		stream := e.Instrument + ":" + e.Kind
		if e.Sequence != nil {
			if prior, ok := sequence[stream]; ok && *e.Sequence <= prior {
				return nil, errors.New("recorded stream sequence repeats or regresses")
			}
			sequence[stream] = *e.Sequence
		}
		if e.Kind == "quote" && e.ExchangeTime != nil && e.ObservedAt-*e.ExchangeTime > 30_000 {
			return nil, errors.New("recorded dataset contains a stale quote")
		}
		if e.Kind != "book-snapshot" {
			continue
		}
		if e.Sequence != nil {
			sequence[e.Instrument+":book-delta"] = *e.Sequence
		}
		if e.Quality != "ok" || len(e.Payload.Bids) == 0 || len(e.Payload.Asks) == 0 {
			delete(latest, e.Instrument)
		} else {
			latest[e.Instrument] = e
		}
	}
	type currency struct{ underlying, quote, settle string }
	type top struct{ buy, sell OpportunityLeg }
	groups := map[currency][]top{}
	revisions := map[string][]InstrumentRule{}
	for _, r := range rules {
		revisions[r.Key] = append(revisions[r.Key], r)
	}
	for key, e := range latest {
		var rule InstrumentRule
		for _, r := range revisions[key] {
			if r.Version > rule.Version && r.Source.ObservedAt <= e.ObservedAt && r.EffectiveAt <= e.ObservedAt && (r.SupersededAt == nil || e.ObservedAt < *r.SupersededAt) {
				rule = r
			}
		}
		if rule.Venue != e.Venue || rule.Multiplier.Sign() <= 0 || rule.Underlying == "" || rule.Quote == "" || rule.Settle == "" {
			continue
		}
		bid, ask := e.Payload.Bids[0], e.Payload.Asks[0]
		if !safeBookValue(bid.Price) || !safeBookValue(ask.Price) || !safeBookValue(bid.Quantity) || !safeBookValue(ask.Quantity) || ask.Price.LessThan(bid.Price) || bid.Quantity.Sign() <= 0 || ask.Quantity.Sign() <= 0 {
			continue
		}
		group := currency{rule.Underlying, rule.Quote, rule.Settle}
		buy := OpportunityLeg{key, e.Venue, ask.Price, ask.Quantity.Mul(rule.Multiplier), e.ObservedAt}
		sell := OpportunityLeg{key, e.Venue, bid.Price, bid.Quantity.Mul(rule.Multiplier), e.ObservedAt}
		groups[group] = append(groups[group], top{buy, sell})
	}
	result := []Opportunity{}
	pairs := 0
	for group, tops := range groups {
		if len(tops) > 500 || pairs+len(tops)*len(tops) > 250000 {
			return nil, errors.New("too many simultaneously comparable books in the recorded dataset")
		}
		pairs += len(tops) * len(tops)
		for _, buyer := range tops {
			for _, seller := range tops {
				dist := buyer.buy.ObservedAt - seller.sell.ObservedAt
				if buyer.buy.Venue == seller.sell.Venue || dist < -30_000 || dist > 30_000 {
					continue
				}
				gross := seller.sell.Price.Sub(buyer.buy.Price)
				o := Opportunity{Buy: buyer.buy, Sell: seller.sell, Underlying: group.underlying, Quote: group.quote, Settle: group.settle, Gross: gross,
					Executable: decimal.Min(buyer.buy.Units, seller.sell.Units), ObservedAt: max(buyer.buy.ObservedAt, seller.sell.ObservedAt)}
				if buyFee != nil {
					net := gross.Sub(buyer.buy.Price.Mul(*buyFee)).Sub(seller.sell.Price.Mul(*sellFee))
					o.Net = &net
				}
				result = append(result, o)
			}
		}
	}
	score := func(o Opportunity) decimal.Decimal {
		if o.Net != nil {
			return *o.Net
		}
		return o.Gross
	}
	slices.SortFunc(result, func(a, b Opportunity) int {
		if s := score(b).Cmp(score(a)); s != 0 {
			return s
		}
		if s := strings.Compare(a.Buy.Instrument, b.Buy.Instrument); s != 0 {
			return s
		}
		return strings.Compare(a.Sell.Instrument, b.Sell.Instrument)
	})
	return result[:min(40, len(result))], nil
}

func safeBookValue(v decimal.Decimal) bool {
	return v.Sign() > 0 && v.Exponent() >= -24 && v.Exponent() <= 24 && v.NumDigits() <= 48
}

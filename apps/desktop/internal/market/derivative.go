package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/shopspring/decimal"
)

const okxAPI = "https://www.okx.com/api/v5"
const deribitAPI = "https://www.deribit.com/api/v2/public"

type nativeRow map[string]json.RawMessage

func (r nativeRow) string(key string) string {
	var v string
	_ = json.Unmarshal(r[key], &v)
	return v
}

func (r nativeRow) integer(key string) int64 {
	v, err := marketInteger(r[key])
	if err != nil {
		return 0
	}
	return v
}

func (r nativeRow) decimal(key string) decimal.Decimal {
	return nativeDecimal(strings.Trim(string(r[key]), `"`))
}

func nativeDecimal(raw string) decimal.Decimal {
	if len(raw) > 48 {
		return decimal.Zero
	}
	v, err := decimal.NewFromString(raw)
	if err != nil || v.Exponent() < -32 || v.Exponent() > 32 {
		return decimal.Zero
	}
	return v
}

func (c *Client) okx(ctx context.Context, path string, query url.Values, to any) error {
	data, err := c.okxPayload(ctx, path, query)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, to)
}

func (c *Client) okxPayload(ctx context.Context, path string, query url.Values) (json.RawMessage, error) {
	var reply struct {
		Code string
		Msg  string
		Data json.RawMessage
	}
	if err := c.get(ctx, okxAPI+path, query, &reply); err != nil {
		return nil, err
	}
	if reply.Code != "0" {
		return nil, fmt.Errorf("OKX %s: %s", reply.Code, reply.Msg)
	}
	return reply.Data, nil
}

func (c *Client) deribit(ctx context.Context, path string, query url.Values, to any) error {
	data, err := c.deribitPayload(ctx, path, query)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, to)
}

func (c *Client) deribitPayload(ctx context.Context, path string, query url.Values) (json.RawMessage, error) {
	var reply struct {
		Error *struct {
			Code    int
			Message string
		}
		Result json.RawMessage
	}
	if err := c.get(ctx, deribitAPI+path, query, &reply); err != nil {
		return nil, err
	}
	if reply.Error != nil {
		return nil, fmt.Errorf("Deribit %d: %s", reply.Error.Code, reply.Error.Message)
	}
	return reply.Result, nil
}

func normalizeContract(r nativeRow, venue, kind string) (engine.Instrument, bool) {
	i := engine.Instrument{Venue: venue, Kind: kind}
	if venue == "okx" {
		i.NativeID, i.Base, i.Settle = r.string("instId"), r.string("ctValCcy"), r.string("settleCcy")
		i.Linear, i.Active = r.string("ctType") == "linear", r.string("state") == "live"
		if !i.Linear || i.Settle != "USDT" || i.Base == i.Settle || (kind == "perpetual" && r.string("instType") != "SWAP") ||
			(kind == "future" && r.string("instType") != "FUTURES") || r.decimal("ctMult").Sign() <= 0 {
			return i, false
		}
		i.Quote, i.Size = i.Settle, r.decimal("ctVal").Mul(r.decimal("ctMult"))
		i.QuantityStep, i.MinQty, i.Tick = r.decimal("lotSz"), r.decimal("minSz"), r.decimal("tickSz")
		if kind == "future" {
			i.Expiry = r.integer("expTime")
		}
	} else {
		i.NativeID, i.Base, i.Quote, i.Settle = r.string("instrument_name"), r.string("base_currency"), r.string("counter_currency"), r.string("settlement_currency")
		i.Active, i.Linear = string(r["is_active"]) == "true", r.string("instrument_type") == "linear" && i.Settle == "USDC"
		i.Size, i.Tick, i.Expiry = r.decimal("contract_size"), r.decimal("tick_size"), r.integer("expiration_timestamp")
		if r.string("kind") != kind || i.Size.Sign() <= 0 || strings.HasSuffix(i.NativeID, "-PERPETUAL") {
			return i, false
		}
		if kind == "future" && (!i.Linear || i.Expiry > 4102444800000) {
			return i, false
		}
		if kind == "option" {
			coin := r.string("instrument_type") == "reversed" && (i.Base == "BTC" || i.Base == "ETH") && i.Base == i.Settle
			i.Strike, i.Right = r.decimal("strike"), r.string("option_type")
			if (!i.Linear && !coin) || i.Strike.Sign() <= 0 || i.Right != "call" && i.Right != "put" {
				return i, false
			}
			var steps []nativeRow
			if len(r["tick_size_steps"]) != 0 && json.Unmarshal(r["tick_size_steps"], &steps) != nil {
				return i, false
			}
			for _, step := range steps {
				i.TickSteps = append(i.TickSteps, engine.TickStep{Above: step.decimal("above_price"), Size: step.decimal("tick_size")})
			}
		}
		i.QuantityStep = r.decimal("min_trade_amount").DivRound(i.Size, 24)
		i.MinQty = i.QuantityStep
	}
	i.ID = venue + ":" + kind + ":" + i.NativeID
	return i, i.NativeID != "" && i.Base != "" && i.Quote != "" && i.Size.Sign() > 0 && (kind == "perpetual" || i.Expiry > 0)
}

func (c *Client) Instruments(ctx context.Context, kind, query string) ([]engine.Instrument, error) {
	if len(query) > 80 || (kind != "perpetual" && kind != "future" && kind != "option") {
		return nil, errors.New("invalid derivatives query")
	}
	type batch struct{ venue, currency string }
	var batches []batch
	switch kind {
	case "perpetual":
		batches = []batch{{venue: "okx"}}
	case "future":
		batches = []batch{{venue: "okx"}, {venue: "deribit", currency: "USDC"}}
	case "option":
		batches = []batch{{"deribit", "USDC"}, {"deribit", "BTC"}, {"deribit", "ETH"}}
	}
	type answer struct {
		instruments []engine.Instrument
		err         error
	}
	answers := make(chan answer, len(batches))
	now := time.Now().UnixMilli()
	needle := strings.ToUpper(strings.TrimSpace(query))
	for _, b := range batches {
		go func() {
			var rows []nativeRow
			var err error
			if b.venue == "okx" {
				typ := "SWAP"
				if kind == "future" {
					typ = "FUTURES"
				}
				err = c.okx(ctx, "/public/instruments", url.Values{"instType": {typ}}, &rows)
			} else {
				err = c.deribit(ctx, "/get_instruments", url.Values{"kind": {kind}, "currency": {b.currency}, "expired": {"false"}}, &rows)
			}
			var instruments []engine.Instrument
			if err == nil {
				for _, r := range rows {
					i, ok := normalizeContract(r, b.venue, kind)
					if ok && i.Active && (i.Expiry == 0 || i.Expiry > now) && strings.Contains(strings.ToUpper(i.ID+" "+i.Base+" "+i.Settle), needle) {
						instruments = append(instruments, i)
					}
				}
			}
			answers <- answer{instruments, err}
		}()
	}
	out := []engine.Instrument{}
	var failures error
	for range batches {
		a := <-answers
		failures = errors.Join(failures, a.err)
		out = append(out, a.instruments...)
	}
	slices.SortFunc(out, func(a, b engine.Instrument) int {
		if a.Linear != b.Linear {
			if a.Linear {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	out = slices.CompactFunc(out, func(a, b engine.Instrument) bool { return a.ID == b.ID })
	return out[:min(100, len(out))], failures
}

func (c *Client) ContractQuote(ctx context.Context, i engine.Instrument) (engine.ContractQuote, error) {
	query := url.Values{}
	var r nativeRow
	var bid, ask, stamp string
	switch i.Venue {
	case "okx":
		query.Set("instId", i.NativeID)
		var rows []nativeRow
		if err := c.okx(ctx, "/market/ticker", query, &rows); err != nil {
			return engine.ContractQuote{}, err
		}
		if len(rows) != 1 || rows[0].string("instId") != i.NativeID {
			return engine.ContractQuote{}, errors.New("mismatched OKX instrument quote")
		}
		r, bid, ask, stamp = rows[0], "bidPx", "askPx", "ts"
	case "deribit":
		query.Set("instrument_name", i.NativeID)
		if err := c.deribit(ctx, "/ticker", query, &r); err != nil {
			return engine.ContractQuote{}, err
		}
		if r.string("instrument_name") != i.NativeID || r.string("state") != "open" {
			return engine.ContractQuote{}, errors.New("mismatched or closed Deribit instrument")
		}
		bid, ask, stamp = "best_bid_price", "best_ask_price", "timestamp"
	default:
		return engine.ContractQuote{}, errors.New("unsupported derivative venue")
	}
	q := engine.ContractQuote{ID: i.ID, Bid: r.decimal(bid), Ask: r.decimal(ask), Timestamp: r.integer(stamp)}
	if i.Venue == "deribit" {
		mark, index := r.decimal("mark_price"), r.decimal("index_price")
		if mark.Sign() > 0 {
			q.Mark = &mark
		}
		if index.Sign() > 0 {
			q.Index = &index
		}
	}

	age := time.Now().UnixMilli() - q.Timestamp
	if q.Bid.Sign() <= 0 || q.Ask.LessThan(q.Bid) || q.Timestamp <= 0 || age < -5000 || age > 30000 {
		return q, errors.New("derivative bid/ask is missing or stale")
	}
	return q, nil
}

type chartNumber float64

func (n *chartNumber) UnmarshalJSON(raw []byte) error {
	v, err := strconv.ParseFloat(string(raw), 64)
	*n = chartNumber(v)
	return err
}

func (c *Client) ContractHistory(ctx context.Context, i engine.Instrument) (model.History, error) {
	if i.Kind == "option" {
		return model.History{}, errors.New("public option candle history is unavailable")
	}
	end := time.Now()
	var bars []engine.Candle
	var err error
	switch i.Venue {
	case "okx":
		var rows [][]json.RawMessage
		q := url.Values{"instId": {i.NativeID}, "bar": {"1H"}, "limit": {"150"}, "after": {strconv.FormatInt(end.UnixMilli(), 10)}}
		if err := c.okx(ctx, "/market/candles", q, &rows); err != nil {
			return model.History{}, err
		}
		bars, err = normalize(i.Venue, rows, time.Hour, end)
	case "deribit":
		var raw struct {
			Status                         string
			Ticks                          []json.Number
			Open, High, Low, Close, Volume []chartNumber
		}
		q := url.Values{"instrument_name": {i.NativeID}, "resolution": {"60"},
			"start_timestamp": {strconv.FormatInt(end.Add(-150*time.Hour).UnixMilli(), 10)}, "end_timestamp": {strconv.FormatInt(end.UnixMilli(), 10)}}
		if err := c.deribit(ctx, "/get_tradingview_chart_data", q, &raw); err != nil {
			return model.History{}, err
		}
		n := len(raw.Ticks)
		if raw.Status != "ok" || len(raw.Open) != n || len(raw.High) != n || len(raw.Low) != n || len(raw.Close) != n || len(raw.Volume) != n {
			return model.History{}, errors.New("invalid or empty derivative candle history")
		}
		bars = make([]engine.Candle, n)
		for k := range raw.Ticks {
			stamp, err := raw.Ticks[k].Int64()
			if err != nil {
				return model.History{}, errors.New("invalid derivative candle timestamp")
			}
			bars[k] = engine.Candle{Timestamp: stamp, Open: float64(raw.Open[k]), High: float64(raw.High[k]), Low: float64(raw.Low[k]), Close: float64(raw.Close[k]), Volume: float64(raw.Volume[k])}
		}
		bars, err = completedCandles(bars, time.Hour, end)
	default:
		return model.History{}, errors.New("unsupported derivative venue")
	}
	return model.History{Bars: bars, Source: i.Venue + " public REST"}, err
}

func (c *Client) Instrument(ctx context.Context, id string) (engine.Instrument, error) {
	return c.instrument(ctx, id, nil)
}

func (c *Client) instrument(ctx context.Context, id string, source *engine.RuleSource) (engine.Instrument, error) {
	venue, rest, ok := strings.Cut(id, ":")
	kind, native, second := strings.Cut(rest, ":")
	if !ok || !second || native == "" || len(native) > 100 ||
		strings.ContainsAny(native, ":/\\?#") {
		return engine.Instrument{}, errors.New("invalid native instrument identity")
	}
	var row nativeRow
	var raw json.RawMessage
	var endpoint string
	var query url.Values
	var err error
	switch {
	case venue == "okx" && (kind == "perpetual" || kind == "future"):
		typ := "SWAP"
		if kind == "future" {
			typ = "FUTURES"
		}
		query = url.Values{"instType": {typ}, "instId": {native}}
		endpoint = okxAPI + "/public/instruments"
		raw, err = c.okxPayload(ctx, "/public/instruments", query)
		if err != nil {
			return engine.Instrument{}, err
		}
		var rows []nativeRow
		if err = json.Unmarshal(raw, &rows); err != nil {
			return engine.Instrument{}, err
		}
		if len(rows) != 1 {
			return engine.Instrument{}, errors.New("instrument was not found on OKX")
		}
		row = rows[0]
	case venue == "deribit" && (kind == "option" || kind == "future"):
		query = url.Values{"instrument_name": {native}}
		endpoint = deribitAPI + "/get_instrument"
		raw, err = c.deribitPayload(ctx, "/get_instrument", query)
		if err != nil {
			return engine.Instrument{}, err
		}
		if err = json.Unmarshal(raw, &row); err != nil {
			return engine.Instrument{}, err
		}
	default:
		return engine.Instrument{}, errors.New("unsupported native instrument")
	}
	i, ok := normalizeContract(row, venue, kind)
	if !ok || i.ID != id || !i.Active || i.Expiry != 0 && i.Expiry <= time.Now().UnixMilli() {
		return engine.Instrument{}, errors.New("instrument is inactive, expired or mismatched")
	}
	if source != nil {
		*source = observation(endpoint+"?"+query.Encode(), raw, time.Now().UnixMilli())
	}
	return i, nil
}

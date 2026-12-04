package market

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/shopspring/decimal"
)

func observation(uri string, raw json.RawMessage, at int64) engine.RuleSource {
	return engine.RuleSource{URI: uri, ObservedAt: at, RawHash: fmt.Sprintf("%x", sha256.Sum256(raw)), Confirmation: "confirmed"}
}

func spotNative(m engine.Market) string {
	base, quote, _ := strings.Cut(m.Symbol, "/")
	switch m.Exchange {
	case "binance":
		return base + quote
	case "kraken":
		if base == "BTC" {
			base = "XBT"
		}
		if quote == "BTC" {
			quote = "XBT"
		}
		return base + quote
	default:
		return base + "-" + quote
	}
}

func (c *Client) SpotRule(ctx context.Context, m engine.Market) (engine.InstrumentRule, error) {
	if err := model.ValidateMarket(m); err != nil {
		return engine.InstrumentRule{}, err
	}
	base, quote, _ := strings.Cut(m.Symbol, "/")
	native := spotNative(m)
	r := engine.InstrumentRule{Venue: m.Exchange, Product: native, Underlying: base, Quote: quote, Settle: quote,
		MarketType: "spot", QuantityUnit: "base", Multiplier: decimal.NewFromInt(1)}
	q := url.Values{}
	var path string
	var evidence json.RawMessage
	active := false
	switch m.Exchange {
	case "binance":
		path = "https://data-api.binance.vision/api/v3/exchangeInfo"
		q.Set("symbol", native)
		if err := c.get(ctx, path, q, &evidence); err != nil {
			return r, err
		}
		var doc struct {
			Symbols []struct {
				Symbol, Status, BaseAsset, QuoteAsset string
				IsSpotTradingAllowed                  bool
				Filters                               []nativeRow
			}
		}
		if err := json.Unmarshal(evidence, &doc); err != nil {
			return r, err
		}
		if len(doc.Symbols) != 1 {
			return r, errors.New("spot instrument metadata was not found")
		}
		i := doc.Symbols[0]
		active = i.Symbol == native && i.Status == "TRADING" && i.IsSpotTradingAllowed && i.BaseAsset == base && i.QuoteAsset == quote
		for _, f := range i.Filters {
			switch f.string("filterType") {
			case "LOT_SIZE":
				r.QuantityStep, r.MinimumQuantity = f.decimal("stepSize"), f.decimal("minQty")
			case "PRICE_FILTER":
				r.PriceTick = f.decimal("tickSize")
			case "NOTIONAL", "MIN_NOTIONAL":
				v := f.decimal("minNotional")
				if v.Sign() > 0 {
					r.MinimumNotional = &v
				}
			}
		}
	case "okx":
		path = okxAPI + "/public/instruments"
		q.Set("instType", "SPOT")
		q.Set("instId", native)
		if err := c.okx(ctx, "/public/instruments", q, &evidence); err != nil {
			return r, err
		}
		var rows []nativeRow
		if err := json.Unmarshal(evidence, &rows); err != nil {
			return r, err
		}
		if len(rows) != 1 {
			return r, errors.New("spot instrument metadata was not found")
		}
		i := rows[0]
		active = i.string("instId") == native && i.string("state") == "live" && i.string("baseCcy") == base && i.string("quoteCcy") == quote
		r.QuantityStep, r.MinimumQuantity, r.PriceTick = i.decimal("lotSz"), i.decimal("minSz"), i.decimal("tickSz")
	case "coinbaseexchange":
		path = "https://api.exchange.coinbase.com/products/" + native
		if err := c.get(ctx, path, q, &evidence); err != nil {
			return r, err
		}
		var i nativeRow
		if err := json.Unmarshal(evidence, &i); err != nil {
			return r, err
		}
		active = i.string("id") == native && i.string("status") == "online" && string(i["trading_disabled"]) != "true"
		r.QuantityStep, r.MinimumQuantity, r.PriceTick = i.decimal("base_increment"), i.decimal("base_min_size"), i.decimal("quote_increment")
	case "kraken":
		path = "https://api.kraken.com/0/public/AssetPairs"
		q.Set("pair", native)
		if err := c.get(ctx, path, q, &evidence); err != nil {
			return r, err
		}
		var doc struct {
			Error  []string
			Result map[string]nativeRow
		}
		if err := json.Unmarshal(evidence, &doc); err != nil {
			return r, err
		}
		if len(doc.Error) != 0 || len(doc.Result) != 1 {
			return r, errors.New("Kraken spot product lookup failed")
		}
		for _, i := range doc.Result {
			active = i.string("status") == "online" && i.string("altname") == native
			r.MinimumQuantity, r.PriceTick = i.decimal("ordermin"), i.decimal("tick_size")
			if n := i.decimal("lot_decimals").IntPart(); n >= 0 && n <= 12 && i["lot_decimals"] != nil {
				r.QuantityStep = decimal.New(1, -int32(n))
			}
		}
	}
	if !active || r.QuantityStep.Sign() <= 0 || r.PriceTick.Sign() <= 0 {
		return r, errors.New("venue did not confirm an active spot instrument with native increments")
	}
	if r.MinimumQuantity.IsZero() {
		r.MinimumQuantity = r.QuantityStep
	}
	r.Key = r.Venue + ":" + r.Product
	r.EffectiveAt = time.Now().UnixMilli()
	r.Source = observation(path+"?"+q.Encode(), evidence, r.EffectiveAt)
	return r, engine.ValidateInstrument(r)
}

func (c *Client) SpotDepth(ctx context.Context, m engine.Market) (engine.EventPayload, error) {
	if err := model.ValidateMarket(m); err != nil {
		return engine.EventPayload{}, err
	}
	q := url.Values{}
	native := spotNative(m)
	type depth struct{ Bids, Asks [][]json.RawMessage }
	var d depth
	switch m.Exchange {
	case "binance":
		q.Set("symbol", native)
		q.Set("limit", "20")
		if err := c.get(ctx, "https://data-api.binance.vision/api/v3/depth", q, &d); err != nil {
			return engine.EventPayload{}, err
		}
	case "okx":
		q.Set("instId", native)
		q.Set("sz", "20")
		var rows []depth
		if err := c.okx(ctx, "/market/books", q, &rows); err != nil {
			return engine.EventPayload{}, err
		}
		if len(rows) != 1 {
			return engine.EventPayload{}, errors.New("OKX book unavailable")
		}
		d = rows[0]
	case "coinbaseexchange":
		q.Set("level", "2")
		if err := c.get(ctx, "https://api.exchange.coinbase.com/products/"+native+"/book", q, &d); err != nil {
			return engine.EventPayload{}, err
		}
	case "kraken":
		q.Set("pair", native)
		q.Set("count", "20")
		var out struct {
			Error  []string
			Result map[string]depth
		}
		if err := c.get(ctx, "https://api.kraken.com/0/public/Depth", q, &out); err != nil {
			return engine.EventPayload{}, err
		}
		if len(out.Error) != 0 || len(out.Result) != 1 {
			return engine.EventPayload{}, errors.New("Kraken book unavailable")
		}
		for _, b := range out.Result {
			d = b
		}
	}
	return normalizeDepth(d.Bids, d.Asks)
}

func normalizeDepth(bids, asks [][]json.RawMessage) (engine.EventPayload, error) {
	out := engine.EventPayload{Kind: "book-snapshot"}
	for i, side := range [][][]json.RawMessage{bids, asks} {
		if len(side) == 0 {
			return out, errors.New("venue returned an empty book side")
		}
		levels := make([]engine.BookLevel, 0, min(len(side), 20))
		for _, row := range side[:min(len(side), 20)] {
			if len(row) < 2 {
				return out, errors.New("venue returned a malformed book level")
			}
			v := nativeRow{"price": row[0], "size": row[1]}
			price, qty := v.decimal("price"), v.decimal("size")
			if price.Sign() <= 0 || qty.Sign() <= 0 {
				return out, errors.New("venue returned an invalid depth price or quantity")
			}
			levels = append(levels, engine.BookLevel{Price: price, Quantity: qty})
		}
		if i == 0 {
			out.Bids = levels
		} else {
			out.Asks = levels
		}
	}
	return out, nil
}

type EventObservation struct {
	Payload  engine.EventPayload
	Observed int64
	Exchange *int64
}

func (c *Client) DerivativeEvidence(ctx context.Context, i engine.Instrument) ([]EventObservation, error) {
	q, err := c.ContractQuote(ctx, i)
	if err != nil {
		return nil, err
	}
	received := time.Now().UnixMilli()
	events := []EventObservation{{engine.EventPayload{Kind: "quote", Bid: &q.Bid, Ask: &q.Ask}, received, &q.Timestamp}}
	if q.Mark != nil {
		events = append(events, EventObservation{engine.EventPayload{Kind: "mark", Price: *q.Mark}, received, &q.Timestamp})
	}
	if q.Index != nil {
		events = append(events, EventObservation{engine.EventPayload{Kind: "index", Price: *q.Index}, received, &q.Timestamp})
	}
	var bids, asks [][]json.RawMessage
	var stamp int64
	if i.Venue == "okx" {
		var rows []struct {
			Bids, Asks [][]json.RawMessage
			TS         string
		}
		err := c.okx(ctx, "/market/books", url.Values{"instId": {i.NativeID}, "sz": {"20"}}, &rows)
		if err == nil && len(rows) == 1 {
			bids, asks = rows[0].Bids, rows[0].Asks
			stamp, _ = strconv.ParseInt(rows[0].TS, 10, 64)
		}
	} else {
		var book struct {
			Bids, Asks [][]json.RawMessage
			Name       string `json:"instrument_name"`
			Timestamp  int64
		}
		err := c.deribit(ctx, "/get_order_book", url.Values{"instrument_name": {i.NativeID}, "depth": {"20"}}, &book)
		if err == nil && book.Name == i.NativeID {
			bids, asks, stamp = book.Bids, book.Asks, book.Timestamp
		}
	}
	received = time.Now().UnixMilli()
	if len(bids) != 0 && len(asks) != 0 && stamp > 0 && received-stamp <= 30_000 && stamp-received <= 5000 {
		if book, err := normalizeDepth(bids, asks); err == nil {
			events = append(events, EventObservation{book, received, &stamp})
		}
	}
	if i.Venue == "okx" {
		instType := "SWAP"
		if i.Kind == "future" {
			instType = "FUTURES"
		}
		var rows []nativeRow
		if err := c.okx(ctx, "/public/mark-price", url.Values{"instType": {instType}, "instId": {i.NativeID}}, &rows); err == nil && len(rows) == 1 && rows[0].string("instId") == i.NativeID {
			received = time.Now().UnixMilli()
			price, ts := rows[0].decimal("markPx"), rows[0].decimal("ts").IntPart()
			if price.Sign() > 0 && ts > 0 && received-ts <= 30_000 && ts-received <= 5000 {
				events = append(events, EventObservation{engine.EventPayload{Kind: "mark", Price: price}, received, &ts})
			}
		}
	}
	return events, nil
}

func (c *Client) DerivativeRule(ctx context.Context, id string) (engine.Instrument, engine.InstrumentRule, error) {
	i, err := c.Instrument(ctx, id)
	if err != nil {
		return i, engine.InstrumentRule{}, err
	}
	if i.Kind == "option" || !i.Linear || i.Settle != i.Quote {
		return i, engine.InstrumentRule{}, errors.New("event research requires a linear contract or spot instrument")
	}
	at := time.Now().UnixMilli()
	raw, err := json.Marshal(i)
	if err != nil {
		return i, engine.InstrumentRule{}, err
	}
	endpoint := deribitAPI + "/get_instrument?instrument_name=" + url.QueryEscape(i.NativeID)
	if i.Venue == "okx" {
		endpoint = okxAPI + "/public/instruments?instId=" + url.QueryEscape(i.NativeID)
	}
	r := engine.InstrumentRule{Key: i.Venue + ":" + i.NativeID, Venue: i.Venue, Product: i.NativeID, Underlying: i.Base, Quote: i.Quote, Settle: i.Settle,
		MarketType: i.Kind, QuantityUnit: "contract", Multiplier: i.Size, QuantityStep: i.QuantityStep, MinimumQuantity: i.MinQty, PriceTick: i.Tick,
		Source: observation(endpoint, raw, at), EffectiveAt: at}
	if i.Expiry != 0 {
		r.Expiry = &engine.ExpiryTerms{At: i.Expiry, Settlement: "cash"}
	}
	return i, r, engine.ValidateInstrument(r)
}

package market

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/shopspring/decimal"
)

func (c *Client) SearchSpot(ctx context.Context, venue, query string) ([]string, error) {
	if !slices.Contains(Exchanges, venue) || len(query) > 80 {
		return nil, errors.New("invalid venue or search")
	}
	q := strings.ToUpper(strings.TrimSpace(query))
	matches := map[string]bool{}
	add := func(pair string, active bool) {
		if active && symbolPattern.MatchString(pair) &&
			(strings.Contains(pair, q) || strings.Contains(strings.ReplaceAll(pair, "/", ""), q)) {
			matches[pair] = true
		}
	}
	switch venue {
	case "binance":
		var doc struct {
			Symbols []struct {
				BaseAsset, QuoteAsset, Status string
				IsSpotTradingAllowed          bool
			}
		}
		if err := c.get(ctx, "https://data-api.binance.vision/api/v3/exchangeInfo", nil, &doc); err != nil {
			return nil, err
		}
		for _, i := range doc.Symbols {
			add(i.BaseAsset+"/"+i.QuoteAsset, i.Status == "TRADING" && i.IsSpotTradingAllowed)
		}
	case "okx":
		var rows []nativeRow
		if err := c.okx(ctx, "/public/instruments", url.Values{"instType": {"SPOT"}}, &rows); err != nil {
			return nil, err
		}
		for _, r := range rows {
			add(r.string("baseCcy")+"/"+r.string("quoteCcy"), r.string("state") == "live")
		}
	case "coinbaseexchange":
		var rows []nativeRow
		if err := c.get(ctx, "https://api.exchange.coinbase.com/products", nil, &rows); err != nil {
			return nil, err
		}
		for _, r := range rows {
			add(r.string("base_currency")+"/"+r.string("quote_currency"), r.string("status") == "online" && string(r["trading_disabled"]) != "true")
		}
	case "kraken":
		var doc struct {
			Error  []string
			Result map[string]nativeRow
		}
		if err := c.get(ctx, "https://api.kraken.com/0/public/AssetPairs", nil, &doc); err != nil {
			return nil, err
		}
		if len(doc.Error) != 0 {
			return nil, errors.New("Kraken market catalog unavailable")
		}
		for _, r := range doc.Result {
			base, quote, _ := strings.Cut(r.string("wsname"), "/")
			if base == "XBT" {
				base = "BTC"
			}
			if quote == "XBT" {
				quote = "BTC"
			}
			add(base+"/"+quote, r.string("status") == "online")
		}
	}
	out := make([]string, 0, len(matches))
	for pair := range matches {
		out = append(out, pair)
	}
	preferred := "/" + DefaultQuote(venue)
	slices.SortFunc(out, func(a, b string) int {
		score := func(pair string) int {
			base, _, _ := strings.Cut(pair, "/")
			if pair == q {
				return 0
			}
			if base == q && strings.HasSuffix(pair, preferred) {
				return 1
			}
			if base == q {
				return 2
			}
			if strings.HasSuffix(pair, preferred) {
				return 3
			}
			return 4
		}
		if sa, sb := score(a), score(b); sa != sb {
			return sa - sb
		}
		return strings.Compare(a, b)
	})
	return out[:min(40, len(out))], nil
}

func DefaultQuote(venue string) string {
	if venue == "kraken" || venue == "coinbaseexchange" {
		return "USD"
	}
	return "USDT"
}

type TradePrint struct {
	Price, Quantity decimal.Decimal
	At              int64
	Side            string
}

func (c *Client) RecentTrades(ctx context.Context, m engine.Market) ([]TradePrint, error) {
	if err := Validate(m); err != nil {
		return nil, err
	}
	native := spotNative(m)
	prints := []TradePrint{}
	q := url.Values{"limit": {"24"}}
	switch m.Exchange {
	case "binance":
		q.Set("symbol", native)
		var rows []nativeRow
		if err := c.get(ctx, "https://data-api.binance.vision/api/v3/trades", q, &rows); err != nil {
			return nil, err
		}
		for _, r := range rows {
			side := "buy"
			if string(r["isBuyerMaker"]) == "true" {
				side = "sell"
			}
			prints = append(prints, TradePrint{r.decimal("price"), r.decimal("qty"), r.decimal("time").IntPart(), side})
		}
	case "okx":
		q.Set("instId", native)
		var rows []nativeRow
		if err := c.okx(ctx, "/market/trades", q, &rows); err != nil {
			return nil, err
		}
		for _, r := range rows {
			prints = append(prints, TradePrint{r.decimal("px"), r.decimal("sz"), r.decimal("ts").IntPart(), r.string("side")})
		}
	case "coinbaseexchange":
		var rows []nativeRow
		if err := c.get(ctx, "https://api.exchange.coinbase.com/products/"+native+"/trades", q, &rows); err != nil {
			return nil, err
		}
		for _, r := range rows {
			at, err := time.Parse(time.RFC3339Nano, r.string("time"))
			if err != nil {
				return nil, err
			}
			// Coinbase reports the maker side.
			side := "unknown"
			switch r.string("side") {
			case "buy":
				side = "sell"
			case "sell":
				side = "buy"
			}
			prints = append(prints, TradePrint{r.decimal("price"), r.decimal("size"), at.UnixMilli(), side})
		}
	case "kraken":
		q = url.Values{"pair": {native}, "count": {"24"}}
		var output struct {
			Error  []string
			Result map[string]json.RawMessage
		}
		if err := c.get(ctx, "https://api.kraken.com/0/public/Trades", q, &output); err != nil {
			return nil, err
		}
		if len(output.Error) != 0 {
			return nil, errors.New("Kraken trades unavailable")
		}
		for name, data := range output.Result {
			if name == "last" {
				continue
			}
			var trades [][]json.RawMessage
			if err := json.Unmarshal(data, &trades); err != nil {
				return nil, err
			}
			for _, r := range trades {
				if len(r) < 4 {
					return nil, errors.New("malformed Kraken trade")
				}
				row := nativeRow{"px": r[0], "sz": r[1], "time": r[2], "side": r[3]}
				side := "unknown"
				switch row.string("side") {
				case "b":
					side = "buy"
				case "s":
					side = "sell"
				}
				prints = append(prints, TradePrint{row.decimal("px"), row.decimal("sz"), row.decimal("time").Shift(3).IntPart(), side})
			}
		}
	}
	for _, p := range prints {
		if p.Price.Sign() <= 0 || p.Quantity.Sign() <= 0 || p.At <= 0 {
			return nil, errors.New("venue returned an invalid trade print")
		}
	}
	slices.SortStableFunc(prints, func(a, b TradePrint) int {
		if a.At > b.At {
			return -1
		}
		if a.At < b.At {
			return 1
		}
		return 0
	})
	return prints[:min(24, len(prints))], nil
}

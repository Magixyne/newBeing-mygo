package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/shopspring/decimal"
)

type Quote struct {
	Market    engine.Market
	Bid, Ask  decimal.Decimal
	Source    string
	FetchedAt time.Time
	SourceAt  *time.Time
}

func (q Quote) FreshnessTime() time.Time {
	if q.SourceAt != nil {
		return *q.SourceAt
	}
	return q.FetchedAt
}

func (c *Client) Quote(ctx context.Context, m engine.Market) (Quote, error) {
	if err := Validate(m); err != nil {
		return Quote{}, err
	}
	base, quote, _ := strings.Cut(m.Symbol, "/")
	q := url.Values{}
	var source, bid, ask string
	var nativeAt int64
	switch m.Exchange {
	case "binance":
		source = "Binance public REST"
		q.Set("symbol", base+quote)
		var data struct{ BidPrice, AskPrice string }
		if err := c.get(ctx, "https://data-api.binance.vision/api/v3/ticker/bookTicker", q, &data); err != nil {
			return Quote{}, err
		}
		bid, ask = data.BidPrice, data.AskPrice
	case "coinbaseexchange":
		source = "Coinbase Exchange public REST"
		var data struct{ Bid, Ask string }
		if err := c.get(ctx, "https://api.exchange.coinbase.com/products/"+base+"-"+quote+"/ticker", q, &data); err != nil {
			return Quote{}, err
		}
		bid, ask = data.Bid, data.Ask
	case "okx":
		source = "OKX public REST"
		q.Set("instId", base+"-"+quote)
		var data struct {
			Code, Msg string
			Data      []struct{ BidPx, AskPx, TS string }
		}
		if err := c.get(ctx, "https://www.okx.com/api/v5/market/ticker", q, &data); err != nil {
			return Quote{}, err
		}
		if data.Code != "0" || len(data.Data) != 1 {
			return Quote{}, fmt.Errorf("OKX ticker unavailable: %s %s", data.Code, data.Msg)
		}
		bid, ask = data.Data[0].BidPx, data.Data[0].AskPx
		nativeAt, _ = strconv.ParseInt(data.Data[0].TS, 10, 64)
		if nativeAt <= 0 {
			return Quote{}, errors.New("OKX quote has no source timestamp")
		}
	case "kraken":
		source = "Kraken public REST"
		if base == "BTC" {
			base = "XBT"
		}
		if quote == "BTC" {
			quote = "XBT"
		}
		q.Set("pair", base+quote)
		var data struct {
			Error  []string
			Result map[string]struct{ A, B []json.RawMessage }
		}
		if err := c.get(ctx, "https://api.kraken.com/0/public/Ticker", q, &data); err != nil {
			return Quote{}, err
		}
		if len(data.Error) != 0 || len(data.Result) != 1 {
			return Quote{}, fmt.Errorf("Kraken ticker unavailable: %s", strings.Join(data.Error, ", "))
		}
		for _, tick := range data.Result {
			if len(tick.A) != 0 && len(tick.B) != 0 {
				bid, ask = strings.Trim(string(tick.B[0]), `"`), strings.Trim(string(tick.A[0]), `"`)
			}
		}
	}
	b, bErr := decimal.NewFromString(bid)
	a, aErr := decimal.NewFromString(ask)
	if bErr != nil || aErr != nil || b.Sign() <= 0 || a.Sign() <= 0 || a.LessThan(b) {
		return Quote{}, errors.New("no valid public bid/ask")
	}
	at := time.Now()
	var sourceAt *time.Time
	if nativeAt > 0 {
		stamp := time.UnixMilli(nativeAt)
		if age := at.Sub(stamp); age < 0 || age > 10*time.Second {
			return Quote{}, errors.New("venue quote is stale")
		}
		sourceAt = &stamp
	}
	return Quote{Market: m, Bid: b, Ask: a, Source: source, FetchedAt: at, SourceAt: sourceAt}, nil
}

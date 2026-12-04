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
	"github.com/SwufeFox/newBeing/desktop/internal/model"
)

func (c *Client) Quote(ctx context.Context, m engine.Market) (model.Quote, error) {
	if err := model.ValidateMarket(m); err != nil {
		return model.Quote{}, err
	}
	native := spotNative(m)
	q := url.Values{}
	var source, bid, ask string
	var nativeAt int64
	switch m.Exchange {
	case "binance":
		source = "Binance public REST"
		q.Set("symbol", native)
		var data struct{ BidPrice, AskPrice string }
		if err := c.get(ctx, "https://data-api.binance.vision/api/v3/ticker/bookTicker", q, &data); err != nil {
			return model.Quote{}, err
		}
		bid, ask = data.BidPrice, data.AskPrice
	case "coinbaseexchange":
		source = "Coinbase Exchange public REST"
		var data struct{ Bid, Ask string }
		if err := c.get(ctx, "https://api.exchange.coinbase.com/products/"+native+"/ticker", q, &data); err != nil {
			return model.Quote{}, err
		}
		bid, ask = data.Bid, data.Ask
	case "okx":
		source = "OKX public REST"
		q.Set("instId", native)
		var rows []struct{ InstID, BidPx, AskPx, TS string }
		if err := c.okx(ctx, "/market/ticker", q, &rows); err != nil {
			return model.Quote{}, err
		}
		if len(rows) != 1 || rows[0].InstID != native {
			return model.Quote{}, errors.New("mismatched OKX spot quote")
		}
		bid, ask = rows[0].BidPx, rows[0].AskPx
		var err error
		nativeAt, err = strconv.ParseInt(rows[0].TS, 10, 64)
		if err != nil || nativeAt <= 0 {
			return model.Quote{}, errors.New("OKX quote has no source timestamp")
		}
	case "kraken":
		source = "Kraken public REST"
		q.Set("pair", native)
		var data struct {
			Error  []string
			Result map[string]struct{ A, B []json.RawMessage }
		}
		if err := c.get(ctx, "https://api.kraken.com/0/public/Ticker", q, &data); err != nil {
			return model.Quote{}, err
		}
		if len(data.Error) != 0 || len(data.Result) != 1 {
			return model.Quote{}, fmt.Errorf("Kraken ticker unavailable: %s", strings.Join(data.Error, ", "))
		}
		for _, tick := range data.Result {
			if len(tick.A) != 0 && len(tick.B) != 0 {
				bid, ask = strings.Trim(string(tick.B[0]), `"`), strings.Trim(string(tick.A[0]), `"`)
			}
		}
	}
	b, a := nativeDecimal(bid), nativeDecimal(ask)
	if b.Sign() <= 0 || a.LessThan(b) {
		return model.Quote{}, errors.New("no valid public bid/ask")
	}
	at := time.Now()
	var sourceAt *time.Time
	if nativeAt > 0 {
		stamp := time.UnixMilli(nativeAt)
		if age := at.Sub(stamp); age < 0 || age > 10*time.Second {
			return model.Quote{}, errors.New("venue quote is stale")
		}
		sourceAt = &stamp
	}
	return model.Quote{Market: m, Bid: b, Ask: a, Source: source, FetchedAt: at, SourceAt: sourceAt}, nil
}

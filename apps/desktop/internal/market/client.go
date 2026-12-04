package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
)

type Client struct {
	http *http.Client
}

func New() *Client {
	return &Client{http: &http.Client{Timeout: 20 * time.Second}}
}

func (c *Client) get(ctx context.Context, endpoint string, query url.Values, to any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", endpoint+"?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "newBeing-Desktop/0.1")
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s returned HTTP %d", req.URL.Host, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(to); err != nil {
		return fmt.Errorf("%s: %w", req.URL.Host, err)
	}
	return nil
}

func (c *Client) OHLCV(ctx context.Context, m engine.Market, limit int, end time.Time) (model.History, error) {
	if err := model.ValidateMarket(m); err != nil {
		return model.History{}, err
	}
	if limit < 2 || limit > 290 {
		return model.History{}, errors.New("candle limit must be between 2 and 290")
	}
	now := time.Now()
	if end.IsZero() {
		end = now
	}
	if end.Before(time.Unix(0, 0)) || end.After(now.Add(time.Second)) {
		return model.History{}, errors.New("candle cutoff is outside the available time range")
	}
	if end.After(now) {
		end = now
	}
	native := spotNative(m)
	tf := model.Interval(m.Timeframe)
	q := url.Values{}
	var (
		rows   [][]json.RawMessage
		err    error
		source string
	)
	// Venue row order is normalized below. Kraken rejects stale instruments
	// and only serves a rolling history window by design.
	switch m.Exchange {
	case "binance":
		source = "Binance public REST"
		q.Set("symbol", native)
		q.Set("interval", m.Timeframe)
		q.Set("endTime", strconv.FormatInt(end.UnixMilli(), 10))
		q.Set("limit", strconv.Itoa(limit+1))
		err = c.get(ctx, "https://data-api.binance.vision/api/v3/klines", q, &rows)
	case "coinbaseexchange":
		source = "Coinbase Exchange public REST"
		q.Set("granularity", strconv.FormatInt(int64(tf/time.Second), 10))
		q.Set("start", end.Add(-time.Duration(limit+2)*tf).UTC().Format(time.RFC3339))
		q.Set("end", end.UTC().Format(time.RFC3339))
		err = c.get(ctx, "https://api.exchange.coinbase.com/products/"+native+"/candles", q, &rows)
	case "okx":
		source = "OKX public REST"
		okxTF := strings.Replace(m.Timeframe, "h", "H", 1)
		if m.Timeframe == "1d" {
			okxTF = "1Dutc"
		}
		q.Set("instId", native)
		q.Set("bar", okxTF)
		cursor := end.UnixMilli()
		pageCap := limit + 1
		endpoint := "https://www.okx.com/api/v5/market/candles"
		historical := end.Before(now.Add(-2 * tf))
		if historical {
			endpoint = "https://www.okx.com/api/v5/market/history-candles"
			// The history endpoint caps pages at 100. Walk backward until
			// enough rows have been fetched for the requested window.
			pageCap = 100
		}
		for len(rows) < limit+1 {
			count := min(pageCap, limit+1-len(rows))
			q.Set("after", strconv.FormatInt(cursor, 10))
			q.Set("limit", strconv.Itoa(count))
			var payload struct {
				Code string
				Msg  string
				Data [][]json.RawMessage
			}
			if err = c.get(ctx, endpoint, q, &payload); err != nil {
				break
			}
			if payload.Code != "0" {
				err = fmt.Errorf("OKX %s: %s", payload.Code, payload.Msg)
				break
			}
			if len(payload.Data) == 0 {
				break
			}
			last := payload.Data[len(payload.Data)-1]
			if len(last) == 0 {
				return model.History{}, errors.New("empty OKX OHLCV row")
			}
			stamp, parseErr := marketInteger(last[0])
			if parseErr != nil {
				return model.History{}, parseErr
			}
			if stamp >= cursor {
				return model.History{}, errors.New("OKX history cursor did not advance")
			}
			rows = append(rows, payload.Data...)
			if !historical || len(payload.Data) < count {
				break
			}
			cursor = stamp
		}
	case "kraken":
		source = "Kraken public REST"
		q.Set("pair", native)
		q.Set("interval", strconv.FormatInt(int64(tf/time.Minute), 10))
		q.Set("since", strconv.FormatInt(end.Add(-time.Duration(limit+2)*tf).Unix(), 10))
		var payload struct {
			Error  []string
			Result map[string]json.RawMessage
		}
		err = c.get(ctx, "https://api.kraken.com/0/public/OHLC", q, &payload)
		if err == nil && len(payload.Error) > 0 {
			err = fmt.Errorf("Kraken: %s", strings.Join(payload.Error, ", "))
		}
		if err == nil {
			rows, err = krakenSeries(payload.Result)
		}
	}
	if err != nil {
		return model.History{}, err
	}
	bars, err := normalize(m.Exchange, rows, tf, end)
	if err != nil {
		return model.History{}, fmt.Errorf("%s: %w", source, err)
	}
	if len(bars) > limit {
		bars = bars[len(bars)-limit:]
	}
	if len(bars) == 0 {
		return model.History{}, fmt.Errorf("%s returned no completed candles for this window", source)
	}
	return model.History{Bars: bars, Source: source}, nil
}

func number(raw json.RawMessage) (float64, error) {
	value, err := strconv.ParseFloat(strings.Trim(string(raw), `"`), 64)
	if err != nil || !engine.Finite(value) {
		return 0, errors.New("non-numeric market-data field")
	}
	return value, nil
}

func marketInteger(raw json.RawMessage) (int64, error) {
	return strconv.ParseInt(strings.Trim(string(raw), `"`), 10, 64)
}

func krakenSeries(result map[string]json.RawMessage) ([][]json.RawMessage, error) {
	var series json.RawMessage
	for name, data := range result {
		if name == "last" {
			continue
		}
		if series != nil {
			return nil, errors.New("unexpected Kraken market pairs")
		}
		series = data
	}
	if series == nil {
		return nil, nil
	}
	var rows [][]json.RawMessage
	if err := json.Unmarshal(series, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func normalize(exchange string, rows [][]json.RawMessage, tf time.Duration, end time.Time) ([]engine.Candle, error) {
	order := [5]int{1, 2, 3, 4, 5}
	scale := int64(1)
	switch exchange {
	case "coinbaseexchange":
		order, scale = [5]int{3, 2, 1, 4, 5}, 1000
	case "kraken":
		order, scale = [5]int{1, 2, 3, 4, 6}, 1000
	}
	bars := make([]engine.Candle, 0, len(rows))
	for _, row := range rows {
		if len(row) == 0 {
			return nil, errors.New("incomplete OHLCV response")
		}
		stamp, err := marketInteger(row[0])
		if err != nil || stamp < 0 || stamp > 9007199254740991/scale {
			return nil, errors.New("invalid market-data timestamp")
		}
		var data [5]float64
		for i, index := range order {
			if index >= len(row) {
				return nil, errors.New("incomplete OHLCV response")
			}
			value, err := number(row[index])
			if err != nil {
				return nil, err
			}
			data[i] = value
		}
		if exchange == "okx" && len(row) > 8 && string(row[8]) != `"1"` {
			continue
		}
		bars = append(bars, engine.Candle{Timestamp: stamp * scale, Open: data[0], High: data[1], Low: data[2], Close: data[3], Volume: data[4]})
	}
	return completedCandles(bars, tf, end)
}

func completedCandles(bars []engine.Candle, tf time.Duration, end time.Time) ([]engine.Candle, error) {
	step := tf.Milliseconds()
	through := end.UnixMilli() - step
	completed := bars[:0]
	for _, bar := range bars {
		if err := engine.ValidateBar(bar); err != nil {
			return nil, err
		}
		if bar.Timestamp > through {
			continue
		}
		if bar.Timestamp%step != 0 {
			return nil, errors.New("OHLCV timestamp is off the UTC candle grid")
		}
		completed = append(completed, bar)
	}
	bars = completed
	slices.SortFunc(bars, func(a, b engine.Candle) int {
		switch {
		case a.Timestamp < b.Timestamp:
			return -1
		case a.Timestamp > b.Timestamp:
			return 1
		default:
			return 0
		}
	})
	for i := 1; i < len(bars); i++ {
		if bars[i-1].Timestamp == bars[i].Timestamp {
			return nil, errors.New("duplicate OHLCV timestamp")
		}
	}
	return bars, nil
}

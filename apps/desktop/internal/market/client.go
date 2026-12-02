package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
)

type Client struct {
	http *http.Client
}

func New() *Client {
	return &Client{http: &http.Client{Timeout: 20 * time.Second}}
}

type History struct {
	Bars   []engine.Candle `json:"candles"`
	Source string          `json:"source"`
}

var symbolPattern = regexp.MustCompile(`^[A-Z0-9]{2,20}/[A-Z0-9]{2,20}$`)
var durations = map[string]time.Duration{
	"1m": time.Minute, "5m": 5 * time.Minute, "15m": 15 * time.Minute,
	"30m": 30 * time.Minute, "1h": time.Hour, "4h": 4 * time.Hour, "1d": 24 * time.Hour,
}
var Exchanges = []string{"binance", "coinbaseexchange", "okx", "kraken"}

func Interval(tf string) time.Duration { return durations[tf] }

func Timeframes(exchange string) []string {
	if exchange == "coinbaseexchange" {
		return []string{"1m", "5m", "15m", "1h", "1d"}
	}
	return []string{"1m", "5m", "15m", "30m", "1h", "4h", "1d"}
}

func Validate(m engine.Market) error {
	if !slices.Contains(Exchanges, m.Exchange) || !slices.Contains(Timeframes(m.Exchange), m.Timeframe) {
		return errors.New("unsupported exchange or timeframe")
	}
	if !symbolPattern.MatchString(m.Symbol) {
		return errors.New("enter an uppercase BASE/QUOTE spot symbol")
	}
	return nil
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

func (c *Client) OHLCV(ctx context.Context, m engine.Market, limit int, end time.Time) (History, error) {
	if err := Validate(m); err != nil {
		return History{}, err
	}
	if limit < 2 || limit > 290 {
		return History{}, errors.New("candle limit must be between 2 and 290")
	}
	if end.IsZero() {
		end = time.Now()
	}
	if end.After(time.Now().Add(time.Second)) {
		return History{}, errors.New("candle cutoff is in the future")
	}
	base, quote, _ := strings.Cut(m.Symbol, "/")
	tf := Interval(m.Timeframe)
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
		q.Set("symbol", base+quote)
		q.Set("interval", m.Timeframe)
		q.Set("endTime", strconv.FormatInt(end.UnixMilli(), 10))
		q.Set("limit", strconv.Itoa(limit+1))
		err = c.get(ctx, "https://data-api.binance.vision/api/v3/klines", q, &rows)
	case "coinbaseexchange":
		source = "Coinbase Exchange public REST"
		q.Set("granularity", strconv.FormatInt(int64(tf/time.Second), 10))
		q.Set("start", end.Add(-time.Duration(limit+2)*tf).UTC().Format(time.RFC3339))
		q.Set("end", end.UTC().Format(time.RFC3339))
		err = c.get(ctx, "https://api.exchange.coinbase.com/products/"+base+"-"+quote+"/candles", q, &rows)
	case "okx":
		source = "OKX public REST"
		okxTF := strings.Replace(m.Timeframe, "h", "H", 1)
		if m.Timeframe == "1d" {
			okxTF = "1Dutc"
		}
		q.Set("instId", base+"-"+quote)
		q.Set("bar", okxTF)
		q.Set("after", strconv.FormatInt(end.UnixMilli(), 10))
		q.Set("limit", strconv.Itoa(limit+1))
		endpoint := "https://www.okx.com/api/v5/market/candles"
		if end.Before(time.Now().Add(-2 * tf)) {
			endpoint = "https://www.okx.com/api/v5/market/history-candles"
			// The history endpoint caps pages at 100. Walk backward until
			// enough rows have been fetched for the requested window.
			q.Set("limit", "100")
		}
		for len(rows) < limit+1 {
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
				return History{}, errors.New("empty OKX OHLCV row")
			}
			stamp, parseErr := number(last[0])
			if parseErr != nil {
				return History{}, parseErr
			}
			previous, _ := strconv.ParseInt(q.Get("after"), 10, 64)
			if int64(stamp) >= previous {
				return History{}, errors.New("OKX history cursor did not advance")
			}
			rows = append(rows, payload.Data...)
			q.Set("after", strconv.FormatInt(int64(stamp), 10))
			if !strings.HasSuffix(endpoint, "history-candles") || len(payload.Data) < 100 {
				break
			}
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
			for name, data := range payload.Result {
				if name != "last" {
					err = json.Unmarshal(data, &rows)
					break
				}
			}
		}
	}
	if err != nil {
		return History{}, err
	}
	bars, err := normalize(m.Exchange, rows, tf, end)
	if err != nil {
		return History{}, fmt.Errorf("%s: %w", source, err)
	}
	if len(bars) > limit {
		bars = bars[len(bars)-limit:]
	}
	if len(bars) == 0 {
		return History{}, fmt.Errorf("%s returned no completed candles for this window", source)
	}
	return History{Bars: bars, Source: source}, nil
}

func number(raw json.RawMessage) (float64, error) {
	value, err := strconv.ParseFloat(strings.Trim(string(raw), `"`), 64)
	if err != nil || !engine.Finite(value) {
		return 0, errors.New("non-numeric market-data field")
	}
	return value, nil
}

func normalize(exchange string, rows [][]json.RawMessage, tf time.Duration, end time.Time) ([]engine.Candle, error) {
	order := [6]int{0, 1, 2, 3, 4, 5}
	scale := 1.0
	switch exchange {
	case "coinbaseexchange":
		order, scale = [6]int{0, 3, 2, 1, 4, 5}, 1000
	case "kraken":
		order, scale = [6]int{0, 1, 2, 3, 4, 6}, 1000
	}
	bars := make([]engine.Candle, 0, len(rows))
	for _, row := range rows {
		var data [6]float64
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
		scaled := data[0] * scale
		if scaled < 0 || scaled > 9007199254740991 || scaled != float64(int64(scaled)) {
			return nil, errors.New("invalid market-data timestamp")
		}
		stamp := int64(scaled)
		if stamp > end.UnixMilli()-tf.Milliseconds() || exchange == "okx" && len(row) > 8 && string(row[8]) != `"1"` {
			continue
		}
		bar := engine.Candle{Timestamp: stamp, Open: data[1], High: data[2], Low: data[3], Close: data[4], Volume: data[5]}
		if err := engine.ValidateBar(bar); err != nil {
			return nil, err
		}
		bars = append(bars, bar)
	}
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

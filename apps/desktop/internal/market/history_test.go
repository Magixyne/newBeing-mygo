package market

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
)

type fixtureTransport func(*http.Request) (*http.Response, error)

func (f fixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func fixtureClient(t *testing.T, serve func(*http.Request) any) *Client {
	t.Helper()
	return &Client{http: &http.Client{Transport: fixtureTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.Scheme != "https" {
			t.Fatalf("unexpected fixture request %s %s", req.Method, req.URL)
		}
		body, err := json.Marshal(serve(req))
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})}}
}

type spotFixture struct {
	venue, host, symbol, native, source string
}

var spotFixtures = []spotFixture{
	{"binance", "data-api.binance.vision", "BTC/USDT", "BTCUSDT", "Binance public REST"},
	{"coinbaseexchange", "api.exchange.coinbase.com", "BTC/USD", "BTC-USD", "Coinbase Exchange public REST"},
	{"okx", "www.okx.com", "BTC/USDT", "BTC-USDT", "OKX public REST"},
	{"kraken", "api.kraken.com", "BTC/USD", "XBTUSD", "Kraken public REST"},
}

func (v spotFixture) market() engine.Market {
	return engine.Market{Exchange: v.venue, Symbol: v.symbol, Timeframe: "1m"}
}

func (v spotFixture) checkRequest(t *testing.T, r *http.Request, path, nativeKey string) {
	t.Helper()
	if r.URL.Host != v.host || r.URL.Path != path || nativeKey != "" && r.URL.Query().Get(nativeKey) != v.native {
		t.Fatalf("unexpected %s request: %s", v.venue, r.URL)
	}
}

func (v spotFixture) candle(stamp int64, open int) []any {
	switch v.venue {
	case "coinbaseexchange":
		return []any{stamp / 1000, open - 2, open + 3, open, open + 1, open + 4}
	case "kraken":
		return []any{stamp / 1000, open, open + 3, open - 2, open + 1, 999, open + 4, 42}
	case "okx":
		return []any{strconv.FormatInt(stamp, 10), open, open + 3, open - 2, open + 1, open + 4, "0", "0", "1"}
	default:
		return []any{stamp, open, open + 3, open - 2, open + 1, open + 4}
	}
}

func (v spotFixture) history(rows [][]any) any {
	switch v.venue {
	case "okx":
		return map[string]any{"code": "0", "data": rows}
	case "kraken":
		return map[string]any{"error": []string{}, "result": map[string]any{"XXBTZUSD": rows, "last": 123}}
	default:
		return rows
	}
}

func FuzzOHLCVNativeRows(f *testing.F) {
	for venue := range spotFixtures {
		for defect := range 8 {
			f.Add(uint8(venue), uint8(5), uint64(1+venue), uint8(defect))
		}
	}
	f.Fuzz(func(t *testing.T, venueID, size uint8, seed uint64, defect uint8) {
		v := spotFixtures[int(venueID)%len(spotFixtures)]
		n := 2 + int(size)%20
		defect %= 8
		end := time.Date(2024, time.January, 20, 0, 0, 0, 0, time.UTC)
		begin := end.Add(-time.Duration(n) * time.Minute).UnixMilli()
		const step = int64(time.Minute / time.Millisecond)
		rows := make([][]any, n)
		var want []engine.Candle
		for i := range n {
			stamp, open := begin+int64(i)*step, 100+i
			rows[i] = v.candle(stamp, open)
			want = append(want, engine.Candle{Timestamp: stamp, Open: float64(open), High: float64(open + 3), Low: float64(open - 2), Close: float64(open + 1), Volume: float64(open + 4)})
		}
		row := rows[int(seed%uint64(n))]
		switch defect {
		case 1:
			// At epoch scale this fraction can disappear during float64 parsing.
			row[0] = json.Number(fmt.Sprint(row[0]) + ".0000000001")
		case 2:
			if v.venue == "coinbaseexchange" || v.venue == "kraken" {
				row[0] = row[0].(int64) - 1
			} else {
				stamp, _ := strconv.ParseInt(fmt.Sprint(row[0]), 10, 64)
				row[0] = stamp - 1
			}
		case 3:
			row[0] = int64(-1)
		case 4:
			row[0] = json.Number("9007199254740992")
		case 5:
			row[2] = "NaN"
		case 6:
			row[2] = -1
		case 7:
			rows = append(rows, row)
		}
		rng := rand.New(rand.NewPCG(seed, 8675309))
		rng.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
		rows = append([][]any{v.candle(end.UnixMilli(), 900)}, rows...)
		if v.venue == "okx" {
			unconfirmed := v.candle(begin, 800)
			unconfirmed[8] = "0"
			rows = append([][]any{unconfirmed}, rows...)
		}
		client := fixtureClient(t, func(r *http.Request) any {
			if r.URL.Host != v.host {
				t.Fatalf("requested %s, want %s", r.URL.Host, v.host)
			}
			return v.history(rows)
		})
		h, err := client.OHLCV(t.Context(), v.market(), n, end)
		if defect != 0 {
			if err == nil || len(h.Bars) != 0 {
				t.Fatalf("defect %d escaped from %s: %+v, %v", defect, v.venue, h, err)
			}
			return
		}
		if err != nil || h.Source != v.source || len(h.Bars) != len(want) {
			t.Fatalf("got %s/%d bars (%v), want %s/%d", h.Source, len(h.Bars), err, v.source, len(want))
		}
		for i, bar := range h.Bars {
			if bar != want[i] {
				t.Fatalf("bar %d = %+v, want %+v", i, bar, want[i])
			}
		}
	})
}

func TestOHLCVWindowNativePagination(t *testing.T) {
	end := time.Date(2024, time.January, 20, 0, 0, 0, 0, time.UTC)
	const step = int64(time.Minute / time.Millisecond)
	for _, v := range spotFixtures {
		for _, n := range []int{2, 99, 100, 101, 290, 291, 581, 1000, 5000} {
			if v.venue == "kraken" && n > 719 || n > 1000 && v.venue != "binance" {
				continue
			}
			t.Run(fmt.Sprintf("%s/%d", v.venue, n), func(t *testing.T) {
				start := end.Add(-time.Duration(n) * time.Minute)
				calls, previous := 0, int64(0)
				requestedOKXRows := 0
				client := fixtureClient(t, func(r *http.Request) any {
					calls++
					q := r.URL.Query()
					var cutoff int64
					var count int
					switch v.venue {
					case "binance":
						v.checkRequest(t, r, "/api/v3/klines", "symbol")
						cutoff, _ = strconv.ParseInt(q.Get("endTime"), 10, 64)
						count, _ = strconv.Atoi(q.Get("limit"))
						if q.Get("interval") != "1m" || count > 291 {
							t.Fatalf("Binance page: %s", r.URL)
						}
					case "coinbaseexchange":
						v.checkRequest(t, r, "/products/BTC-USD/candles", "")
						from, fromErr := time.Parse(time.RFC3339, q.Get("start"))
						to, toErr := time.Parse(time.RFC3339, q.Get("end"))
						cutoff, count = to.UnixMilli(), int(to.Sub(from)/time.Minute)+1
						if fromErr != nil || toErr != nil || q.Get("granularity") != "60" || count > 300 {
							t.Fatalf("Coinbase page: %s", r.URL)
						}
					case "okx":
						v.checkRequest(t, r, "/api/v5/market/history-candles", "instId")
						cutoff, _ = strconv.ParseInt(q.Get("after"), 10, 64)
						count, _ = strconv.Atoi(q.Get("limit"))
						if q.Get("bar") != "1m" || count > 100 {
							t.Fatalf("OKX page: %s", r.URL)
						}
						requestedOKXRows += count
					case "kraken":
						v.checkRequest(t, r, "/0/public/OHLC", "pair")
						since, _ := strconv.ParseInt(q.Get("since"), 10, 64)
						cutoff = since * 1000
						count = int((end.UnixMilli()-cutoff)/step) + 1
						if q.Get("interval") != "1" {
							t.Fatalf("Kraken page: %s", r.URL)
						}
					}
					if count <= 0 || cutoff <= 0 || previous != 0 && cutoff >= previous {
						t.Fatalf("invalid or stalled candle request: %s", r.URL)
					}
					previous = cutoff
					var rows [][]any
					for i := range count {
						stamp := cutoff - int64(i)*step
						switch v.venue {
						case "okx":
							stamp -= step // OKX's cursor is exclusive.
						case "kraken":
							stamp = cutoff + int64(i)*step // Kraken's since parameter is a lower bound.
						}
						rows = append(rows, v.candle(stamp, 100+int(stamp/step%100)))
					}
					return v.history(rows)
				})
				h, err := client.OHLCVWindow(t.Context(), v.market(), 0, start, end)
				if err != nil || h.Source != v.source || len(h.Bars) != n {
					t.Fatalf("got %s/%d bars (%v), want %s/%d", h.Source, len(h.Bars), err, v.source, n)
				}
				for i, bar := range h.Bars {
					stamp := start.UnixMilli() + int64(i)*step
					if bar.Timestamp != stamp || bar.Open != float64(100+stamp/step%100) {
						t.Fatalf("unexpected bar %d: %+v", i, bar)
					}
				}
				if n > 290 && calls <= 1 || v.venue == "okx" && n > 100 && calls <= 1 {
					t.Fatalf("range %d used %d requests without respecting page size", n, calls)
				}
				if v.venue == "okx" && requestedOKXRows > n+2*((n+289)/290) {
					t.Fatalf("OKX requested %d rows for a %d-bar window", requestedOKXRows, n)
				}
			})
		}
	}
}

func TestOHLCVWindowRejectsUnavailableOrInexactHistory(t *testing.T) {
	end := time.Date(2024, time.January, 20, 0, 0, 0, 0, time.UTC)
	start := end.Add(-3 * time.Minute)
	v := spotFixtures[0]
	client := fixtureClient(t, func(r *http.Request) any {
		t.Fatalf("invalid range reached transport: %s", r.URL)
		return nil
	})
	for _, bounds := range [][2]time.Time{{start.Add(1), end}, {start, end.Add(1)}, {end, start}, {end.Add(-5001 * time.Minute), end}} {
		if _, err := client.OHLCVWindow(t.Context(), v.market(), 0, bounds[0], bounds[1]); err == nil {
			t.Fatalf("accepted invalid bounds %v", bounds)
		}
	}
	for _, missing := range []int{2, 1} {
		client := fixtureClient(t, func(r *http.Request) any {
			var rows [][]any
			for i := range 4 {
				if i != missing {
					rows = append(rows, v.candle(end.Add(-time.Duration(i)*time.Minute).UnixMilli(), 100))
				}
			}
			return rows
		})
		if h, err := client.OHLCVWindow(t.Context(), v.market(), 0, start, end); err == nil || len(h.Bars) != 0 {
			t.Fatalf("published gapped window with missing candle %d: %v, %v", missing, h, err)
		}
	}
	okx := spotFixtures[2]
	client = fixtureClient(t, func(r *http.Request) any {
		return okx.history([][]any{okx.candle(end.UnixMilli(), 100)})
	})
	if _, err := client.OHLCVWindow(t.Context(), okx.market(), 2, time.Time{}, end); err == nil || !strings.Contains(err.Error(), "cursor did not advance") {
		t.Fatalf("stalled OKX cursor returned %v", err)
	}
	kraken := spotFixtures[3]
	client = fixtureClient(t, func(r *http.Request) any {
		// The upstream service only has its rolling window, whatever since asks for.
		rows := make([][]any, 720)
		for i := range rows {
			rows[i] = kraken.candle(end.Add(-time.Duration(i)*time.Minute).UnixMilli(), 100)
		}
		return kraken.history(rows)
	})
	if h, err := client.OHLCVWindow(t.Context(), kraken.market(), 721, time.Time{}, end); err == nil || len(h.Bars) != 0 {
		t.Fatalf("published unavailable Kraken history: %d bars, %v", len(h.Bars), err)
	}
}

func TestOHLCVCutoffCannotRevealFormingCandle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(time.Minute - 250*time.Millisecond)
		boundary := time.Now().Truncate(time.Minute).Add(time.Minute)
		v := spotFixtures[0]
		client := fixtureClient(t, func(r *http.Request) any {
			return [][]any{
				v.candle(boundary.Add(-2*time.Minute).UnixMilli(), 100),
				v.candle(boundary.Add(-time.Minute).UnixMilli(), 110),
			}
		})
		h, err := client.OHLCV(t.Context(), v.market(), 2, boundary)
		if err != nil || len(h.Bars) != 1 || h.Bars[0].Open != 100 {
			t.Fatalf("forming candle escaped via permitted clock skew: %v, %v", h, err)
		}
	})
}

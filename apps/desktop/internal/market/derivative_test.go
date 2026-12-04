package market

import (
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
)

func TestDerivativeEvidenceRequiresMatchingFreshObservations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UnixMilli()
		for _, venue := range []string{"okx", "deribit"} {
			for _, tc := range []struct {
				name             string
				quoteAge, auxAge int64
			}{
				{"fresh", 1, 1}, {"oldest", 30_000, 30_000}, {"future-boundary", -5000, -5000},
				{"stale-quote", 30_001, 0}, {"future-quote", -5001, 0},
				{"stale-aux", 0, 30_001}, {"future-aux", 0, -5001},
				{"mismatched-quote", 0, 0}, {"mismatched-aux", 0, 0}, {"fractional-quote", 0, 0},
			} {
				id := "BTC-USDT-SWAP"
				kind := "perpetual"
				if venue == "deribit" {
					id, kind = "BTC_USDC-29DEC40", "future"
				}
				i := engine.Instrument{ID: venue + ":" + kind + ":" + id, Venue: venue, Kind: kind, NativeID: id}
				quoteAt, auxAt := now-tc.quoteAge, now-tc.auxAge
				quoteStamp := strconv.FormatInt(quoteAt, 10)
				if tc.name == "fractional-quote" {
					quoteStamp += ".125"
				}
				quoteID, auxID := id, id
				if tc.name == "mismatched-quote" {
					quoteID = "ETH"
				}
				if tc.name == "mismatched-aux" {
					auxID = "ETH"
				}
				bids, asks := [][]string{{"100.1", "2.5"}}, [][]string{{"100.2", "3.5"}}
				calls := 0
				client := fixtureClient(t, func(r *http.Request) any {
					calls++
					if venue == "okx" && (r.URL.Host != "www.okx.com" || r.URL.Query().Get("instId") != id) || venue == "deribit" && (r.URL.Host != "www.deribit.com" || r.URL.Query().Get("instrument_name") != id) {
						t.Fatalf("wrong derivative request %s", r.URL)
					}
					switch r.URL.Path {
					case "/api/v5/market/ticker":
						return map[string]any{"code": "0", "data": []any{map[string]any{"instId": quoteID, "bidPx": "100.1", "askPx": "100.2", "ts": quoteStamp}}}
					case "/api/v5/market/books":
						return map[string]any{"code": "0", "data": []any{map[string]any{"bids": bids, "asks": asks, "ts": strconv.FormatInt(auxAt, 10)}}}
					case "/api/v5/public/mark-price":
						if r.URL.Query().Get("instType") != "SWAP" {
							t.Fatalf("wrong mark request %s", r.URL)
						}
						return map[string]any{"code": "0", "data": []any{map[string]any{"instId": auxID, "markPx": "100.15", "ts": strconv.FormatInt(auxAt, 10)}}}
					case "/api/v2/public/ticker":
						return map[string]any{"result": map[string]any{"instrument_name": quoteID, "state": "open", "best_bid_price": 100.1, "best_ask_price": 100.2, "mark_price": 100.15, "index_price": 0, "timestamp": quoteStamp}}
					case "/api/v2/public/get_order_book":
						return map[string]any{"result": map[string]any{"instrument_name": auxID, "bids": bids, "asks": asks, "timestamp": auxAt}}
					default:
						t.Fatalf("unexpected derivative request %s", r.URL)
						return nil
					}
				})
				events, err := client.DerivativeEvidence(t.Context(), i)
				if tc.quoteAge > 30_000 || tc.quoteAge < -5000 || quoteID != id || tc.name == "fractional-quote" {
					if err == nil || len(events) != 0 || calls != 1 {
						t.Fatalf("%s/%s published invalid quote evidence: %+v, %v (%d requests)", venue, tc.name, events, err, calls)
					}
					continue
				}
				want := map[string]int64{"quote": quoteAt}
				if venue == "deribit" {
					want["mark"] = quoteAt
				}
				if tc.auxAge >= -5000 && tc.auxAge <= 30_000 {
					if venue == "okx" || auxID == id {
						want["book-snapshot"] = auxAt
					}
					if venue == "okx" && auxID == id {
						want["mark"] = auxAt
					}
				}
				if err != nil || len(events) != len(want) {
					t.Fatalf("%s/%s evidence = %+v, %v, want kinds %v", venue, tc.name, events, err, want)
				}
				for _, e := range events {
					p := e.Payload
					stamp, ok := want[p.Kind]
					if !ok || e.Observed != now || e.Exchange == nil || *e.Exchange != stamp {
						t.Fatalf("%s/%s lost timestamp or source identity: %+v", venue, tc.name, e)
					}
					delete(want, p.Kind)
					switch p.Kind {
					case "book-snapshot":
						if len(p.Bids) != 1 || len(p.Asks) != 1 || p.Bids[0].Price.String() != "100.1" || p.Asks[0].Quantity.String() != "3.5" {
							t.Fatalf("changed depth values: %+v", p)
						}
					case "quote":
						if p.Bid == nil || p.Ask == nil || p.Bid.String() != "100.1" || p.Ask.String() != "100.2" {
							t.Fatalf("changed quote values: %+v", p)
						}
					case "mark":
						if p.Price.String() != "100.15" {
							t.Fatalf("changed mark value: %+v", p)
						}
					}
				}
			}
		}
	})
}

func TestDeribitHistoryOmitsFormingBarsAndRejectsMalformedColumns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(30 * time.Minute)
		current := time.Now().Truncate(time.Hour)
		i := engine.Instrument{Venue: "deribit", Kind: "future", NativeID: "BTC_USDC-29DEC40"}
		for _, tc := range []string{"forming-only", "closed-and-forming", "duplicate", "off-grid", "null-volume", "null-timestamp", "short-column"} {
			client := fixtureClient(t, func(r *http.Request) any {
				q := r.URL.Query()
				if r.URL.Host != "www.deribit.com" || r.URL.Path != "/api/v2/public/get_tradingview_chart_data" || q.Get("instrument_name") != i.NativeID || q.Get("resolution") != "60" || q.Get("end_timestamp") != fmt.Sprint(time.Now().UnixMilli()) {
					t.Fatalf("wrong Deribit chart request: %s", r.URL)
				}
				ticks := []any{current.UnixMilli(), current.Add(-time.Hour).UnixMilli(), current.Add(-2 * time.Hour).UnixMilli()}
				open, high, low, close, volume := []int{100, 101, 102}, []int{103, 104, 105}, []int{98, 99, 100}, []int{101, 102, 103}, []any{3, 1, 0}
				switch tc {
				case "forming-only":
					ticks, open, high, low, close, volume = ticks[:1], open[:1], high[:1], low[:1], close[:1], volume[:1]
				case "duplicate":
					ticks[2] = ticks[1]
				case "off-grid":
					ticks[2] = current.Add(-2*time.Hour + time.Millisecond).UnixMilli()
				case "null-volume":
					volume[2] = nil
				case "null-timestamp":
					ticks[2] = nil
				case "short-column":
					volume = volume[:2]
				}
				return map[string]any{"result": map[string]any{"status": "ok", "ticks": ticks, "open": open, "high": high, "low": low, "close": close, "volume": volume}}
			})
			h, err := client.ContractHistory(t.Context(), i)
			switch tc {
			case "forming-only":
				if err != nil || len(h.Bars) != 0 {
					t.Fatalf("forming bar escaped: %v, %v", h, err)
				}
			case "closed-and-forming":
				if err != nil || h.Source != "deribit public REST" || len(h.Bars) != 2 || h.Bars[0] != (engine.Candle{Timestamp: current.Add(-2 * time.Hour).UnixMilli(), Open: 102, High: 105, Low: 100, Close: 103, Volume: 0}) || h.Bars[1].Timestamp != current.Add(-time.Hour).UnixMilli() {
					t.Fatalf("completed bars lost evidence: %v, %v", h, err)
				}
			default:
				if err == nil || len(h.Bars) != 0 {
					t.Fatalf("%s Deribit history accepted: %v, %v", tc, h, err)
				}
			}
		}
	})
}

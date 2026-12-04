package market

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shopspring/decimal"
)

func TestSpotQuoteKeepsVenueTimeSeparate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		for _, v := range spotFixtures {
			for _, scenario := range []struct {
				name, identity string
				offset         time.Duration
				valid          bool
			}{
				{name: "fresh", offset: -time.Second, valid: true},
				{name: "boundary", offset: -10 * time.Second, valid: true},
				{name: "stale", offset: -10*time.Second - time.Millisecond},
				{name: "future", offset: time.Millisecond},
				{name: "mismatched", identity: "ETH-USDT"},
				{name: "missing"},
			} {
				calls := 0
				stamp := now.Add(scenario.offset)
				client := fixtureClient(t, func(r *http.Request) any {
					calls++
					switch v.venue {
					case "binance":
						v.checkRequest(t, r, "/api/v3/ticker/bookTicker", "symbol")
						return map[string]any{"bidPrice": "100.12", "askPrice": "100.13"}
					case "coinbaseexchange":
						v.checkRequest(t, r, "/products/BTC-USD/ticker", "")
						return map[string]any{"bid": "100.12", "ask": "100.13", "time": stamp.Format(time.RFC3339Nano)}
					case "kraken":
						v.checkRequest(t, r, "/0/public/Ticker", "pair")
						return map[string]any{"error": []string{}, "result": map[string]any{"XXBTZUSD": map[string]any{"a": []string{"100.13"}, "b": []string{"100.12"}}}}
					default:
						v.checkRequest(t, r, "/api/v5/market/ticker", "instId")
						id := v.native
						if scenario.identity != "" {
							id = scenario.identity
						}
						row := map[string]string{"instId": id, "bidPx": "100.12", "askPx": "100.13"}
						if scenario.name != "missing" {
							row["ts"] = strconv.FormatInt(stamp.UnixMilli(), 10)
						}
						return map[string]any{"code": "0", "data": []any{row}}
					}
				})
				q, err := client.Quote(t.Context(), v.market())
				if calls != 1 {
					t.Fatalf("%s read %d endpoints for one quote", v.venue, calls)
				}
				if v.venue == "okx" && !scenario.valid {
					if err == nil || q.SourceAt != nil {
						t.Fatalf("accepted %s OKX quote: %+v, %v", scenario.name, q, err)
					}
					continue
				}
				if err != nil || q.Market != v.market() || q.Source != v.source || !q.FetchedAt.Equal(now) || q.Bid.String() != "100.12" || q.Ask.String() != "100.13" {
					t.Fatalf("%s %s quote lost evidence: %+v, %v", v.venue, scenario.name, q, err)
				}
				if v.venue == "okx" {
					if q.SourceAt == nil || !q.SourceAt.Equal(stamp) || !q.FreshnessTime().Equal(stamp) {
						t.Fatalf("lost exchange timestamp: %+v, want %s", q, stamp)
					}
				} else if q.SourceAt != nil || !q.FreshnessTime().Equal(now) {
					t.Fatalf("%s attached an unsupported book timestamp: %+v", v.venue, q)
				}
			}
		}
	})
}

func TestSpotQuoteRejectsInvalidArithmeticInputs(t *testing.T) {
	v := spotFixtures[0]
	for _, prices := range [][2]string{{"0", "1"}, {"2", "1"}, {"1", "NaN"}, {`"1"`, "2"}, {"1e-33", "1"}, {"1", "1e33"}, {"1", "1e2147483647"}} {
		client := fixtureClient(t, func(r *http.Request) any {
			v.checkRequest(t, r, "/api/v3/ticker/bookTicker", "symbol")
			return map[string]string{"bidPrice": prices[0], "askPrice": prices[1]}
		})
		if q, err := client.Quote(t.Context(), v.market()); err == nil || q.Source != "" {
			t.Fatalf("invalid price pair %q published as a quote: %+v, %v", prices, q, err)
		}
	}
}

func FuzzNativeTradeEvidence(f *testing.F) {
	for venue := range spotFixtures {
		for defect := range 4 {
			f.Add(uint8(venue), uint16(45), uint8(defect))
		}
	}
	f.Fuzz(func(t *testing.T, venueID uint8, tick uint16, defect uint8) {
		v := spotFixtures[int(venueID)%len(spotFixtures)]
		baseTime := int64(1705700000000) + int64(tick)
		marketPrice := fmt.Sprintf("100.%05d", tick)
		wantSide := []string{"sell", "buy", "unknown"}
		defect %= 4
		client := fixtureClient(t, func(r *http.Request) any {
			var rows []any
			for i, offset := range []int64{2, 5, -1} {
				at := baseTime + offset
				switch v.venue {
				case "binance":
					v.checkRequest(t, r, "/api/v3/trades", "symbol")
					row := map[string]any{"price": marketPrice, "qty": "0.125", "time": at}
					if i < 2 {
						row["isBuyerMaker"] = i == 0
					}
					if i == 0 && defect == 1 {
						row["time"] = json.Number("18446745779409551616")
					}
					if i == 0 && defect == 2 {
						row["time"] = json.Number(fmt.Sprintf("%d.5", at))
					}
					rows = append(rows, row)
				case "coinbaseexchange":
					v.checkRequest(t, r, "/products/BTC-USD/trades", "")
					stamp := time.UnixMilli(at).Add(432 * time.Microsecond).UTC().Format(time.RFC3339Nano)
					if i == 0 && defect == 1 {
						stamp = "invalid date"
					}
					rows = append(rows, map[string]any{"price": marketPrice, "size": "0.125", "time": stamp, "side": []string{"buy", "sell", ""}[i]})
				case "okx":
					v.checkRequest(t, r, "/api/v5/market/trades", "instId")
					row := map[string]any{"instId": v.native, "px": marketPrice, "sz": "0.125", "ts": strconv.FormatInt(at, 10), "side": []string{"sell", "buy", "unknown-side"}[i]}
					if i == 0 && defect == 1 {
						row["ts"] = "18446745779409551616"
					}
					if i == 0 && defect == 2 {
						row["instId"] = "ETH-USDT"
					}
					rows = append(rows, row)
				case "kraken":
					v.checkRequest(t, r, "/0/public/Trades", "pair")
					stamp := json.Number(fmt.Sprintf("%d.%03d789", at/1000, at%1000))
					if i == 0 && defect == 1 {
						stamp = "18446745779409551.616"
					}
					rows = append(rows, []any{marketPrice, "0.125", stamp, []string{"s", "b", ""}[i], "l", ""})
				}
			}
			switch v.venue {
			case "okx":
				return map[string]any{"code": "0", "data": rows}
			case "kraken":
				result := map[string]any{"XXBTZUSD": rows, "last": "1705700000000000000"}
				if defect == 2 {
					result["XETHZUSD"] = rows
				}
				return map[string]any{"error": []string{}, "result": result}
			default:
				return rows
			}
		})
		prints, err := client.RecentTrades(t.Context(), v.market())
		if defect == 1 || defect == 2 && v.venue != "coinbaseexchange" {
			if err == nil || len(prints) != 0 {
				t.Fatalf("%s published invalid native trades: %+v, %v", v.venue, prints, err)
			}
			return
		}
		if err != nil || len(prints) != 3 {
			t.Fatalf("%s got %v, %v", v.venue, prints, err)
		}
		price, _ := decimal.NewFromString(marketPrice)
		for i, inputIndex := range []int{1, 0, 2} {
			p := prints[i]
			if p.At != baseTime+[]int64{2, 5, -1}[inputIndex] || p.Side != wantSide[inputIndex] || !p.Price.Equal(price) || p.Quantity.String() != "0.125" {
				t.Fatalf("%s trade %d lost evidence: %+v", v.venue, i, p)
			}
		}
	})
}

func TestMarketSearchPrefersStrongMatchAcrossQuotes(t *testing.T) {
	for _, v := range spotFixtures {
		for seed, query := range []string{"SOL", "BTC", "ETH", "BCH"} {
			preferred := "USDT"
			if v.venue == "coinbaseexchange" || v.venue == "kraken" {
				preferred = "USD"
			}
			want := []string{query + "/" + preferred, query + "/EUR", query + "X/EUR", "A" + query + "/" + preferred, "AA/" + query}
			pairs := append(slices.Clone(want), query+"Z/"+preferred, want[0], "A/"+query)
			client := fixtureClient(t, func(r *http.Request) any {
				var rows []any
				kraken := make(map[string]any, len(pairs))
				for i := range pairs {
					j := (i + seed*3) % len(pairs)
					base, quote, _ := strings.Cut(pairs[j], "/")
					active := j != len(want)
					state := "online"
					if !active {
						state = "offline"
					}
					switch v.venue {
					case "binance":
						v.checkRequest(t, r, "/api/v3/exchangeInfo", "")
						rows = append(rows, map[string]any{"baseAsset": base, "quoteAsset": quote, "status": "TRADING", "isSpotTradingAllowed": active})
					case "coinbaseexchange":
						v.checkRequest(t, r, "/products", "")
						rows = append(rows, map[string]any{"base_currency": base, "quote_currency": quote, "status": "online", "trading_disabled": !active})
					case "okx":
						v.checkRequest(t, r, "/api/v5/public/instruments", "")
						if r.URL.Query().Get("instType") != "SPOT" {
							t.Fatalf("unexpected OKX type request: %s", r.URL)
						}
						if active {
							state = "live"
						}
						rows = append(rows, map[string]any{"baseCcy": base, "quoteCcy": quote, "state": state})
					case "kraken":
						v.checkRequest(t, r, "/0/public/AssetPairs", "")
						if base == "BTC" {
							base = "XBT"
						}
						if quote == "BTC" {
							quote = "XBT"
						}
						kraken[strconv.Itoa(i)] = map[string]any{"wsname": base + "/" + quote, "status": state}
					}
				}
				switch v.venue {
				case "okx":
					return map[string]any{"code": "0", "data": rows}
				case "binance":
					return map[string]any{"symbols": rows}
				case "kraken":
					return map[string]any{"error": []string{}, "result": kraken}
				default:
					return rows
				}
			})
			got, err := client.SearchSpot(t.Context(), v.venue, " "+strings.ToLower(query)+" ")
			if err != nil || !slices.Equal(got, want) {
				t.Fatalf("%s %s search = %v, %v, want %v", v.venue, query, got, err, want)
			}
		}
	}
}

func TestKrakenSpotRuleRequiresIntegralLotPrecision(t *testing.T) {
	v := spotFixtures[3]
	for _, precision := range []any{0, 1, 7, 12, -1, 13, "0.5", "garbled", nil, json.Number("18446744073709551616")} {
		client := fixtureClient(t, func(r *http.Request) any {
			v.checkRequest(t, r, "/0/public/AssetPairs", "pair")
			return map[string]any{"error": []string{}, "result": map[string]any{"XXBTZUSD": map[string]any{
				"status": "online", "altname": "XBTUSD", "ordermin": "0.001", "tick_size": "0.1", "lot_decimals": precision,
			}}}
		})
		rule, err := client.SpotRule(t.Context(), v.market())
		n, valid := precision.(int)
		if valid && n >= 0 && n <= 12 {
			if err != nil || !rule.QuantityStep.Equal(decimal.New(1, -int32(n))) || rule.Source.RawHash == "" {
				t.Fatalf("native precision %v gave %+v, %v", precision, rule, err)
			}
		} else if err == nil || rule.Source.Confirmation == "confirmed" {
			t.Fatalf("malformed precision %v became a confirmed step %s, %v", precision, rule.QuantityStep, err)
		}
	}
}

func TestDerivativeRuleHashesNativeMetadata(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		for _, contract := range []struct{ venue, kind, id string }{{"okx", "perpetual", "BTC-USDT-SWAP"}, {"deribit", "future", "BTC_USDC-29DEC40"}} {
			var previousHash string
			for version := range 3 {
				var raw json.RawMessage
				var uri string
				client := fixtureClient(t, func(r *http.Request) any {
					uri = r.URL.String()
					if contract.venue == "okx" {
						if r.URL.Host != "www.okx.com" || r.URL.Path != "/api/v5/public/instruments" || r.URL.Query().Get("instType") != "SWAP" || r.URL.Query().Get("instId") != contract.id {
							t.Fatalf("unexpected rule request %s", uri)
						}
						raw = json.RawMessage(fmt.Sprintf(`[{"instId":%q,"ctValCcy":"BTC","settleCcy":"USDT","ctType":"linear","state":"live","instType":"SWAP","ctVal":"0.01","ctMult":"1","lotSz":"1","minSz":"1","tickSz":"0.1","nativeVersion":%d}]`, contract.id, version))
						return map[string]any{"code": "0", "data": raw}
					}
					if r.URL.Host != "www.deribit.com" || r.URL.Path != "/api/v2/public/get_instrument" || r.URL.Query().Get("instrument_name") != contract.id {
						t.Fatalf("unexpected rule request %s", uri)
					}
					raw = json.RawMessage(fmt.Sprintf(`{"instrument_name":%q,"base_currency":"BTC","counter_currency":"USDC","settlement_currency":"USDC","is_active":true,"instrument_type":"linear","kind":"future","contract_size":0.01,"tick_size":0.1,"expiration_timestamp":%d,"min_trade_amount":0.01,"nativeVersion":%d}`, contract.id, time.Date(2040, 12, 29, 8, 0, 0, 0, time.UTC).UnixMilli(), version))
					return map[string]any{"result": raw}
				})
				i, rule, err := client.DerivativeRule(t.Context(), contract.venue+":"+contract.kind+":"+contract.id)
				wantHash := fmt.Sprintf("%x", sha256.Sum256(raw))
				if err != nil || i.NativeID != contract.id || rule.Source.URI != uri || rule.Source.RawHash != wantHash || rule.Source.RawHash == previousHash || rule.Source.ObservedAt != now.UnixMilli() || rule.EffectiveAt != rule.Source.ObservedAt || rule.Source.PublishedAt != nil || rule.Source.Confirmation != "confirmed" || rule.Multiplier.String() != "0.01" || rule.QuantityStep.String() != "1" {
					t.Fatalf("%s metadata observation = %+v, %v, want SHA-256 %s at %s", contract.venue, rule, err, wantHash, uri)
				}
				previousHash = rule.Source.RawHash
			}
		}
	})
}

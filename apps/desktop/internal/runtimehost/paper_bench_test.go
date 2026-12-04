package runtimehost

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	api "github.com/SwufeFox/newBeing/desktop/internal/runtimeapi"
	"github.com/SwufeFox/newBeing/desktop/internal/store"
	"github.com/SwufeFox/newBeing/desktop/internal/workstation"
	"github.com/shopspring/decimal"
)

// From apps/desktop, use a fixed sample count so confirm grows history by the
// same amount on each build. The p50, p95 and p99 metrics use nearest ranks.
//
//	go test ./internal/runtimehost -run '^$' -bench '^BenchmarkPaperLoopback$' -benchtime=256x -benchmem
//
// History labels count fills seeded before one unmeasured warmup fill. Each
// timed confirm adds a fill; its preview is prepared before timing starts.
// Quotes and rules are synthetic. Requests use the authenticated production
// server over loopback and spot writes use a real temporary WAL database.
func BenchmarkPaperLoopback(b *testing.B) {
	b.Run("health", func(b *testing.B) {
		db := openPaperBenchmarkStore(b, b.TempDir())
		client := startPaperBenchmarkServer(b, db, paperBenchmarkFeed{})
		measurePaperLoopback(b, func(int) error { return client.Health(b.Context()) })
	})
	for _, history := range []int{0, 1024} {
		b.Run(fmt.Sprintf("history_%d", history), func(b *testing.B) {
			b.Run("spot_prepare", func(b *testing.B) {
				fixture := newPaperBenchmarkFixture(b, history)
				fixture.warm(b, confirmPaperBenchmarkV1, false)
				var last model.PaperPreview
				measurePaperLoopback(b, func(int) (err error) {
					last, err = api.PrepareSpot.Call(b.Context(), fixture.client, fixture.input)
					return err
				})
				stored, err := fixture.db.Preview(b.Context(), last.ID)
				if err != nil || stored.Status != "prepared" || !stored.Protection.Equal(*fixture.input.Protection) {
					b.Fatalf("read persisted preparation %q: status=%q, protection=%s, error=%v", last.ID, stored.Status, stored.Protection, err)
				}
			})
			b.Run("spot_confirm", func(b *testing.B) {
				benchmarkPaperConfirm(b, history, confirmPaperBenchmarkV1, false)
			})
			b.Run("spot_confirm_receipt", func(b *testing.B) {
				// The literal command allows this benchmark to run against the v1-only baseline.
				const receipt api.Command[api.ID, model.PaperPreview] = "spot-confirm-receipt"
				benchmarkPaperConfirm(b, history, receipt.Call, true)
			})
		})
	}
}

type paperBenchmarkConfirm func(context.Context, *api.Client, api.ID) (model.PaperPreview, error)

func confirmPaperBenchmarkV1(ctx context.Context, client *api.Client, id api.ID) (model.PaperPreview, error) {
	execution, err := api.ConfirmSpot.Call(ctx, client, id)
	return execution.Preview, err
}

func benchmarkPaperConfirm(b *testing.B, history int, confirm paperBenchmarkConfirm, optional bool) {
	fixture := newPaperBenchmarkFixture(b, history)
	fixture.warm(b, confirm, optional)
	ids := make([]api.ID, b.N)
	for i := range ids {
		ids[i] = fixture.prepare(b)
	}
	var last model.PaperPreview
	measurePaperLoopback(b, func(i int) (err error) {
		last, err = confirm(b.Context(), fixture.client, ids[i])
		return err
	})
	lastID := ids[len(ids)-1]
	fixture.checkFill(b, lastID, last)
	stored, err := fixture.db.Preview(b.Context(), lastID.ID)
	if err != nil {
		b.Fatal(err)
	}
	fixture.checkFill(b, lastID, stored)
	account, err := fixture.db.SharedSpot(b.Context(), fixture.input.Market.Exchange, "USDT")
	if err != nil || account == nil {
		b.Fatalf("read persisted spot account: %v", err)
	}
	if want := history + 1 + b.N; len(account.Orders) != want {
		b.Fatalf("persisted order count = %d, want %d including warmup and timed fills", len(account.Orders), want)
	}
}

func measurePaperLoopback(b *testing.B, call func(int) error) {
	b.Helper()
	samples := make([]time.Duration, b.N)
	b.ReportAllocs()
	b.ResetTimer()
	for i := range samples {
		start := b.Elapsed()
		err := call(i)
		samples[i] = b.Elapsed() - start
		if err != nil {
			b.Fatalf("request %d: %v", i+1, err)
		}
	}
	b.StopTimer()
	slices.Sort(samples)
	for _, percentile := range []int{50, 95, 99} {
		rank := (len(samples)*percentile + 99) / 100
		b.ReportMetric(float64(samples[rank-1].Nanoseconds()), fmt.Sprintf("p%d-ns", percentile))
	}
}

type paperBenchmarkFixture struct {
	db     *store.Store
	client *api.Client
	input  api.PrepareSpotRequest
	ask    decimal.Decimal
}

func newPaperBenchmarkFixture(b *testing.B, history int) paperBenchmarkFixture {
	b.Helper()
	market := engine.Market{Exchange: "binance", Symbol: "BTC/USDT", Timeframe: "15m"}
	quantity, tick := decimal.New(1, -2), decimal.New(1, -2)
	ask, bid := decimal.New(10002, -2), decimal.New(10001, -2)
	protection, minimumNotional := decimal.New(10003, -2), decimal.NewFromInt(1)
	feed := paperBenchmarkFeed{
		quote: model.Quote{Market: market, Bid: bid, Ask: ask, Source: "synthetic benchmark"},
		rule: engine.InstrumentRule{
			Key: "binance:BTCUSDT", Product: "BTCUSDT", Venue: market.Exchange, Underlying: "BTC", Quote: "USDT", Settle: "USDT",
			Multiplier: decimal.NewFromInt(1), Version: 1, MarketType: "spot", QuantityUnit: "base",
			QuantityStep: quantity, MinimumQuantity: quantity, PriceTick: tick, MinimumNotional: &minimumNotional,
		},
	}
	dir := b.TempDir()
	db := openPaperBenchmarkStore(b, dir)
	account, err := db.OpenSharedSpot(b.Context(), market.Exchange, feed.rule.Settle)
	if err != nil {
		b.Fatal(err)
	}
	// Generate a valid historical v1 account in memory and write its payload
	// once so fixture construction does not include repeated account round trips.
	account.Ledger[0].At = time.Date(2024, time.January, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	for i := range history {
		id := fmt.Sprintf("benchmark-history-%06d", i)
		at := account.Ledger[0].At + int64(i)
		intent := engine.SpotIntent{ID: id, Symbol: market.Symbol, Side: "buy", Quantity: quantity, Protection: protection}
		if _, _, err := account.Reserve(intent, at); err != nil {
			b.Fatal(err)
		}
		if order, err := account.Settle(id, ask, at); err != nil || order.Fill == nil {
			b.Fatalf("seed historical fill %s: status=%q, error=%v", id, order.Status, err)
		}
	}
	seedPaperBenchmarkAccount(b, dir, account)
	return paperBenchmarkFixture{
		db: db, client: startPaperBenchmarkServer(b, db, feed), ask: ask,
		input: api.PrepareSpotRequest{Market: market, Side: "buy", Quantity: quantity, Protection: &protection},
	}
}

func seedPaperBenchmarkAccount(b *testing.B, dir string, account engine.SpotAccount) {
	b.Helper()
	file := url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(dir, "newbeing-v2.sqlite"))}
	if file.Path[0] != '/' {
		file.Path = "/" + file.Path
	}
	seed, err := sql.Open("sqlite", file.String())
	if err != nil {
		b.Fatal(err)
	}
	defer seed.Close()
	// Store.Open configures WAL and inherits this driver's synchronous setting.
	var journal string
	var synchronous int
	err = seed.QueryRowContext(b.Context(), "SELECT journal_mode, synchronous FROM pragma_journal_mode(), pragma_synchronous()").Scan(&journal, &synchronous)
	if err != nil || journal != "wal" || synchronous != 2 {
		b.Fatalf("benchmark requires SQLite WAL with FULL synchronous: journal=%q, synchronous=%d, error=%v", journal, synchronous, err)
	}
	if len(account.Orders) == 0 {
		return
	}
	payload, err := json.Marshal(account)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := seed.ExecContext(b.Context(), "UPDATE desktop_shared_spot SET payload=? WHERE id=?", payload, account.ID); err != nil {
		b.Fatal(err)
	}
}

func (f paperBenchmarkFixture) prepare(b *testing.B) api.ID {
	b.Helper()
	p, err := api.PrepareSpot.Call(b.Context(), f.client, f.input)
	if err != nil || p.ID == "" || p.Status != "prepared" {
		b.Fatalf("prepare spot order: ID=%q, status=%q, error=%v", p.ID, p.Status, err)
	}
	return api.ID{ID: p.ID}
}

func (f paperBenchmarkFixture) warm(b *testing.B, confirm paperBenchmarkConfirm, optional bool) {
	b.Helper()
	id := f.prepare(b)
	first, err := confirm(b.Context(), f.client, id)
	if err != nil {
		var remote *api.RemoteError
		if optional && errors.As(err, &remote) && remote.StatusCode == http.StatusNotFound && remote.Code == "" {
			b.Skip("runtime does not provide spot-confirm-receipt")
		}
		b.Fatal(err)
	}
	f.checkFill(b, id, first)
	retry, err := confirm(b.Context(), f.client, id)
	if err != nil {
		b.Fatal(err)
	}
	f.checkFill(b, id, retry)
	if retry.Fill.Time != first.Fill.Time || !retry.Fill.Fee.Equal(first.Fill.Fee) {
		b.Fatalf("retried confirmation %q changed the fill", id.ID)
	}
}

func (f paperBenchmarkFixture) checkFill(b *testing.B, id api.ID, p model.PaperPreview) {
	b.Helper()
	if p.ID != id.ID || p.Status != "confirmed" || p.Fill == nil || p.Fill.Side != f.input.Side ||
		!p.Fill.Price.Equal(f.ask) || !p.Fill.Quantity.Equal(f.input.Quantity) || !p.Protection.Equal(*f.input.Protection) {
		b.Fatalf("confirm %q: got ID=%q, status=%q, fill=%+v, protection=%s", id.ID, p.ID, p.Status, p.Fill, p.Protection)
	}
}

func openPaperBenchmarkStore(b *testing.B, dir string) *store.Store {
	b.Helper()
	db, err := store.Open(dir)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := db.Close(); err != nil {
			b.Error(err)
		}
	})
	return db
}

func startPaperBenchmarkServer(b *testing.B, db *store.Store, feed paperBenchmarkFeed) *api.Client {
	b.Helper()
	ctx, cancel := context.WithCancel(b.Context())
	reader, writer := io.Pipe()
	defer reader.Close()
	const token = "paper-benchmark-token"
	exited := make(chan error, 1)
	go func() {
		err := Serve(ctx, workstation.Service{DB: db, Feed: feed}, "127.0.0.1:0", token, nil, writer)
		_ = writer.CloseWithError(err)
		exited <- err
	}()
	b.Cleanup(func() {
		cancel()
		if err := <-exited; err != nil {
			b.Error(err)
		}
	})
	startup, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	stopReadTimeout := context.AfterFunc(startup, func() { _ = reader.CloseWithError(startup.Err()) })
	defer stopReadTimeout()
	var ready api.Ready
	if err := json.NewDecoder(reader).Decode(&ready); err != nil {
		b.Fatal(err)
	}
	client, err := api.NewClient(ready.URL, token)
	if err != nil {
		b.Fatal(err)
	}
	if err := client.Health(startup); err != nil {
		b.Fatal(err)
	}
	return client
}

type paperBenchmarkFeed struct {
	quote model.Quote
	rule  engine.InstrumentRule
}

func (f paperBenchmarkFeed) Quote(_ context.Context, market engine.Market) (model.Quote, error) {
	if market != f.quote.Market {
		return model.Quote{}, errors.New("unexpected benchmark quote market")
	}
	quote := f.quote
	quote.FetchedAt = time.Now()
	return quote, nil
}

func (f paperBenchmarkFeed) SpotRule(_ context.Context, market engine.Market) (engine.InstrumentRule, error) {
	if market != f.quote.Market {
		return engine.InstrumentRule{}, errors.New("unexpected benchmark instrument market")
	}
	return f.rule, nil
}

func (paperBenchmarkFeed) OHLCV(context.Context, engine.Market, int, time.Time) (model.History, error) {
	return model.History{}, errors.New("unexpected benchmark candle request")
}

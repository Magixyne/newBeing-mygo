package runtimehost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	api "github.com/SwufeFox/newBeing/desktop/internal/runtimeapi"
	"github.com/SwufeFox/newBeing/desktop/internal/store"
	"github.com/SwufeFox/newBeing/desktop/internal/workstation"
	"github.com/shopspring/decimal"
)

type executionTestFeed struct {
	workstation.Feed
	quotes atomic.Int32
}

func (f *executionTestFeed) SpotRule(context.Context, engine.Market) (engine.InstrumentRule, error) {
	return engine.InstrumentRule{QuantityStep: decimal.New(1, -4), MinimumQuantity: decimal.New(1, -4)}, nil
}

func (f *executionTestFeed) Quote(_ context.Context, m engine.Market) (model.Quote, error) {
	f.quotes.Add(1)
	return model.Quote{Market: m, Bid: decimal.NewFromInt(99), Ask: decimal.NewFromInt(100), FetchedAt: time.Now()}, nil
}

func TestExecutionOnlyRuntimeReturnsDurablePaperReceipt(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	feed := &executionTestFeed{}
	announcement, ready := io.Pipe()
	defer announcement.Close()
	const token = "execution-fixture-token"
	s := workstation.Service{DB: db, Feed: feed}
	exited := make(chan error, 1)
	go func() {
		err := ServeExecution(ctx, s, "127.0.0.1:0", token, nil, ready)
		_ = ready.CloseWithError(err)
		exited <- err
	}()
	defer func() {
		cancel()
		_ = announcement.Close()
		select {
		case err := <-exited:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(8 * time.Second):
			t.Error("execution runtime did not stop")
		}
	}()
	var record api.Ready
	if err := json.NewDecoder(announcement).Decode(&record); err != nil {
		t.Fatal(err)
	}
	client, err := api.NewClient(record.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Health(ctx); err != nil {
		t.Fatal(err)
	}
	for _, command := range []api.Command[api.Empty, api.Empty]{"alpha-lab", "backtests", "arbitrage-lab", "replay-start", "drafts"} {
		_, err := command.Call(ctx, client, api.Empty{})
		var remote *api.RemoteError
		if !errors.As(err, &remote) || remote.StatusCode != http.StatusNotFound {
			t.Fatalf("%s in execution profile: %v", command, err)
		}
	}
	mcpURL, authed := client.MCPTransport()
	defer authed.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, mcpURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := authed.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("MCP in execution profile = %s", response.Status)
	}

	m := engine.Market{Exchange: "binance", Symbol: "BTC/USDT", Timeframe: "1m"}
	if _, err := api.OpenSpot.Call(ctx, client, api.SpotAccountRequest{Exchange: m.Exchange, Quote: "USDT"}); err != nil {
		t.Fatal(err)
	}
	qty := decimal.NewFromInt(1)
	preview, err := api.PrepareSpot.Call(ctx, client, api.PrepareSpotRequest{Market: m, Side: "buy", Quantity: qty})
	if err != nil || preview.ID == "" || preview.Status != "prepared" {
		t.Fatalf("prepare = %+v, %v", preview, err)
	}
	in := api.ID{ID: preview.ID}
	receipt, err := api.ConfirmSpotReceipt.Call(ctx, client, in)
	if err != nil || receipt.Fill == nil || receipt.Status != "confirmed" || !receipt.Fill.Quantity.Equal(qty) || !receipt.Fill.Price.Equal(decimal.NewFromInt(100)) {
		t.Fatalf("receipt = %+v, %v", receipt, err)
	}
	retry, err := api.ConfirmSpotReceipt.Call(ctx, client, in)
	if err != nil || !reflect.DeepEqual(receipt, retry) || feed.quotes.Load() != 2 {
		t.Fatalf("lookup retried the quote or changed the fill: %+v, %v, quotes %d", retry, err, feed.quotes.Load())
	}
	legacy, err := api.ConfirmSpot.Call(ctx, client, in)
	if err != nil || !reflect.DeepEqual(legacy.Preview, receipt) || len(legacy.Account.Orders) != 1 || len(legacy.Account.Ledger) != 3 {
		t.Fatalf("full confirmation lost the committed journal: %+v, %v", legacy, err)
	}
}

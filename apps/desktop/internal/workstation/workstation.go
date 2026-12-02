package workstation

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/market"
	"github.com/SwufeFox/newBeing/desktop/internal/store"
)

type Feed interface {
	OHLCV(context.Context, engine.Market, int, time.Time) (market.History, error)
	Quote(context.Context, engine.Market) (market.Quote, error)
}

type Service struct {
	DB   *store.Store
	Feed Feed
}

func (s Service) History(ctx context.Context, m engine.Market, count int) (store.Dataset, error) {
	if err := s.DB.LiveAllowed(ctx); err != nil {
		return store.Dataset{}, err
	}
	history, err := s.Feed.OHLCV(ctx, m, count, time.Time{})
	if err != nil {
		return store.Dataset{}, err
	}
	return store.Dataset{Market: m, History: history}, s.DB.LiveAllowed(ctx)
}

func (s Service) Backtest(ctx context.Context, m engine.Market, id string, p engine.Parameters, c engine.Config, count int) (engine.Result, error) {
	return s.BacktestWindow(ctx, m, id, p, c, CandleWindow{Count: count})
}

func (s Service) Rerun(ctx context.Context, saved engine.Result) (engine.Result, error) {
	if saved.Segment != "" {
		return engine.Result{}, errors.New("rerun the original evaluation to preserve its training and holdout boundary")
	}
	if saved.EngineVersion != engine.Version {
		return engine.Result{}, errors.New("saved run belongs to a different engine version")
	}
	data, err := s.DB.ResearchDataset(ctx, saved.DatasetID)
	if err != nil {
		return engine.Result{}, err
	}
	result, err := engine.Backtest(data.Market, data.History.Bars, saved.StrategyID, saved.Parameters, saved.Assumptions)
	if err != nil {
		return result, err
	}
	// Metadata is publication-specific. Compare the simulation output before
	// writing a new result so a drift never overwrites the reference.
	result.ResultID, result.DatasetID, result.CreatedAt = saved.ResultID, saved.DatasetID, saved.CreatedAt
	if !reflect.DeepEqual(saved, result) {
		return engine.Result{}, errors.New("rerun outcome differs from the saved run")
	}
	return s.DB.SaveResult(ctx, data, result)
}

func (s Service) BeginReplay(ctx context.Context, m engine.Market, cutoff time.Time) (engine.Replay, error) {
	if err := market.Validate(m); err != nil {
		return engine.Replay{}, err
	}
	if err := s.DB.LiveAllowed(ctx); err != nil {
		return engine.Replay{}, err
	}
	interval := market.Interval(m.Timeframe)
	// Ask for 200 seed bars and up to 80 forward bars, stopping at time.Now.
	// Never send those forward bars to the caller.
	end := cutoff.Add(80 * interval)
	if now := time.Now(); end.After(now) {
		end = now
	}
	history, err := s.Feed.OHLCV(ctx, m, 280, end)
	if err != nil {
		return engine.Replay{}, err
	}
	return s.DB.StartReplay(ctx, store.Dataset{Market: m, History: history}, cutoff)
}

type CandleWindow struct {
	Count     int
	Start     time.Time
	End       time.Time
	DatasetID string
}

func (s Service) ResearchHistory(ctx context.Context, m engine.Market, w CandleWindow) (store.Dataset, error) {
	if w.DatasetID != "" {
		d, err := s.DB.ResearchDataset(ctx, w.DatasetID)
		if err == nil && d.Market != m {
			return store.Dataset{}, errors.New("frozen dataset market does not match the requested market")
		}
		return d, err
	}
	if err := s.DB.LiveAllowed(ctx); err != nil {
		return store.Dataset{}, err
	}
	if w.Start.IsZero() && w.End.IsZero() && w.Count <= 290 {
		return s.History(ctx, m, w.Count)
	}
	feed, ok := s.Feed.(interface {
		OHLCVWindow(context.Context, engine.Market, int, time.Time, time.Time) (market.History, error)
	})
	if !ok {
		return store.Dataset{}, errors.New("requested historical candle retrieval is unavailable")
	}
	h, err := feed.OHLCVWindow(ctx, m, w.Count, w.Start, w.End)
	if err != nil {
		return store.Dataset{}, err
	}
	return store.Dataset{Market: m, History: h}, s.DB.LiveAllowed(ctx)
}

func (s Service) BacktestWindow(ctx context.Context, m engine.Market, id string, p engine.Parameters, c engine.Config, w CandleWindow) (engine.Result, error) {
	d, err := s.ResearchHistory(ctx, m, w)
	if err != nil {
		return engine.Result{}, err
	}
	return s.BacktestDataset(ctx, d, id, p, c)
}

func (s Service) BacktestDataset(ctx context.Context, d store.Dataset, id string, p engine.Parameters, c engine.Config) (engine.Result, error) {
	if err := s.DB.LiveAllowed(ctx); err != nil {
		return engine.Result{}, err
	}
	m := d.Market
	if err := engine.ValidateHistory(d.History.Bars, market.Interval(m.Timeframe).Milliseconds()); err != nil {
		return engine.Result{}, err
	}
	r, err := engine.Backtest(m, d.History.Bars, id, p, c)
	if err != nil {
		return r, err
	}
	return s.DB.SaveResult(ctx, d, r)
}

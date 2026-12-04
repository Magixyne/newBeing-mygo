package market

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
)

func (c *Client) OHLCVWindow(ctx context.Context, m engine.Market, limit int, start, end time.Time) (model.History, error) {
	if err := model.ValidateMarket(m); err != nil {
		return model.History{}, err
	}
	step := model.Interval(m.Timeframe)
	now := time.Now()
	if end.IsZero() {
		end = now.UTC().Truncate(step)
	}
	if !end.Equal(end.Truncate(step)) || end.Before(time.Unix(0, 0)) || end.After(now) {
		return model.History{}, errors.New("end must be a completed UTC candle boundary")
	}
	if !start.IsZero() {
		if !start.Equal(start.Truncate(step)) || start.Before(time.Unix(0, 0)) || !start.Before(end) {
			return model.History{}, errors.New("start must precede end on the UTC candle grid")
		}
		n := end.Sub(start) / step
		if n < 2 || n > model.MaxResearchBars {
			return model.History{}, errors.New("historical range must contain 2–5000 bars")
		}
		limit = int(n)
	} else if limit < 2 || limit > model.MaxLatestBars {
		return model.History{}, errors.New("latest limit must be between 2 and 1000")
	}
	joined := make([]engine.Candle, limit)
	next := end
	var source string
	remaining := limit
	for remaining > 0 {
		page, err := c.OHLCV(ctx, m, max(2, min(remaining, 290)), next)
		if err != nil {
			return model.History{}, err
		}
		bars := page.Bars
		if len(bars) > remaining {
			bars = bars[len(bars)-remaining:]
		}
		last := time.UnixMilli(bars[len(bars)-1].Timestamp)
		if !last.Add(step).Equal(next) {
			return model.History{}, fmt.Errorf("%s did not supply the expected completed candle at %s", page.Source, next.Add(-step).UTC())
		}
		// Page rows are validated, sorted, and on the UTC grid. If their span
		// exceeds their count, at least one candle is missing inside the page.
		if bars[0].Timestamp != next.UnixMilli()-int64(len(bars))*step.Milliseconds() {
			return model.History{}, fmt.Errorf("%s did not supply a contiguous candle window ending at %s", page.Source, next.UTC())
		}
		source = page.Source
		remaining -= len(bars)
		copy(joined[remaining:], bars)
		next = time.UnixMilli(bars[0].Timestamp)
	}
	return model.History{Bars: joined, Source: source}, nil
}

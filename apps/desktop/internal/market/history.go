package market

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
)

const MaxResearchBars = 5000
const MaxLatestBars = 1000

func (c *Client) OHLCVWindow(ctx context.Context, m engine.Market, limit int, start, end time.Time) (History, error) {
	if err := Validate(m); err != nil {
		return History{}, err
	}
	step := Interval(m.Timeframe)
	if end.IsZero() {
		end = time.Now().UTC().Truncate(step)
	}
	if end.UnixMilli()%step.Milliseconds() != 0 || end.After(time.Now()) {
		return History{}, errors.New("end must be a completed UTC candle boundary")
	}
	if !start.IsZero() {
		if start.UnixMilli()%step.Milliseconds() != 0 || start.Before(time.Unix(0, 0)) || !start.Before(end) {
			return History{}, errors.New("start must precede end on the UTC candle grid")
		}
		n := end.Sub(start) / step
		if n < 2 || n > MaxResearchBars {
			return History{}, errors.New("historical range must contain 2–5000 bars")
		}
		limit = int(n)
	} else if limit < 2 || limit > MaxLatestBars {
		return History{}, errors.New("latest limit must be between 2 and 1000")
	}
	windows := [][]engine.Candle{}
	next := end
	var source string
	remaining := limit
	for remaining > 0 {
		page, err := c.OHLCV(ctx, m, max(2, min(remaining, 290)), next)
		if err != nil {
			return History{}, err
		}
		bars := page.Bars
		if len(bars) == 0 {
			return History{}, errors.New("provider returned no rows for the requested candle window")
		}
		if len(bars) > remaining {
			bars = bars[len(bars)-remaining:]
		}
		last := time.UnixMilli(bars[len(bars)-1].Timestamp)
		if !last.Add(step).Equal(next) {
			return History{}, fmt.Errorf("%s did not supply the expected completed candle at %s", page.Source, next.Add(-step).UTC())
		}
		source = page.Source
		windows = append(windows, bars)
		remaining -= len(bars)
		next = time.UnixMilli(bars[0].Timestamp)
	}
	joined := make([]engine.Candle, 0, limit)
	for i := len(windows) - 1; i >= 0; i-- {
		joined = append(joined, windows[i]...)
	}
	if err := engine.ValidateHistory(joined, step.Milliseconds()); err != nil {
		return History{}, err
	}
	return History{Bars: joined, Source: source}, nil
}

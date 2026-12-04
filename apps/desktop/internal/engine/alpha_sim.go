package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

const maxAlphaDecayWork = 100_000_000

// SimulateAlpha evaluates closing signals and rebalances at subsequent recorded opens.
func SimulateAlpha(ctx context.Context, data AlphaDataset, input AlphaInput) (AlphaRun, error) {
	if err := ctx.Err(); err != nil {
		return AlphaRun{}, err
	}
	var schema alphaSchema
	if err := validateAlphaDataset(data, &schema); err != nil {
		return AlphaRun{}, err
	}
	if err := ctx.Err(); err != nil {
		return AlphaRun{}, err
	}
	if strings.TrimSpace(input.Expression) == "" {
		return AlphaRun{}, errors.New("alpha expression is required")
	}
	settings, err := normalizeAlphaSettings(input.Settings, data.Sessions)
	if err != nil {
		return AlphaRun{}, err
	}
	input.Settings = settings
	start := sort.Search(len(data.Sessions), func(i int) bool { return data.Sessions[i].Date >= settings.StartDate })
	end := sort.Search(len(data.Sessions), func(i int) bool { return data.Sessions[i].Date > settings.EndDate })
	if start >= end {
		return AlphaRun{}, errors.New("no recorded sessions in the alpha simulation date range")
	}

	grid, err := newAlphaGrid(ctx, data, end, schema, settings.Universe, *settings.Pasteurize)
	if err != nil {
		return AlphaRun{}, err
	}
	width := len(grid.assets)
	if settings.Decay > 1 && (end-start) > maxAlphaDecayWork/width/min(settings.Decay, end) {
		return AlphaRun{}, fmt.Errorf("alpha decay exceeds the %d observation work limit", maxAlphaDecayWork)
	}
	scores, err := evaluateAlphaExpression(ctx, input.Expression, grid.inputs)
	if err != nil {
		return AlphaRun{}, err
	}

	groupNeutral := settings.Neutralization != "NONE" && settings.Neutralization != "MARKET"
	var groups []string
	var groupMeans map[string]alphaMean
	if groupNeutral {
		var available bool
		groups, available = grid.inputs.group(strings.ToLower(settings.Neutralization))
		if !available {
			return AlphaRun{}, fmt.Errorf("%s neutralization requires recorded point-in-time group labels", settings.Neutralization)
		}
		groupMeans = make(map[string]alphaMean)
	}
	weights := make([]float64, width)
	positions := make([]AlphaPosition, width)
	run := AlphaRun{
		EngineVersion: AlphaVersion,
		Input:         input,
		Currency:      data.Currency,
		Daily:         make([]AlphaDay, 0, end-start),
		LastPositions: make([]AlphaPosition, 0),
	}
	for row := start; row < end; row++ {
		if err := ctx.Err(); err != nil {
			return AlphaRun{}, err
		}
		session := data.Sessions[row]
		if row > 0 {
			var labels []string
			if groups != nil {
				labels = groups[(row-1)*width : row*width]
			}
			err := alphaWeights(ctx, row-1, scores, grid, labels, groupMeans, weights, settings)
			if err != nil {
				return AlphaRun{}, fmt.Errorf("%s signal: %w", data.Sessions[row-1].Date, err)
			}
		}
		day, err := alphaRebalance(ctx, session, grid.assets, weights, settings, positions)
		if err != nil {
			return AlphaRun{}, err
		}
		run.Daily = append(run.Daily, day)
	}
	if err := ctx.Err(); err != nil {
		return AlphaRun{}, err
	}
	for _, position := range positions {
		if position.Quantity != 0 {
			run.LastPositions = append(run.LastPositions, position)
		}
	}
	run.Metrics, err = alphaMetrics(run.Daily, settings.BookSize)
	if err != nil {
		return AlphaRun{}, err
	}
	run.Yearly = make([]AlphaYear, 0)
	for first := 0; first < len(run.Daily); {
		label := run.Daily[first].Date[:4]
		last := first + 1
		for last < len(run.Daily) && run.Daily[last].Date[:4] == label {
			last++
		}
		year, _ := strconv.Atoi(label)
		metrics, err := alphaMetrics(run.Daily[first:last], settings.BookSize)
		if err != nil {
			return AlphaRun{}, fmt.Errorf("%d: %w", year, err)
		}
		run.Yearly = append(run.Yearly, AlphaYear{Year: year, Metrics: metrics})
		first = last
	}
	return run, nil
}

func normalizeAlphaSettings(s AlphaSettings, sessions []AlphaSession) (AlphaSettings, error) {
	s.StartDate = strings.TrimSpace(s.StartDate)
	s.EndDate = strings.TrimSpace(s.EndDate)
	if s.StartDate == "" {
		s.StartDate = sessions[0].Date
	}
	if s.EndDate == "" {
		s.EndDate = sessions[len(sessions)-1].Date
	}
	if _, ok := parseAlphaDate(s.StartDate); !ok {
		return AlphaSettings{}, fmt.Errorf("invalid alpha start date %q", s.StartDate)
	}
	if _, ok := parseAlphaDate(s.EndDate); !ok {
		return AlphaSettings{}, fmt.Errorf("invalid alpha end date %q", s.EndDate)
	}
	if s.StartDate > s.EndDate {
		return AlphaSettings{}, errors.New("alpha start date must be on or before the end date")
	}

	s.Universe = strings.ToUpper(strings.TrimSpace(s.Universe))
	if s.Universe == "" {
		s.Universe = "ALL"
	}
	if !validAlphaLabel(s.Universe) {
		return AlphaSettings{}, fmt.Errorf("invalid alpha universe %q", s.Universe)
	}
	s.Neutralization = strings.ToUpper(strings.TrimSpace(s.Neutralization))
	if s.Neutralization == "" {
		s.Neutralization = "MARKET"
	}
	switch s.Neutralization {
	case "NONE", "MARKET", "SECTOR", "INDUSTRY", "SUBINDUSTRY":
	default:
		return AlphaSettings{}, fmt.Errorf("unknown alpha neutralization %q", s.Neutralization)
	}
	if s.Decay < 0 || s.Decay > maxAlphaSessions {
		return AlphaSettings{}, fmt.Errorf("alpha decay must be from 0 to %d sessions", maxAlphaSessions)
	}
	truncation := 0.08
	if s.Truncation != nil {
		truncation = *s.Truncation
	}
	if !Finite(truncation) || truncation < 0 || truncation > 1 {
		return AlphaSettings{}, errors.New("alpha truncation must be from 0 to 1")
	}
	s.Truncation = new(truncation)
	s.Pasteurize = new(s.Pasteurize == nil || *s.Pasteurize)
	if s.BookSize == 0 {
		s.BookSize = 20_000_000
	}
	if !Finite(s.BookSize) || s.BookSize/2 <= 0 {
		return AlphaSettings{}, errors.New("alpha book size must be positive and finite")
	}
	if !Finite(s.FeeRate) || s.FeeRate < 0 || s.FeeRate > 1 {
		return AlphaSettings{}, errors.New("alpha fee rate must be from 0 to 1")
	}
	return s, nil
}

func parseAlphaDate(label string) (time.Time, bool) {
	if len(label) != len(time.DateOnly) {
		return time.Time{}, false
	}
	date, err := time.Parse(time.DateOnly, label)
	return date, err == nil
}

type alphaMean struct {
	sum   float64
	count int
}

func alphaWeights(ctx context.Context, row int, scores []float64, grid alphaGrid, labels []string, groupMeans map[string]alphaMean, weights []float64, settings AlphaSettings) error {
	width := len(grid.assets)
	var market alphaMean
	clear(groupMeans)
	for col := range weights {
		if col%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		index := row*width + col
		current := scores[index]
		if !grid.members[index] || !Finite(current) || groupMeans != nil && (labels == nil || labels[col] == "") {
			weights[col] = math.NaN()
			continue
		}
		if settings.Decay > 1 {
			sum, total := current*float64(settings.Decay), float64(settings.Decay)
			for lag := 1; lag < settings.Decay && lag <= row; lag++ {
				past := index - lag*width
				if grid.members[past] && Finite(scores[past]) {
					importance := float64(settings.Decay - lag)
					sum += scores[past] * importance
					total += importance
				}
			}
			current = sum / total
			if !Finite(current) {
				return fmt.Errorf("%s: nonfinite decayed score", grid.assets[col])
			}
		}
		weights[col] = current
		switch {
		case groupMeans != nil:
			label := labels[col]
			mean := groupMeans[label]
			mean.sum += current
			mean.count++
			groupMeans[label] = mean
		case settings.Neutralization == "MARKET":
			market.sum += current
			market.count++
		}
	}
	var gross float64
	for col, score := range weights {
		if !Finite(score) {
			weights[col] = 0
			continue
		}
		if groupMeans != nil {
			mean := groupMeans[labels[col]]
			score -= mean.sum / float64(mean.count)
		} else if market.count != 0 {
			score -= market.sum / float64(market.count)
		}
		weights[col] = score
		gross += math.Abs(score)
	}
	if !Finite(gross) {
		return errors.New("nonfinite gross alpha score after neutralization")
	}
	if gross > 0 {
		// Scale by gross first, then hard-cap each name. The clipped exposure
		// stays unallocated, so gross can fall below the book and net can drift.
		cap := *settings.Truncation
		if cap == 0 {
			cap = 1
		}
		for col, score := range weights {
			weights[col] = math.Copysign(min(math.Abs(score)/gross, cap), score)
		}
	}
	return nil
}

func alphaRebalance(ctx context.Context, session AlphaSession, assets []string, weights []float64, settings AlphaSettings, positions []AlphaPosition) (AlphaDay, error) {
	day := AlphaDay{Date: session.Date}
	for col, asset := range assets {
		if col%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return AlphaDay{}, err
			}
		}
		previous, weight := positions[col], weights[col]
		if previous.Quantity == 0 && weight == 0 {
			continue
		}
		obs := session.Assets[asset]
		if obs.Open == nil {
			return AlphaDay{}, fmt.Errorf("%s %q: missing recorded opening price for a held or targeted asset", session.Date, asset)
		}
		open := *obs.Open
		quantity := weight * settings.BookSize / open
		pnl := previous.Quantity * (open - previous.Open)
		traded := math.Abs(quantity-previous.Quantity) * open
		if !Finite(quantity) || !Finite(pnl) || !Finite(traded) {
			return AlphaDay{}, fmt.Errorf("%s %q: nonfinite alpha position, mark, or trade", session.Date, asset)
		}
		day.PnL += pnl
		day.Traded += traded
		positions[col] = AlphaPosition{Asset: asset, Quantity: quantity, Open: open, Weight: weight}
		switch {
		case quantity > 0:
			day.Long++
		case quantity < 0:
			day.Short++
		}
		if quantity != 0 {
			day.MaxWeight = max(day.MaxWeight, math.Abs(weight))
		}
	}
	day.PnL -= day.Traded * settings.FeeRate
	if !Finite(day.PnL) || !Finite(day.Traded) {
		return AlphaDay{}, fmt.Errorf("%s: nonfinite daily alpha PnL or trading volume", session.Date)
	}
	return day, nil
}

func alphaMetrics(days []AlphaDay, book float64) (AlphaMetrics, error) {
	metrics := AlphaMetrics{Sessions: len(days), Sharpe: alphaSharpe(days)}
	var pnl, traded, peak, drawdown float64
	for _, day := range days {
		pnl += day.PnL
		traded += day.Traded
		peak = max(peak, pnl)
		drawdown = max(drawdown, peak-pnl)
		metrics.LongCount += float64(day.Long)
		metrics.ShortCount += float64(day.Short)
		metrics.MaxWeight = max(metrics.MaxWeight, day.MaxWeight)
	}
	count := float64(len(days))
	halfBook := book / 2
	metrics.Returns = (pnl / count) / halfBook * alphaAnnualization
	metrics.Turnover = (traded / count) / book
	metrics.Drawdown = drawdown / halfBook
	metrics.LongCount /= count
	metrics.ShortCount /= count
	if !Finite(metrics.Returns) || !Finite(metrics.Turnover) || !Finite(metrics.Drawdown) {
		return AlphaMetrics{}, errors.New("nonfinite alpha return, turnover, or drawdown")
	}
	if traded > 0 {
		margin := pnl / traded * 10_000
		if !Finite(margin) {
			return AlphaMetrics{}, errors.New("nonfinite alpha margin")
		}
		metrics.MarginBPS = &margin
	}
	if metrics.Sharpe != nil {
		fitness := *metrics.Sharpe * math.Sqrt(math.Abs(metrics.Returns)/max(metrics.Turnover, 0.125))
		if !Finite(fitness) {
			return AlphaMetrics{}, errors.New("nonfinite alpha fitness")
		}
		metrics.Fitness = &fitness
	}
	return metrics, nil
}

func alphaSharpe(days []AlphaDay) *float64 {
	if len(days) < 2 {
		return nil
	}
	var scale float64
	for _, day := range days {
		if !Finite(day.PnL) {
			return nil
		}
		scale = max(scale, math.Abs(day.PnL))
	}
	if scale == 0 {
		return nil
	}
	var mean, squares float64
	for i, day := range days {
		value := day.PnL / scale
		delta := value - mean
		mean += delta / float64(i+1)
		squares += delta * (value - mean)
	}
	if squares <= 0 {
		return nil
	}
	sharpe := mean / math.Sqrt(squares/float64(len(days)-1)) * math.Sqrt(alphaAnnualization)
	return &sharpe
}

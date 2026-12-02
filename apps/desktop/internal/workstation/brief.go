package workstation

import (
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/market"
)

type QuoteEvidence struct {
	Bid        string  `json:"bid"`
	Ask        string  `json:"ask"`
	At         string  `json:"receivedAt"`
	Source     string  `json:"source"`
	ExchangeAt *string `json:"exchangeTime"`
	Stale      bool    `json:"stale"`
}
type ResearchEvidence struct {
	ResultID    string         `json:"resultId"`
	DatasetID   string         `json:"datasetId"`
	Strategy    string         `json:"strategyId"`
	Version     string         `json:"strategyVersion"`
	Assumptions engine.Config  `json:"assumptions"`
	Metrics     engine.Metrics `json:"metrics"`
	Start       int64          `json:"startAt"`
	End         int64          `json:"lastBarAt"`
}
type Brief struct {
	Market   engine.Market     `json:"market"`
	Mode     string            `json:"mode"`
	Source   string            `json:"candleSource"`
	BarCount int               `json:"barCount"`
	First    *int64            `json:"firstBarAt"`
	Last     *engine.Candle    `json:"lastBar"`
	Quote    *QuoteEvidence    `json:"quote,omitempty"`
	Research *ResearchEvidence `json:"backtest,omitempty"`
	ReplayID string            `json:"replayId,omitempty"`
}

func NewBrief(m engine.Market, bars []engine.Candle, source string, quote *QuoteEvidence, run *engine.Result, replayID string) Brief {
	b := Brief{Market: m, Mode: "paper", Source: source, BarCount: len(bars), Quote: quote, ReplayID: replayID}
	if len(bars) > 0 {
		first, last := bars[0].Timestamp, bars[len(bars)-1]
		b.First, b.Last = &first, &last
	}
	if replayID != "" {
		b.Mode, b.Quote = "replay", nil
		return b
	}
	if run != nil && run.Market == m && len(run.Equity) > 0 {
		b.Research = &ResearchEvidence{run.ResultID, run.DatasetID, run.StrategyID, run.StrategyVersion, run.Assumptions, run.Metrics,
			run.Equity[0].Timestamp, run.Equity[len(run.Equity)-1].Timestamp}
	}
	return b
}

func FactorEvidenceKey(b Brief, expression string) string {
	last := int64(0)
	if b.Last != nil {
		last = b.Last.Timestamp
	}
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%v:%d:%d:%s:%s", b.Market, b.BarCount, last, b.ReplayID, expression)))
}

func QuoteContext(q market.Quote, now time.Time) QuoteEvidence {
	at := q.FreshnessTime()
	out := QuoteEvidence{Bid: q.Bid.String(), Ask: q.Ask.String(), At: q.FetchedAt.UTC().Format(time.RFC3339Nano),
		Source: q.Source, Stale: now.Sub(at) > 10*time.Second || now.Before(at)}
	if q.SourceAt != nil {
		stamp := q.SourceAt.UTC().Format(time.RFC3339Nano)
		out.ExchangeAt = &stamp
	}
	return out
}

func ResearchPrompt(kind string) string {
	switch kind {
	case "Risk review":
		return "Review the observed market and matching saved run. Identify the actual sample, costs, drawdown and gaps before commenting on risk. State when sizing inputs are insufficient. Do not infer win probabilities, Kelly fractions or stop prices from missing evidence."
	case "Factor hypothesis":
		return "Propose one measurable single-series OHLCV hypothesis and one falsification rule. Define each lookback and warm-up. Compare fixed training candidates separately from an untouched holdout. Treat factor expressions as reviewable research, never as execution instructions."
	default:
		return "Summarize the supplied market and research evidence. Cite the dataset, venue, instrument, timeframe, sample, fees and observed drawdown. Distinguish unavailable evidence from zero. During Replay use only the revealed sample and the isolated simulator."
	}
}

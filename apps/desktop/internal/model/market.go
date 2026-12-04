package model

import (
	"errors"
	"regexp"
	"slices"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/shopspring/decimal"
)

const MaxResearchBars = 5000
const MaxLatestBars = 1000

var Exchanges = []string{"binance", "coinbaseexchange", "okx", "kraken"}

var spotSymbol = regexp.MustCompile(`^[A-Z0-9]{2,20}/[A-Z0-9]{2,20}$`)
var intervals = map[string]time.Duration{
	"1m": time.Minute, "5m": 5 * time.Minute, "15m": 15 * time.Minute,
	"30m": 30 * time.Minute, "1h": time.Hour, "4h": 4 * time.Hour, "1d": 24 * time.Hour,
}

func Interval(tf string) time.Duration { return intervals[tf] }

func Timeframes(exchange string) []string {
	if exchange == "coinbaseexchange" {
		return []string{"1m", "5m", "15m", "1h", "1d"}
	}
	return []string{"1m", "5m", "15m", "30m", "1h", "4h", "1d"}
}

func DefaultQuote(venue string) string {
	if venue == "kraken" || venue == "coinbaseexchange" {
		return "USD"
	}
	return "USDT"
}

func ValidSpotSymbol(symbol string) bool { return spotSymbol.MatchString(symbol) }

func ValidateMarket(m engine.Market) error {
	if !slices.Contains(Exchanges, m.Exchange) || !slices.Contains(Timeframes(m.Exchange), m.Timeframe) {
		return errors.New("unsupported exchange or timeframe")
	}
	if !ValidSpotSymbol(m.Symbol) {
		return errors.New("enter an uppercase BASE/QUOTE spot symbol")
	}
	return nil
}

type History struct {
	Bars   []engine.Candle `json:"candles"`
	Source string          `json:"source"`
}

type Quote struct {
	Market    engine.Market
	Bid, Ask  decimal.Decimal
	Source    string
	FetchedAt time.Time
	SourceAt  *time.Time
}

func (q Quote) FreshnessTime() time.Time {
	if q.SourceAt != nil {
		return *q.SourceAt
	}
	return q.FetchedAt
}

type TradePrint struct {
	Price, Quantity decimal.Decimal
	At              int64
	Side            string
}

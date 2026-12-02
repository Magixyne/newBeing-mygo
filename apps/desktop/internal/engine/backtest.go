package engine

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"

	"github.com/shopspring/decimal"
)

const Version = "newbeing-go-backtest/2.0.0"

var pairPattern = regexp.MustCompile(`^[A-Z0-9]{2,20}/[A-Z0-9]{2,20}$`)

type Config struct {
	InitialCapital   float64  `json:"initialCapital"`
	PositionFraction float64  `json:"positionFraction"`
	FeeRate          float64  `json:"feeRate"`
	SlippageRate     float64  `json:"slippageRate"`
	StopLoss         *float64 `json:"stopLossPct,omitempty"`
	TakeProfit       *float64 `json:"takeProfitPct,omitempty"`
}

func DefaultConfig() Config {
	return Config{InitialCapital: 10_000, PositionFraction: 0.2, FeeRate: 0.001, SlippageRate: 0.0005}
}

func (c Config) validate() error {
	if !Finite(c.InitialCapital) || c.InitialCapital <= 0 || c.InitialCapital > 1e9 ||
		!Finite(c.PositionFraction) || c.PositionFraction <= 0 || c.PositionFraction > 1 ||
		!Finite(c.FeeRate) || c.FeeRate < 0 || c.FeeRate > 0.05 ||
		!Finite(c.SlippageRate) || c.SlippageRate < 0 || c.SlippageRate > 0.05 {
		return errors.New("invalid backtest capital, allocation, fee or slippage")
	}
	if !decimal.NewFromFloat(c.InitialCapital).Equal(decimal.NewFromFloat(c.InitialCapital).Round(8)) {
		return errors.New("initial capital supports up to eight decimal places")
	}
	if c.StopLoss != nil && (!Finite(*c.StopLoss) || *c.StopLoss <= 0 || *c.StopLoss >= 1) ||
		c.TakeProfit != nil && (!Finite(*c.TakeProfit) || *c.TakeProfit <= 0 || *c.TakeProfit >= 10) {
		return errors.New("protection percentage is outside the supported range")
	}
	return nil
}

type Equity struct {
	Timestamp int64   `json:"timestamp"`
	Equity    float64 `json:"equity"`
	Drawdown  float64 `json:"drawdown"`
}

type Signal struct {
	Timestamp int64 `json:"timestamp"`
	Side      Side  `json:"side"`
}

type Trade struct {
	ID         string  `json:"id"`
	Side       Side    `json:"side"`
	EntryTime  int64   `json:"entryTime"`
	ExitTime   int64   `json:"exitTime"`
	EntryPrice float64 `json:"entryPrice"`
	ExitPrice  float64 `json:"exitPrice"`
	Quantity   float64 `json:"quantity"`
	GrossPnL   float64 `json:"grossPnl"`
	Fees       float64 `json:"fees"`
	NetPnL     float64 `json:"netPnl"`
	ReturnPct  float64 `json:"returnPct"`
	ExitReason string  `json:"exitReason"`
}

type Metrics struct {
	InitialCapital float64  `json:"initialCapital"`
	FinalEquity    float64  `json:"finalEquity"`
	TotalReturn    float64  `json:"totalReturn"`
	SharpeRatio    *float64 `json:"sharpeRatio"`
	MaxDrawdown    float64  `json:"maxDrawdown"`
	WinRate        float64  `json:"winRate"`
	ProfitFactor   *float64 `json:"profitFactor"`
	TradeCount     int      `json:"tradeCount"`
	TotalFees      float64  `json:"totalFees"`
}

type Result struct {
	Market
	ResultID        string     `json:"resultId"`
	Segment         string     `json:"segment,omitempty"`
	DatasetID       string     `json:"datasetId"`
	StrategyID      string     `json:"strategyId"`
	StrategyVersion string     `json:"strategyVersion"`
	EngineVersion   string     `json:"engineVersion"`
	Parameters      Parameters `json:"parameters"`
	Assumptions     Config     `json:"assumptions"`
	Metrics         Metrics    `json:"metrics"`
	Equity          []Equity   `json:"equityCurve"`
	Trades          []Trade    `json:"trades"`
	Signals         []Signal   `json:"signals"`
	CreatedAt       int64      `json:"createdAt"`
}

type position struct {
	side                      Side
	time                      int64
	price, qty, fee, notional float64
}

type simulator struct {
	config     Config
	cash, fees float64
	wallet     Portfolio
	position   *position
	trades     []Trade
}

func priceAfterSlippage(price, rate float64, buy bool) float64 {
	if buy {
		return price * (1 + rate)
	}
	return price * (1 - rate)
}

func (s *simulator) open(bar Candle) error {
	budget := max(0, s.cash) * s.config.PositionFraction
	if budget == 0 {
		return nil
	}
	price := priceAfterSlippage(bar.Open, s.config.SlippageRate, true)
	dp := decimal.NewFromFloat(price)
	units := buyQuantity(decimal.NewFromFloat(budget).Round(8), dp, s.wallet.FeeRate)
	if units.Sign() <= 0 {
		return nil
	}
	wallet, fill, err := ApplyFill(s.wallet, Fill{Side: "buy", Price: dp, Quantity: units})
	if err != nil {
		return err
	}
	s.wallet, s.cash = wallet, wallet.Quote.InexactFloat64()
	fee := fill.Fee.InexactFloat64()
	s.fees += fee
	s.position = &position{Long, bar.Timestamp, price, units.InexactFloat64(), fee, dp.Mul(units).Round(8).InexactFloat64()}
	return nil
}

func (s *simulator) close(raw float64, timestamp int64, reason string) error {
	p := s.position
	price := priceAfterSlippage(raw, s.config.SlippageRate, false)
	gross := (price - p.price) * p.qty
	wallet, fill, err := ApplyFill(s.wallet, Fill{Side: "sell", Price: decimal.NewFromFloat(price), Quantity: s.wallet.Base})
	if err != nil {
		return err
	}
	fee := fill.Fee.InexactFloat64()
	net := wallet.PnL.Sub(s.wallet.PnL).InexactFloat64()
	s.wallet, s.cash = wallet, wallet.Quote.InexactFloat64()
	s.trades = append(s.trades, Trade{
		ID: fmt.Sprintf("trade-%d", len(s.trades)+1), Side: p.side,
		EntryTime: p.time, ExitTime: timestamp, EntryPrice: p.price, ExitPrice: price,
		Quantity: p.qty, GrossPnL: gross, Fees: p.fee + fee, NetPnL: net,
		ReturnPct: net / p.notional, ExitReason: reason,
	})
	s.fees += fee
	s.position = nil
	return nil
}

func (s *simulator) protection(bar Candle, atOpen bool) error {
	p := s.position
	if p == nil {
		return nil
	}
	var stop, target *float64
	if s.config.StopLoss != nil {
		v := p.price * (1 - *s.config.StopLoss)
		stop = &v
	}
	if s.config.TakeProfit != nil {
		v := p.price * (1 + *s.config.TakeProfit)
		target = &v
	}
	price, reason := protect(bar, stop, target, atOpen, p.time < bar.Timestamp)
	if reason != "" {
		return s.close(price, bar.Timestamp, reason)
	}
	return nil
}

func (s *simulator) mark(bar Candle) float64 {
	return s.wallet.Quote.Add(s.wallet.Base.Mul(decimal.NewFromFloat(bar.Close))).Round(8).InexactFloat64()
}

func Backtest(m Market, bars []Candle, id string, params Parameters, config Config) (Result, error) {
	if err := config.validate(); err != nil {
		return Result{}, err
	}
	if !pairPattern.MatchString(m.Symbol) {
		return Result{}, errors.New("spot requires a BASE/QUOTE instrument")
	}
	if err := ValidateHistory(bars, 0); err != nil {
		return Result{}, err
	}
	strategy, params, next, err := buildStrategy(id, params)
	if err != nil {
		return Result{}, err
	}
	if err := validateCandidate(id, params); err != nil {
		return Result{}, err
	}
	s := simulator{config: config, cash: config.InitialCapital,
		wallet: initialPortfolio(config.InitialCapital, config.FeeRate), trades: []Trade{}}
	result := Result{Market: m, StrategyID: id, StrategyVersion: strategy.Version, EngineVersion: Version,
		Parameters: params, Assumptions: config, Equity: make([]Equity, 0, len(bars)), Signals: make([]Signal, 0, len(bars))}
	desired := Flat
	for _, bar := range bars {
		openBeforeProtection := s.position != nil
		if err := s.protection(bar, true); err != nil {
			return Result{}, err
		}
		openAfterProtection := s.position != nil
		if s.position != nil && s.position.side != desired {
			if err := s.close(bar.Open, bar.Timestamp, "signal"); err != nil {
				return Result{}, err
			}
		}
		if s.position == nil && desired != Flat && (!openBeforeProtection || openAfterProtection) {
			if err := s.open(bar); err != nil {
				return Result{}, err
			}
		}
		if err := s.protection(bar, false); err != nil {
			return Result{}, err
		}
		result.Equity = append(result.Equity, Equity{Timestamp: bar.Timestamp, Equity: s.mark(bar)})
		signal := next(bar)
		result.Signals = append(result.Signals, Signal{Timestamp: bar.Timestamp, Side: signal})
		desired = signal
	}
	if s.position != nil {
		last := bars[len(bars)-1]
		if err := s.close(last.Close, last.Timestamp, "end-of-data"); err != nil {
			return Result{}, err
		}
		result.Equity[len(bars)-1].Equity = s.cash
	}
	result.Trades = s.trades
	result.Metrics = metrics(result.Equity, s.trades, config.InitialCapital, s.fees)
	return result, nil
}

func metrics(curve []Equity, trades []Trade, capital, fees float64) Metrics {
	final := curve[len(curve)-1].Equity
	m := Metrics{InitialCapital: capital, FinalEquity: final, TotalReturn: final/capital - 1, TradeCount: len(trades), TotalFees: fees}
	peak := capital
	durations := make([]int64, 0, len(curve)-1)
	returns := make([]float64, 0, len(curve)-1)
	var sum float64
	for i := range curve {
		point := &curve[i]
		peak = max(peak, point.Equity)
		point.Drawdown = max(0, (peak-point.Equity)/peak)
		m.MaxDrawdown = max(m.MaxDrawdown, point.Drawdown)
		if i > 0 {
			prev := curve[i-1]
			durations = append(durations, point.Timestamp-prev.Timestamp)
			if prev.Equity != 0 {
				change := point.Equity/prev.Equity - 1
				returns = append(returns, change)
				sum += change
			}
		}
	}
	if len(returns) > 1 {
		slices.Sort(durations)
		middle := len(durations) / 2
		median := float64(durations[middle])
		if len(durations)%2 == 0 {
			median = (median + float64(durations[middle-1])) / 2
		}
		mean := sum / float64(len(returns))
		var squares float64
		for _, value := range returns {
			diff := value - mean
			squares += diff * diff
		}
		if squares > 0 {
			sharpe := mean / math.Sqrt(squares/float64(len(returns)-1)) * math.Sqrt(365.25*86400*1000/median)
			if Finite(sharpe) {
				m.SharpeRatio = &sharpe
			}
		}
	}
	var wins, losses float64
	var winCount int
	for _, trade := range trades {
		if trade.NetPnL > 0 {
			wins += trade.NetPnL
			winCount++
		} else {
			losses -= trade.NetPnL
		}
	}
	if losses > 0 {
		factor := wins / losses
		m.ProfitFactor = &factor
	}
	if len(trades) > 0 {
		m.WinRate = float64(winCount) / float64(len(trades))
	}
	return m
}

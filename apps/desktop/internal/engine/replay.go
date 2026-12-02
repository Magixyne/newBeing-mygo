package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shopspring/decimal"
)

type ReplayOrder struct {
	ID          string          `json:"id"`
	Side        string          `json:"side"`
	Type        string          `json:"type"`
	Quantity    decimal.Decimal `json:"quantity"`
	Price       *float64        `json:"price,omitempty"`
	StopLoss    *float64        `json:"stopLoss,omitempty"`
	TakeProfit  *float64        `json:"takeProfit,omitempty"`
	Status      string          `json:"status"`
	SubmittedAt int64           `json:"submittedAt"`
	Fill        *Fill           `json:"fill,omitempty"`
	Error       string          `json:"error,omitempty"`
}

type ReplayFill struct {
	Fill
	OrderID string `json:"orderId"`
	Reason  string `json:"reason"`
}

type Bracket struct {
	OrderID    string
	Quantity   decimal.Decimal
	StopLoss   *float64
	TakeProfit *float64
	OpenedAt   int64
}

// Replay contains only revealed prices. The store resolves the next bar from
// the frozen dataset and atomically commits it with the execution changes.
type Replay struct {
	Market
	ID        string        `json:"id"`
	DatasetID string        `json:"datasetId"`
	Source    string        `json:"source"`
	Revision  int           `json:"revision"`
	Finished  bool          `json:"finished"`
	Cursor    int64         `json:"cursor"`
	Bars      []Candle      `json:"bars"`
	Wallet    Portfolio     `json:"portfolio"`
	Slippage  float64       `json:"slippageRate"`
	Orders    []ReplayOrder `json:"orders"`
	Fills     []ReplayFill  `json:"fills"`
	Lots      []Bracket     `json:"lots"`
	Equity    []Equity      `json:"equity"`
	Notes     string        `json:"notes"`
	Tags      []string      `json:"tags"`
}

func NewReplay(m Market, bars []Candle, interval time.Duration) (Replay, error) {
	if interval <= 0 {
		return Replay{}, errors.New("replay requires a positive timeframe")
	}
	if err := ValidateHistory(bars, interval.Milliseconds()); err != nil {
		return Replay{}, err
	}
	config := DefaultConfig()
	return Replay{Market: m, Bars: slices.Clone(bars), Cursor: bars[len(bars)-1].Timestamp,
		Wallet: initialPortfolio(config.InitialCapital, config.FeeRate), Slippage: config.SlippageRate,
		Orders: []ReplayOrder{}, Fills: []ReplayFill{}, Equity: []Equity{}}, nil
}

func (r *Replay) Submit(order ReplayOrder) error {
	if r.Finished {
		return errors.New("replay has finished")
	}
	if order.ID == "" || order.Side != "buy" && order.Side != "sell" || order.Quantity.Sign() <= 0 ||
		order.Quantity.GreaterThan(decimal.NewFromInt(1_000_000)) || !order.Quantity.Equal(order.Quantity.Truncate(12)) {
		return errors.New("invalid replay order")
	}
	if (order.Type != "market" && order.Type != "limit" && order.Type != "stop") ||
		(order.Price == nil) != (order.Type == "market") {
		return errors.New("limit and stop orders require a price, market orders do not")
	}
	for _, price := range []*float64{order.Price, order.StopLoss, order.TakeProfit} {
		if price != nil && (!Finite(*price) || *price <= 0) {
			return errors.New("order prices must be finite and positive")
		}
	}
	if order.Side == "sell" && (order.StopLoss != nil || order.TakeProfit != nil) ||
		order.StopLoss != nil && order.TakeProfit != nil && *order.StopLoss >= *order.TakeProfit {
		return errors.New("invalid long-entry bracket")
	}
	for _, existing := range r.Orders {
		if existing.ID == order.ID {
			return errors.New("client order ID already exists")
		}
	}
	order.Status, order.SubmittedAt = "submitted", r.Cursor
	r.Orders = append(r.Orders, order)
	return nil
}

func (r *Replay) Cancel(id string) error {
	for i := range r.Orders {
		if r.Orders[i].ID == id && r.Orders[i].Status == "submitted" {
			r.Orders[i].Status = "cancelled"
			return nil
		}
	}
	return errors.New("pending order not found")
}

func (r *Replay) Journal(notes string, tags []string) error {
	if utf8.RuneCountInString(notes) > 20_000 || len(tags) > 20 {
		return errors.New("journal exceeds note or tag limit")
	}
	normalized := make([]string, 0, len(tags))
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if tag == "" || utf8.RuneCountInString(tag) > 80 {
			return errors.New("invalid journal tag")
		}
		if !slices.Contains(normalized, tag) {
			normalized = append(normalized, tag)
		}
	}
	r.Notes, r.Tags = notes, normalized
	return nil
}

func (r *Replay) Finish() {
	for i := range r.Orders {
		if r.Orders[i].Status == "submitted" {
			r.Orders[i].Status = "cancelled"
		}
	}
	r.Finished = true
}

func (r *Replay) fill(id, side, reason string, quantity decimal.Decimal, price float64, ts int64) (Fill, error) {
	wallet, fill, err := ApplyFill(r.Wallet, Fill{Side: side, Quantity: quantity, Price: decimal.NewFromFloat(price), Time: ts})
	if err != nil {
		return Fill{}, err
	}
	r.Wallet = wallet
	r.Fills = append(r.Fills, ReplayFill{Fill: fill, OrderID: id, Reason: reason})
	return fill, nil
}

func (r *Replay) brackets(b Candle, atOpen bool, onlyID string) error {
	for i := range r.Lots {
		lot := &r.Lots[i]
		if lot.Quantity.IsZero() || onlyID != "" && lot.OrderID != onlyID {
			continue
		}
		raw, reason := protect(b, lot.StopLoss, lot.TakeProfit, atOpen, lot.OpenedAt < b.Timestamp)
		if reason == "" {
			continue
		}
		if _, err := r.fill(lot.OrderID, "sell", reason, lot.Quantity, priceAfterSlippage(raw, r.Slippage, false), b.Timestamp); err != nil {
			return fmt.Errorf("bracket %s: %w", lot.OrderID, err)
		}
		lot.Quantity = decimal.Zero
	}
	r.Lots = slices.DeleteFunc(r.Lots, func(lot Bracket) bool { return lot.Quantity.IsZero() })
	return nil
}

func (r *Replay) reduceLots(qty decimal.Decimal) {
	for i := range r.Lots {
		lot := &r.Lots[i]
		used := decimal.Min(qty, lot.Quantity)
		lot.Quantity = lot.Quantity.Sub(used)
		qty = qty.Sub(used)
	}
	r.Lots = slices.DeleteFunc(r.Lots, func(lot Bracket) bool { return lot.Quantity.IsZero() })
}

func (o ReplayOrder) priceOn(bar Candle, atOpen bool, slip float64) (float64, bool) {
	buy := o.Side == "buy"
	if o.Type == "market" {
		return priceAfterSlippage(bar.Open, slip, buy), atOpen
	}
	price := *o.Price
	switch o.Type {
	case "limit":
		openHit := buy && bar.Open <= price || !buy && bar.Open >= price
		rangeHit := buy && bar.Low <= price || !buy && bar.High >= price
		if openHit != atOpen || !rangeHit {
			return 0, false
		}
		adjusted := priceAfterSlippage(price, slip, buy)
		if buy {
			return min(adjusted, price), true
		}
		return max(adjusted, price), true
	case "stop":
		openHit := buy && bar.Open >= price || !buy && bar.Open <= price
		rangeHit := buy && bar.High >= price || !buy && bar.Low <= price
		if openHit != atOpen || !rangeHit {
			return 0, false
		}
		if buy {
			return priceAfterSlippage(max(bar.Open, price), slip, true), true
		}
		return priceAfterSlippage(min(bar.Open, price), slip, false), true
	}
	return 0, false
}

func (r *Replay) Reveal(bar Candle, interval time.Duration) error {
	if r.Finished || interval <= 0 || bar.Timestamp != r.Cursor+interval.Milliseconds() {
		return errors.New("replay cannot advance across a gap or from a finished session")
	}
	if err := ValidateBar(bar); err != nil {
		return err
	}
	for _, atOpen := range []bool{true, false} {
		if err := r.brackets(bar, atOpen, ""); err != nil {
			return err
		}
		for i := range r.Orders {
			order := &r.Orders[i]
			if order.Status != "submitted" || order.SubmittedAt >= bar.Timestamp {
				continue
			}
			price, touched := order.priceOn(bar, atOpen, r.Slippage)
			if !touched {
				continue
			}
			if order.Side == "buy" && (order.StopLoss != nil && *order.StopLoss >= price || order.TakeProfit != nil && *order.TakeProfit <= price) {
				order.Status, order.Error = "rejected", "bracket must surround the actual entry fill"
				continue
			}
			fill, err := r.fill(order.ID, order.Side, "order", order.Quantity, price, bar.Timestamp)
			if err != nil {
				order.Status, order.Error = "rejected", err.Error()
				continue
			}
			order.Status, order.Fill = "filled", &fill
			if order.Side == "sell" {
				r.reduceLots(order.Quantity)
				continue
			}
			r.Lots = append(r.Lots, Bracket{order.ID, order.Quantity, order.StopLoss, order.TakeProfit, bar.Timestamp})
			if !atOpen {
				if err := r.brackets(bar, false, order.ID); err != nil {
					return err
				}
			}
		}
	}
	equity := r.Wallet.Quote.Add(r.Wallet.Base.Mul(decimal.NewFromFloat(bar.Close))).Round(8)
	r.Equity = append(r.Equity, Equity{Timestamp: bar.Timestamp, Equity: equity.InexactFloat64()})
	r.Bars = append(r.Bars, bar)
	r.Cursor = bar.Timestamp
	return nil
}

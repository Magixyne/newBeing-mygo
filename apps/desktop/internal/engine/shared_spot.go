package engine

import (
	"errors"
	"strings"

	"github.com/shopspring/decimal"
)

type SpotBalance struct {
	Total    decimal.Decimal `json:"total"`
	Reserved decimal.Decimal `json:"reserved"`
}

func (b SpotBalance) Available() decimal.Decimal { return b.Total.Sub(b.Reserved) }

type SpotPosition struct {
	Cost decimal.Decimal `json:"costBasis"`
	PnL  decimal.Decimal `json:"realizedPnl"`
}

type SpotIntent struct {
	ID         string          `json:"clientOrderId"`
	Symbol     string          `json:"symbol"`
	Side       string          `json:"side"`
	Quantity   decimal.Decimal `json:"quantity"`
	Protection decimal.Decimal `json:"maximumPrice"`
}

type SpotOrder struct {
	SpotIntent
	Status   string          `json:"status"`
	Asset    string          `json:"reservedAsset"`
	Reserved decimal.Decimal `json:"reservedAmount"`
	Created  int64           `json:"createdAt"`
	Updated  int64           `json:"updatedAt"`
	Detail   string          `json:"detail,omitempty"`
	Fill     *Fill           `json:"fill,omitempty"`
}

type SpotLedger struct {
	Order  string          `json:"orderId,omitempty"`
	Asset  string          `json:"asset"`
	Delta  decimal.Decimal `json:"delta"`
	Reason string          `json:"reason"`
	At     int64           `json:"timestamp"`
}

type SpotAccount struct {
	ID        string                  `json:"id"`
	Exchange  string                  `json:"exchange"`
	Quote     string                  `json:"quote"`
	FeeRate   decimal.Decimal         `json:"feeRate"`
	Balances  map[string]SpotBalance  `json:"balances"`
	Positions map[string]SpotPosition `json:"positions"`
	Orders    []SpotOrder             `json:"orders"`
	Ledger    []SpotLedger            `json:"ledger"`
}

func NewSpotAccount(id, venue, quote string, at int64) SpotAccount {
	base := decimal.NewFromInt(10_000)
	return SpotAccount{ID: id, Exchange: venue, Quote: quote, FeeRate: decimal.New(1, -3),
		Balances: map[string]SpotBalance{quote: {Total: base}}, Positions: map[string]SpotPosition{},
		Orders: []SpotOrder{}, Ledger: []SpotLedger{{Asset: quote, Delta: base, Reason: "initial-capital", At: at}}}
}

func (a SpotAccount) asset(symbol string) (string, error) {
	base, quote, found := strings.Cut(symbol, "/")
	if !found || quote != a.Quote || base == quote || !pairPattern.MatchString(symbol) {
		return "", errors.New("spot pair does not match the account settlement currency")
	}
	return base, nil
}
func (a SpotAccount) Portfolio(symbol string) (Portfolio, error) {
	base, err := a.asset(symbol)
	if err != nil {
		return Portfolio{}, err
	}
	pos := a.Positions[symbol]
	return Portfolio{Quote: a.Balances[a.Quote].Total, Base: a.Balances[base].Total, Cost: pos.Cost, PnL: pos.PnL, FeeRate: a.FeeRate}, nil
}

func (a *SpotAccount) Order(id string) *SpotOrder {
	for i := range a.Orders {
		if a.Orders[i].ID == id {
			return &a.Orders[i]
		}
	}
	return nil
}

func (a *SpotAccount) Reserve(in SpotIntent, at int64) (SpotOrder, bool, error) {
	if o := a.Order(in.ID); o != nil {
		if o.Symbol != in.Symbol || o.Side != in.Side || !o.Quantity.Equal(in.Quantity) || !o.Protection.Equal(in.Protection) {
			return SpotOrder{}, false, errors.New("order ID already belongs to different intent terms")
		}
		return *o, true, nil
	}
	base, err := a.asset(in.Symbol)
	if err != nil {
		return SpotOrder{}, false, err
	}
	if in.ID == "" || len(in.ID) > 160 || in.Side != "buy" && in.Side != "sell" || !arbPrice(in.Quantity) || !arbPrice(in.Protection) {
		return SpotOrder{}, false, errors.New("invalid spot order or price protection")
	}
	asset, amount := base, in.Quantity
	if in.Side == "buy" {
		notional := in.Quantity.Mul(in.Protection).Round(8)
		if notional.Sign() <= 0 {
			return SpotOrder{}, false, errors.New("order notional is below simulator precision")
		}
		asset, amount = a.Quote, notional.Add(notional.Mul(a.FeeRate).Round(8))
	}
	balance := a.Balances[asset]
	if balance.Available().LessThan(amount) {
		return SpotOrder{}, false, errors.New("insufficient available spot balance")
	}
	balance.Reserved = balance.Reserved.Add(amount)
	a.Balances[asset] = balance
	o := SpotOrder{SpotIntent: in, Status: "submitted", Asset: asset, Reserved: amount, Created: at, Updated: at}
	a.Orders = append(a.Orders, o)
	return o, false, nil
}

func (a *SpotAccount) release(o *SpotOrder, status, detail string, at int64) error {
	b := a.Balances[o.Asset]
	if b.Reserved.LessThan(o.Reserved) {
		return errors.New("spot reservation invariant failed")
	}
	b.Reserved = b.Reserved.Sub(o.Reserved)
	a.Balances[o.Asset] = b
	o.Status, o.Detail, o.Updated = status, detail, at
	return nil
}

func (a *SpotAccount) Settle(id string, price decimal.Decimal, at int64) (SpotOrder, error) {
	o := a.Order(id)
	if o == nil {
		return SpotOrder{}, errors.New("spot order not found")
	}
	if o.Status != "submitted" {
		return *o, nil
	}
	if !arbPrice(price) {
		return SpotOrder{}, errors.New("invalid observed fill price")
	}
	if o.Side == "buy" && price.GreaterThan(o.Protection) || o.Side == "sell" && price.LessThan(o.Protection) {
		err := a.release(o, "rejected", "Observed bid/ask exceeded order price protection.", at)
		return *o, err
	}
	base, err := a.asset(o.Symbol)
	if err != nil {
		return SpotOrder{}, err
	}
	before, err := a.Portfolio(o.Symbol)
	if err != nil {
		return SpotOrder{}, err
	}
	after, fill, err := ApplyFill(before, Fill{Side: o.Side, Quantity: o.Quantity, Price: price, Time: at})
	if err != nil {
		if releaseErr := a.release(o, "rejected", err.Error(), at); releaseErr != nil {
			return SpotOrder{}, releaseErr
		}
		return *o, nil
	}
	if err := a.release(o, "filled", "", at); err != nil {
		return SpotOrder{}, err
	}
	b, q := a.Balances[base], a.Balances[a.Quote]
	b.Total, q.Total = after.Base, after.Quote
	a.Balances[base], a.Balances[a.Quote] = b, q
	a.Positions[o.Symbol] = SpotPosition{after.Cost, after.PnL}
	o.Fill = &fill
	a.Ledger = append(a.Ledger, SpotLedger{id, a.Quote, after.Quote.Sub(before.Quote), "fill", at},
		SpotLedger{id, base, after.Base.Sub(before.Base), "fill", at})
	return *o, nil
}

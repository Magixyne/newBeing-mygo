package workstation

import (
	"context"
	"errors"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/market"
	"github.com/SwufeFox/newBeing/desktop/internal/store"
	"github.com/shopspring/decimal"
)

func (s Service) PrepareOrder(ctx context.Context, m engine.Market, side string, quantity decimal.Decimal, protection *decimal.Decimal) (store.PaperPreview, error) {
	if err := s.DB.LiveAllowed(ctx); err != nil {
		return store.PaperPreview{}, err
	}
	if err := market.Validate(m); err != nil {
		return store.PaperPreview{}, err
	}
	if quantity.Sign() <= 0 || quantity.Exponent() < -24 || quantity.Exponent() > 24 {
		return store.PaperPreview{}, errors.New("enter a positive quantity with valid precision")
	}
	feed, ok := s.Feed.(interface {
		SpotRule(context.Context, engine.Market) (engine.InstrumentRule, error)
	})
	if !ok {
		return store.PaperPreview{}, errors.New("spot instrument verification is unavailable")
	}
	rule, err := feed.SpotRule(ctx, m)
	if err != nil {
		return store.PaperPreview{}, err
	}
	if quantity.LessThan(rule.MinimumQuantity) || rule.QuantityStep.Sign() > 0 && !quantity.Mod(rule.QuantityStep).IsZero() {
		return store.PaperPreview{}, errors.New("quantity does not match the instrument minimum or lot step")
	}
	q, err := s.Feed.Quote(ctx, m)
	if err != nil {
		return store.PaperPreview{}, err
	}
	price := q.Bid
	if side == "buy" {
		price = q.Ask
	}
	if rule.MinimumNotional != nil && price.Mul(quantity).LessThan(*rule.MinimumNotional) {
		return store.PaperPreview{}, errors.New("order value is below the instrument minimum")
	}
	return s.DB.CreatePreview(ctx, m, side, quantity, protection, q)
}

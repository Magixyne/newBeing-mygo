package workstation

import (
	"context"
	"errors"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/shopspring/decimal"
)

func (s Service) PrepareOrder(ctx context.Context, m engine.Market, side string, quantity decimal.Decimal, protection *decimal.Decimal) (model.PaperPreview, error) {
	if err := s.DB.LiveAllowed(ctx); err != nil {
		return model.PaperPreview{}, err
	}
	if err := model.ValidateMarket(m); err != nil {
		return model.PaperPreview{}, err
	}
	if quantity.Sign() <= 0 || quantity.Exponent() < -24 || quantity.Exponent() > 24 {
		return model.PaperPreview{}, errors.New("enter a positive quantity with valid precision")
	}
	feed, ok := s.Feed.(interface {
		SpotRule(context.Context, engine.Market) (engine.InstrumentRule, error)
	})
	if !ok {
		return model.PaperPreview{}, errors.New("spot instrument verification is unavailable")
	}
	// Neither public observation depends on the other. A rule failure
	// cancels the quote request, and the store still checks freshness at write time.
	quoteCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type observation struct {
		quote model.Quote
		err   error
	}
	quotes := make(chan observation, 1)
	go func() {
		q, err := s.Feed.Quote(quoteCtx, m)
		quotes <- observation{q, err}
	}()
	rule, err := feed.SpotRule(ctx, m)
	if err != nil {
		return model.PaperPreview{}, err
	}
	if quantity.LessThan(rule.MinimumQuantity) || rule.QuantityStep.Sign() > 0 && !quantity.Mod(rule.QuantityStep).IsZero() {
		return model.PaperPreview{}, errors.New("quantity does not match the instrument minimum or lot step")
	}
	var result observation
	select {
	case result = <-quotes:
	case <-ctx.Done():
		return model.PaperPreview{}, ctx.Err()
	}
	if result.err != nil {
		return model.PaperPreview{}, result.err
	}
	q := result.quote
	price := q.Bid
	if side == "buy" {
		price = q.Ask
	}
	if rule.MinimumNotional != nil && price.Mul(quantity).LessThan(*rule.MinimumNotional) {
		return model.PaperPreview{}, errors.New("order value is below the instrument minimum")
	}
	return s.DB.CreatePreview(ctx, m, side, quantity, protection, q)
}

package workstation

import (
	"context"
	"errors"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/market"
)

type ContractFeed interface {
	Instrument(context.Context, string) (engine.Instrument, error)
	Instruments(context.Context, string, string) ([]engine.Instrument, error)
	ContractQuote(context.Context, engine.Instrument) (engine.ContractQuote, error)
	ContractHistory(context.Context, engine.Instrument) (market.History, error)
}

func (s Service) Contracts(ctx context.Context) (ContractFeed, error) {
	if err := s.DB.LiveAllowed(ctx); err != nil {
		return nil, err
	}
	f, ok := s.Feed.(ContractFeed)
	if !ok {
		return nil, errors.New("derivatives feed unavailable")
	}
	return f, nil
}

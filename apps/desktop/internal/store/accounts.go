package store

import (
	"context"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
)

func (s *Store) Accounts(ctx context.Context) (model.Accounts, error) {
	spot, err := readLocal(ctx, s, func() ([]engine.SpotAccount, error) {
		return readSpotAccounts(ctx, s.db, spotAccountRows+` ORDER BY id,sequence`)
	})
	if err != nil {
		return model.Accounts{}, err
	}
	contracts, err := readLocalList[engine.ContractAccount](ctx, s, "SELECT payload FROM desktop_contract_accounts ORDER BY id")
	if err != nil {
		return model.Accounts{}, err
	}
	return model.Accounts{Spot: spot, Contracts: contracts}, nil
}

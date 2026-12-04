package store

import (
	"context"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
)

func (s *Store) Accounts(ctx context.Context) (model.Accounts, error) {
	spot, err := readLocalList[engine.SpotAccount](ctx, s, "SELECT payload FROM desktop_shared_spot ORDER BY id")
	if err != nil {
		return model.Accounts{}, err
	}
	contracts, err := readLocalList[engine.ContractAccount](ctx, s, "SELECT payload FROM desktop_contract_accounts ORDER BY id")
	return model.Accounts{Spot: spot, Contracts: contracts}, err
}

package store

import (
	"context"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
)

type Accounts struct {
	Spot      []engine.SpotAccount     `json:"spot"`
	Contracts []engine.ContractAccount `json:"derivatives"`
}

func (s *Store) Accounts(ctx context.Context) (Accounts, error) {
	spot, err := readLocalList[engine.SpotAccount](ctx, s, "SELECT payload FROM desktop_shared_spot ORDER BY id")
	if err != nil {
		return Accounts{}, err
	}
	contracts, err := readLocalList[engine.ContractAccount](ctx, s, "SELECT payload FROM desktop_contract_accounts ORDER BY id")
	return Accounts{Spot: spot, Contracts: contracts}, err
}

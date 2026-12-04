package model

import (
	"errors"
	"slices"
	"strings"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/shopspring/decimal"
)

var (
	ErrReplay     = errors.New("finish the active Replay before accessing public market data, research or normal Paper")
	ErrNoNext     = errors.New("the frozen dataset has no further bars")
	ErrConflict   = errors.New("replay changed in another window; reload and try again")
	ErrPriceMoved = errors.New("the public quote is outside your price protection")
)

type Accounts struct {
	Spot      []engine.SpotAccount     `json:"spot"`
	Contracts []engine.ContractAccount `json:"derivatives"`
}

type Preferences struct {
	Language  string  `json:"language,omitempty"`
	Inspector float32 `json:"inspectorWidth"`
	Watchlist float32 `json:"watchlistWidth"`
	Contrast  bool    `json:"alternateDirectionColors"`
}

type Navigation struct {
	ID        string `json:"id"`
	Workspace string `json:"workspace"`
	ResultID  string `json:"resultId,omitempty"`
	ReplayID  string `json:"replayId,omitempty"`
	At        int64  `json:"requestedAt"`
}

type ReplayCommand struct {
	Action      string
	Order       engine.ReplayOrder
	CancelID    string
	Notes       string
	Tags        []string
	SaveJournal bool
}

type PaperPreview struct {
	ID         string          `json:"id"`
	Market     engine.Market   `json:"market"`
	Side       string          `json:"side"`
	Quantity   decimal.Decimal `json:"quantity"`
	Price      decimal.Decimal `json:"referencePrice"`
	Protection decimal.Decimal `json:"priceProtection"`
	Notional   decimal.Decimal `json:"estimatedNotional"`
	Fee        decimal.Decimal `json:"estimatedFee"`
	Status     string          `json:"status"`
	Created    int64           `json:"createdAt"`
	Expires    int64           `json:"expiresAt"`
	Fill       *engine.Fill    `json:"fill,omitempty"`
}

func ExportWatchlist(exchange string, symbols []string) (string, error) {
	if !slices.Contains(Exchanges, exchange) {
		return "", errors.New("unsupported export venue")
	}
	prefix := strings.ToUpper(exchange)
	if exchange == "coinbaseexchange" {
		prefix = "COINBASE"
	}
	out := make([]string, 0, len(symbols))
	for _, pair := range symbols {
		if err := ValidateMarket(engine.Market{Exchange: exchange, Symbol: pair, Timeframe: "15m"}); err != nil {
			return "", err
		}
		out = append(out, prefix+":"+strings.ReplaceAll(pair, "/", ""))
	}
	return strings.Join(out, ","), nil
}

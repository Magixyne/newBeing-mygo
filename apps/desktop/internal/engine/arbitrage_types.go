package engine

import (
	"encoding/json"

	"github.com/shopspring/decimal"
)

const ArbitrageVersion = "newbeing-go-arbitrage/1"

type Sample struct {
	StartAt int64 `json:"startAt"`
	EndAt   int64 `json:"endAt"`
}

type ArbLeg struct {
	ID         string           `json:"clientOrderId"`
	Account    string           `json:"account"`
	Instrument string           `json:"instrumentKey"`
	Side       string           `json:"side"`
	Quantity   decimal.Decimal  `json:"quantity"`
	OrderType  string           `json:"orderType"`
	Limit      *decimal.Decimal `json:"limitPrice"`
	PostOnly   bool             `json:"postOnly"`
}

type ArbPolicy struct {
	MaxExposure      decimal.Decimal  `json:"maxUnhedgedExposure"`
	MaxNakedMS       int64            `json:"maxNakedTimeMs"`
	CountPending     bool             `json:"countPendingExposure"`
	FailurePolicy    string           `json:"failurePolicy"`
	RemediationLimit *decimal.Decimal `json:"remediationPriceLimit"`
	ExitLimit        *decimal.Decimal `json:"exitPriceLimit"`
}

type ArbExecution struct {
	ID           string           `json:"id,omitempty"`
	Version      string           `json:"version,omitempty"`
	OrderDelay   int64            `json:"orderDelayMs"`
	CancelDelay  int64            `json:"cancelDelayMs"`
	Queue        string           `json:"queueModel"`
	DepthShare   *decimal.Decimal `json:"depthShare"`
	Maker        decimal.Decimal  `json:"makerFeeRate"`
	Taker        decimal.Decimal  `json:"takerFeeRate"`
	Slippage     decimal.Decimal  `json:"slippageRate"`
	BookFraction *decimal.Decimal `json:"bookLiquidityFraction,omitempty"`
}

type ArbCapital struct {
	Account   string          `json:"account"`
	Venue     string          `json:"venue"`
	Currency  string          `json:"currency"`
	Amount    decimal.Decimal `json:"amount"`
	Inventory []ArbInventory  `json:"inventory,omitempty"`
}

type ArbInventory struct {
	Instrument string          `json:"instrumentKey"`
	Quantity   decimal.Decimal `json:"quantity"`
	Basis      decimal.Decimal `json:"basisPrice"`
}

type ArbCondition struct {
	Code        string          `json:"code"`
	Description string          `json:"description"`
	Metric      string          `json:"metric"`
	Comparator  string          `json:"comparator"`
	Threshold   decimal.Decimal `json:"threshold"`
}

type ArbEvidence struct {
	Dataset     string `json:"dataset"`
	Instruments string `json:"instruments"`
	Funding     string `json:"funding"`
	FX          string `json:"fx"`
	Depth       string `json:"depth"`
}

type ArbDraft struct {
	Hypothesis     string         `json:"hypothesis"`
	DatasetID      string         `json:"datasetId"`
	InstrumentKeys []string       `json:"instrumentKeys"`
	Legs           []ArbLeg       `json:"legs"`
	Policy         ArbPolicy      `json:"policy"`
	Execution      ArbExecution   `json:"execution"`
	Capital        []ArbCapital   `json:"capital"`
	Terminal       string         `json:"terminalPolicy"`
	Conditions     []ArbCondition `json:"falsification"`
	Evidence       ArbEvidence    `json:"evidence"`
	ParentID       *string        `json:"parentSpecId"`
	Sample         *Sample        `json:"sample"`
}

type ArbSpec struct {
	ArbDraft
	ID             string            `json:"specId"`
	Implementation string            `json:"implementation"`
	RuleHashes     map[string]string `json:"instrumentHashes"`
	Stress         *ArbStress        `json:"stressScenario,omitempty"`
	CreatedAt      string            `json:"createdAt"`
}

type ArbStress struct {
	Label    string           `json:"label"`
	Maker    *decimal.Decimal `json:"makerFeeRate,omitempty"`
	Taker    *decimal.Decimal `json:"takerFeeRate,omitempty"`
	Delay    *int64           `json:"orderDelayMs,omitempty"`
	Fraction *decimal.Decimal `json:"bookLiquidityFraction,omitempty"`
	Size     *decimal.Decimal `json:"sizeMultiplier,omitempty"`
}

type ArbFill struct {
	Order      string          `json:"clientOrderId"`
	Instrument string          `json:"instrumentKey"`
	Account    string          `json:"account"`
	Side       string          `json:"side"`
	Price      decimal.Decimal `json:"price"`
	Quantity   decimal.Decimal `json:"quantity"`
	Fee        decimal.Decimal `json:"fee"`
	Slippage   decimal.Decimal `json:"slippage"`
	Liquidity  string          `json:"liquidity"`
	At         int64           `json:"at"`
	Reason     string          `json:"reason"`
	Source     string          `json:"sourceEventId,omitempty"`
}

type ArbLegReport struct {
	ID         string          `json:"clientOrderId"`
	Instrument string          `json:"instrumentKey"`
	Requested  decimal.Decimal `json:"requested"`
	Filled     decimal.Decimal `json:"filled"`
	Remaining  decimal.Decimal `json:"remaining"`
	Status     string          `json:"status"`
	Fees       decimal.Decimal `json:"fees"`
	Reasons    []string        `json:"reasons"`
	Late       int             `json:"lateReports"`
}

type ArbPositionReport struct {
	Instrument string          `json:"instrumentKey"`
	Underlying string          `json:"underlying"`
	Quantity   decimal.Decimal `json:"quantity"`
	Base       decimal.Decimal `json:"baseEquivalent"`
}

type ArbAccountReport struct {
	ID        string              `json:"id"`
	Account   string              `json:"account"`
	Venue     string              `json:"venue"`
	Currency  string              `json:"currency"`
	Cash      decimal.Decimal     `json:"cash"`
	Reserved  decimal.Decimal     `json:"reserved"`
	Realized  decimal.Decimal     `json:"realized"`
	Fees      decimal.Decimal     `json:"fees"`
	Funding   decimal.Decimal     `json:"funding"`
	Borrow    decimal.Decimal     `json:"borrowFees"`
	Positions []ArbPositionReport `json:"positions"`
	Margin    *struct{}           `json:"margin"`
	Risk      string              `json:"riskState"`
}

type ArbCurrencyAmounts struct {
	Prices        decimal.Decimal `json:"pricePnl"`
	Fees          decimal.Decimal `json:"fees"`
	Funding       decimal.Decimal `json:"funding"`
	CashDelta     decimal.Decimal `json:"cashDelta"`
	PositionDelta decimal.Decimal `json:"positionValueDelta"`
	Slippage      decimal.Decimal `json:"slippage"`
}
type ArbPnL struct {
	Currency      *string                       `json:"currency"`
	Net           *decimal.Decimal              `json:"netPnl"`
	Prices        decimal.Decimal               `json:"pricePnl"`
	Fees          decimal.Decimal               `json:"fees"`
	Funding       decimal.Decimal               `json:"funding"`
	Borrow        decimal.Decimal               `json:"borrowFees"`
	CashDelta     decimal.Decimal               `json:"cashDelta"`
	PositionDelta decimal.Decimal               `json:"positionValueDelta"`
	Reconciled    bool                          `json:"reconciled"`
	Comparable    bool                          `json:"comparable"`
	Note          *string                       `json:"note"`
	ByCurrency    map[string]ArbCurrencyAmounts `json:"byCurrency"`
}

type ExposureReport struct {
	Gross     decimal.Decimal `json:"maxGrossExposure"`
	Net       decimal.Decimal `json:"maxUnhedgedExposure"`
	Potential decimal.Decimal `json:"maxPotentialExposure"`
	NakedMS   int64           `json:"nakedTimeMs"`
}

type ArbRisk struct {
	MaxExposure  decimal.Decimal           `json:"maxUnhedgedExposure"`
	NakedMS      int64                     `json:"nakedTimeMs"`
	Breaches     []string                  `json:"breaches"`
	ByUnderlying map[string]ExposureReport `json:"exposureByUnderlying"`
}

type ArbCosts struct {
	Fees        decimal.Decimal `json:"fees"`
	Slippage    decimal.Decimal `json:"slippage"`
	Funding     decimal.Decimal `json:"funding"`
	Borrow      decimal.Decimal `json:"borrow"`
	Unavailable bool            `json:"-"`
}

type ArbMarkout struct {
	Instrument string          `json:"instrumentKey"`
	At         int64           `json:"at"`
	Horizon    int64           `json:"horizonMs"`
	Value      decimal.Decimal `json:"markout"`
	Matured    bool            `json:"matured"`
}

type ArbResultEvidence struct {
	Provenance  []string `json:"provenance"`
	State       string   `json:"state"`
	Funding     string   `json:"funding"`
	Unavailable []string `json:"unavailable"`
}

type ArbFinding struct {
	Code      string           `json:"code"`
	Triggered bool             `json:"triggered"`
	Observed  *decimal.Decimal `json:"observed"`
	State     string           `json:"state"`
	Detail    string           `json:"detail"`
}

type ArbReport struct {
	RunID         string                     `json:"runId"`
	SpecID        string                     `json:"specId"`
	OutcomeID     string                     `json:"outcomeId"`
	Status        string                     `json:"status"`
	Legs          []ArbLegReport             `json:"legs"`
	Accounts      []ArbAccountReport         `json:"accounts"`
	Residual      map[string]decimal.Decimal `json:"residualExposure"`
	FundingEvents int                        `json:"fundingEvents"`
	PnL           ArbPnL                     `json:"pnl"`
	Markout       []ArbMarkout               `json:"markout"`
	Risk          ArbRisk                    `json:"risk"`
	Costs         ArbCosts                   `json:"costs"`
	Evidence      ArbResultEvidence          `json:"evidence"`
	Findings      []ArbFinding               `json:"falsification"`
	CreatedAt     string                     `json:"createdAt"`
}

// Mixed settlements carry only per-currency amounts in the wire report.
func (p ArbPnL) MarshalJSON() ([]byte, error) {
	type wire ArbPnL
	if p.Currency != nil {
		return json.Marshal(wire(p))
	}
	return json.Marshal(struct {
		wire
		Prices        *decimal.Decimal `json:"pricePnl"`
		Fees          *decimal.Decimal `json:"fees"`
		Funding       *decimal.Decimal `json:"funding"`
		Borrow        *decimal.Decimal `json:"borrowFees"`
		CashDelta     *decimal.Decimal `json:"cashDelta"`
		PositionDelta *decimal.Decimal `json:"positionValueDelta"`
	}{
		wire: wire(p),
	})
}
func (c ArbCosts) MarshalJSON() ([]byte, error) {
	type wire ArbCosts
	if !c.Unavailable {
		return json.Marshal(wire(c))
	}
	return []byte(`{"fees":null,"slippage":null,"funding":null,"borrow":null}`), nil
}

func (c *ArbCosts) UnmarshalJSON(data []byte) error {
	type wire ArbCosts
	var raw struct {
		wire
		Fees *decimal.Decimal `json:"fees"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*c = ArbCosts(raw.wire)
	if raw.Fees == nil {
		c.Unavailable = true
	} else {
		c.Fees = *raw.Fees
	}
	return nil
}

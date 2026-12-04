package engine

import "time"

const AlphaVersion = "newbeing-go-alpha/1"

const alphaAnnualization = 250

// AlphaDataset is a frozen, single-currency panel. Dates are exchange session
// labels, and asset keys are stable instrument IDs across the entire panel.
type AlphaDataset struct {
	Name       string         `json:"name"`
	Currency   string         `json:"currency"`
	Source     string         `json:"source"`
	ReceivedAt time.Time      `json:"received_at,omitempty,omitzero"`
	Sessions   []AlphaSession `json:"sessions"`
}

type AlphaSession struct {
	Date    string                      `json:"date"`
	OpenAt  time.Time                   `json:"open_at"`
	CloseAt time.Time                   `json:"close_at"`
	Assets  map[string]AlphaObservation `json:"assets"`
}

type AlphaObservation struct {
	Open        *float64            `json:"open,omitempty"`
	AvailableAt time.Time           `json:"available_at,omitempty,omitzero"`
	ReceivedAt  time.Time           `json:"received_at,omitempty,omitzero"`
	Source      string              `json:"source,omitempty"`
	Values      map[string]*float64 `json:"values,omitempty"`
	Groups      map[string]string   `json:"groups,omitempty"`
	Universes   []string            `json:"universes,omitempty"`
}

type AlphaSettings struct {
	StartDate      string   `json:"start_date,omitempty"`
	EndDate        string   `json:"end_date,omitempty"`
	Universe       string   `json:"universe,omitempty"`
	Neutralization string   `json:"neutralization,omitempty"`
	Decay          int      `json:"decay,omitempty"`
	Truncation     *float64 `json:"truncation,omitempty"`
	Pasteurize     *bool    `json:"pasteurize,omitempty"`
	BookSize       float64  `json:"book_size,omitempty"`
	FeeRate        float64  `json:"fee_rate,omitempty"`
}

type AlphaInput struct {
	DatasetID  string        `json:"dataset_id"`
	Expression string        `json:"expression"`
	Settings   AlphaSettings `json:"settings,omitempty"`
}

type AlphaRun struct {
	ID            string          `json:"id,omitempty"`
	EngineVersion string          `json:"engine_version"`
	Input         AlphaInput      `json:"input"`
	Currency      string          `json:"currency"`
	Metrics       AlphaMetrics    `json:"metrics"`
	Yearly        []AlphaYear     `json:"yearly"`
	Daily         []AlphaDay      `json:"daily"`
	LastPositions []AlphaPosition `json:"last_positions"`
}

type AlphaDay struct {
	Date      string  `json:"date"`
	PnL       float64 `json:"pnl"`
	Traded    float64 `json:"traded"`
	Long      int     `json:"long"`
	Short     int     `json:"short"`
	MaxWeight float64 `json:"max_weight"`
}

type AlphaPosition struct {
	Asset    string  `json:"asset"`
	Quantity float64 `json:"quantity"`
	Open     float64 `json:"open"`
	Weight   float64 `json:"weight"`
}

type AlphaMetrics struct {
	Sessions   int      `json:"sessions"`
	Sharpe     *float64 `json:"sharpe"`
	Returns    float64  `json:"returns"`
	Turnover   float64  `json:"turnover"`
	Fitness    *float64 `json:"fitness"`
	Drawdown   float64  `json:"drawdown"`
	MarginBPS  *float64 `json:"margin_bps"`
	LongCount  float64  `json:"long_count"`
	ShortCount float64  `json:"short_count"`
	MaxWeight  float64  `json:"max_weight"`
}

type AlphaYear struct {
	Year    int          `json:"year"`
	Metrics AlphaMetrics `json:"metrics"`
}

type AlphaCheck struct {
	Name      string   `json:"name"`
	Status    string   `json:"status"`
	Value     *float64 `json:"value,omitempty"`
	Threshold *float64 `json:"threshold,omitempty"`
	Detail    string   `json:"detail"`
}

type AlphaScreen struct {
	LocalPass bool         `json:"local_pass"`
	Checks    []AlphaCheck `json:"checks"`
}

type AlphaCorrelation struct {
	Max         *float64 `json:"max"`
	Compared    int      `json:"compared"`
	Unavailable int      `json:"unavailable"`
	BlockedBy   []string `json:"blocked_by"`
}

type AlphaPnL struct {
	Date string  `json:"date"`
	PnL  float64 `json:"pnl"`
}

type AlphaPnLComparison struct {
	Overlap       int      `json:"overlap"`
	LocalDays     int      `json:"local_days"`
	ReferenceDays int      `json:"reference_days"`
	Correlation   *float64 `json:"correlation"`
}

type alphaInputs struct {
	rows, cols int
	field      func(string) ([]float64, bool)
	group      func(string) ([]string, bool)
	allowed    []bool
}

type alphaGrid struct {
	assets  []string
	members []bool
	inputs  alphaInputs
}

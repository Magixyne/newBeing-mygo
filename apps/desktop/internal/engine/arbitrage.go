package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/shopspring/decimal"
)

const maxArbTime = 8_640_000_000_000_000

var unit = decimal.NewFromInt(1)
var maxArbRate = decimal.New(1, -1)

func arbNumber(v decimal.Decimal) bool {
	return v.Exponent() >= -80 && v.Exponent() <= 80 && v.NumDigits() <= 80 && v.Equal(v.Truncate(12))
}

func arbNonnegative(v decimal.Decimal) bool        { return arbNumber(v) && v.Sign() >= 0 }
func arbPrice(v decimal.Decimal) bool              { return arbNumber(v) && v.Sign() > 0 }
func arbPriceOrNil(v *decimal.Decimal) bool        { return v == nil || arbPrice(*v) }
func arbRounded(v decimal.Decimal) decimal.Decimal { return v.Round(12) }

func RuleVisible(r InstrumentRule, at int64) bool {
	return r.Source.ObservedAt <= at && r.EffectiveAt <= at && (r.SupersededAt == nil || at < *r.SupersededAt)
}

var arbVenues = []string{"binance", "okx", "deribit", "coinbaseexchange", "kraken"}
var arbProvenances = []string{"public-live", "recorded-history", "test-fixture", "simulated-fill", "shadow-quote"}

func ValidateInstrument(r InstrumentRule) error {
	if r.Key != r.Venue+":"+r.Product || !slices.Contains(arbVenues, r.Venue) || r.Product == "" ||
		strings.Contains(r.Product, "@") || len(r.Key) > 200 || r.Version < 0 || r.EffectiveAt < 0 || r.Source.ObservedAt < 0 ||
		r.SupersededAt != nil && *r.SupersededAt <= r.EffectiveAt || !arbPrice(r.Multiplier) ||
		!arbNonnegative(r.QuantityStep) || !arbNonnegative(r.MinimumQuantity) || !arbNonnegative(r.PriceTick) ||
		!arbPriceOrNil(r.MinimumNotional) ||
		!slices.Contains([]string{"spot", "perpetual", "future", "option"}, r.MarketType) ||
		!slices.Contains([]string{"base", "contract"}, r.QuantityUnit) {
		return errors.New("invalid instrument identity, dates or lot rules")
	}
	for _, asset := range []string{r.Underlying, r.Quote, r.Settle} {
		if len(asset) == 0 || len(asset) > 20 || strings.ContainsFunc(asset, func(c rune) bool { return c < '0' || c > '9' && c < 'A' || c > 'Z' }) {
			return errors.New("invalid instrument asset code")
		}
	}
	if r.Funding != nil && (!arbNumber(r.Funding.Rate) || r.Funding.Interval <= 0 || !slices.IsSorted(r.Funding.Settlements)) {
		return errors.New("invalid funding terms")
	}
	if r.Conversion != nil && !arbPrice(r.Conversion.Ratio) {
		return errors.New("invalid conversion ratio")
	}
	if r.Expiry != nil && (r.Expiry.At <= 0 || r.Expiry.At > maxArbTime || !arbPriceOrNil(r.Expiry.OfficialPrice)) {
		return errors.New("invalid expiry terms")
	}
	return nil
}

type arbOrder struct {
	ArbLeg
	Filled, Fees, QueueAhead, Reserved decimal.Decimal
	LiveAt                             int64
	CancelRequested, CancelAt          *int64
	Status                             string
	Reasons                            []string
	Late                               int
	Activated, Remediation             bool
}

func (o *arbOrder) working() bool              { return o.Status == "pending" || o.Status == "partially-filled" }
func (o *arbOrder) remaining() decimal.Decimal { return o.Quantity.Sub(o.Filled) }

type arbPosition struct {
	Rule            InstrumentRule
	Quantity, Entry decimal.Decimal
}
type arbAccount struct {
	ArbCapital
	Cash, Reserved, Realized, Fees, Funding decimal.Decimal
	OpeningInventoryValue                   decimal.Decimal
	Positions                               map[string]arbPosition
}
type arbLevel struct {
	BookLevel
	Observed decimal.Decimal
	Source   string
	At       int64
}
type arbBook struct{ Bids, Asks []arbLevel }
type arbQuote struct {
	Bid, Ask *decimal.Decimal
	Source   string
	At       int64
}
type arbMark struct {
	Price  decimal.Decimal
	Source string
}
type arbRiskState struct {
	ExposureReport
	Since, FlatAt int64
	Active        bool
}
type pendingMarkout struct {
	Instrument, Side string
	At, Horizon      int64
	Price, Base      decimal.Decimal
}

type ArbEngine struct {
	spec                                                    ArbSpec
	rules                                                   map[string]InstrumentRule
	orders                                                  []*arbOrder
	accounts                                                map[string]*arbAccount
	last                                                    int64
	books                                                   map[string]arbBook
	quotes                                                  map[string]arbQuote
	marks, indices                                          map[string]arbMark
	funding                                                 map[string]*fundingJournal
	halted, settled, trades, official, breaches, provenance map[string]bool
	fills                                                   []ArbFill
	risk                                                    map[string]*arbRiskState
	markouts                                                []ArbMarkout
	pending                                                 []pendingMarkout
	hasDepth                                                bool
	unwindStarted                                           bool
}

func NewArbEngine(spec ArbSpec, rules map[string]InstrumentRule, hasDepth bool) (*ArbEngine, error) {
	if spec.Sample == nil || spec.Sample.StartAt < 0 || spec.Sample.EndAt > maxArbTime || spec.Sample.EndAt <= spec.Sample.StartAt ||
		len(spec.Legs) < 2 || len(spec.Legs) > 8 || len(spec.Capital) == 0 || len(spec.Capital) > 8 ||
		!slices.Contains([]string{"close-at-last-event", "official-settlement", "leave-open"}, spec.Terminal) {
		return nil, errors.New("invalid experiment range, basket, capital or terminal policy")
	}
	ex, p := spec.Execution, spec.Policy
	if ex.OrderDelay < 0 || ex.CancelDelay < 0 || ex.OrderDelay > maxArbTime-spec.Sample.EndAt || ex.CancelDelay > maxArbTime-spec.Sample.EndAt ||
		!slices.Contains([]string{"trade-through", "queue-position", "depth-share"}, ex.Queue) ||
		p.MaxNakedMS < 0 || !arbNonnegative(p.MaxExposure) || !arbPriceOrNil(p.RemediationLimit) || !arbPriceOrNil(p.ExitLimit) ||
		!slices.Contains([]string{"hold-and-flag", "complete-missing", "unwind-unhedged"}, p.FailurePolicy) ||
		p.FailurePolicy == "unwind-unhedged" && p.RemediationLimit == nil {
		return nil, errors.New("invalid latency, queue model or basket protection")
	}
	for _, rate := range []decimal.Decimal{ex.Maker, ex.Taker, ex.Slippage} {
		if !arbNonnegative(rate) || rate.GreaterThan(maxArbRate) {
			return nil, errors.New("fees and slippage must be between 0 and 0.1")
		}
	}
	for _, ratio := range []*decimal.Decimal{ex.DepthShare, ex.BookFraction} {
		if ratio != nil && (!arbNonnegative(*ratio) || ratio.GreaterThan(unit)) {
			return nil, errors.New("liquidity fractions must be between 0 and 1")
		}
	}
	if spec.Evidence.Funding == "assumed" || spec.Evidence.Depth == "missing" && ex.Queue != "trade-through" {
		return nil, errors.New("declared evidence cannot support the funding or queue model")
	}
	e := &ArbEngine{spec: spec, rules: rules, last: spec.Sample.StartAt, hasDepth: hasDepth,
		accounts: map[string]*arbAccount{}, books: map[string]arbBook{}, quotes: map[string]arbQuote{},
		marks: map[string]arbMark{}, indices: map[string]arbMark{}, funding: map[string]*fundingJournal{},
		halted: map[string]bool{}, settled: map[string]bool{}, trades: map[string]bool{}, official: map[string]bool{},
		breaches: map[string]bool{}, provenance: map[string]bool{}, risk: map[string]*arbRiskState{},
		fills: []ArbFill{}, markouts: []ArbMarkout{}}
	currencies := map[string]bool{}
	for _, c := range spec.Capital {
		if c.Account == "" || e.accounts[c.Account] != nil || !arbPrice(c.Amount) || c.Currency == "" ||
			!slices.Contains(arbVenues, c.Venue) {
			return nil, errors.New("invalid or duplicate capital account")
		}
		currencies[c.Currency] = true
		a := &arbAccount{ArbCapital: c, Cash: c.Amount, Positions: map[string]arbPosition{}}
		if len(c.Inventory) > 16 {
			return nil, errors.New("too many initial spot inventory entries")
		}
		for _, inventory := range c.Inventory {
			r, ok := rules[inventory.Instrument]
			if !ok || r.MarketType != "spot" || r.Venue != c.Venue || r.Quote != c.Currency || r.Settle != c.Currency ||
				!arbPrice(inventory.Basis) || !arbPrice(inventory.Quantity) || r.QuantityStep.Sign() > 0 && !inventory.Quantity.Mod(r.QuantityStep).IsZero() {
				return nil, fmt.Errorf("invalid initial spot inventory for %s", inventory.Instrument)
			}
			if _, exists := a.Positions[r.Key]; exists {
				return nil, fmt.Errorf("duplicate initial spot inventory for %s", inventory.Instrument)
			}
			a.Positions[r.Key] = arbPosition{Rule: r, Quantity: inventory.Quantity, Entry: inventory.Basis}
			a.OpeningInventoryValue = a.OpeningInventoryValue.Add(inventory.Basis.Mul(inventory.Quantity).Mul(r.Multiplier))
		}
		e.accounts[c.Account] = a
	}
	if len(currencies) > 1 && spec.Evidence.FX != "observed" {
		return nil, errors.New("mixed-currency capital requires recorded FX evidence")
	}
	seen := map[string]bool{}
	for _, leg := range spec.Legs {
		r, ok := rules[leg.Instrument]
		a := e.accounts[leg.Account]
		if !ok || r.Venue != aVenue(a) || r.Settle != aCurrency(a) || r.Quote != r.Settle || r.MarketType == "option" ||
			r.Key != leg.Instrument || !RuleVisible(r, spec.Sample.StartAt) || ValidateInstrument(r) != nil {
			return nil, fmt.Errorf("leg %q requires matching capital and an applicable linear or spot rule", leg.ID)
		}
		if leg.ID == "" || seen[leg.ID] || !arbPrice(leg.Quantity) || leg.Quantity.LessThan(r.MinimumQuantity) ||
			r.QuantityStep.Sign() > 0 && !leg.Quantity.Mod(r.QuantityStep).IsZero() ||
			leg.Side != "buy" && leg.Side != "sell" || leg.OrderType != "limit" && leg.OrderType != "market" ||
			(leg.Limit != nil) != (leg.OrderType == "limit") || !arbPriceOrNil(leg.Limit) ||
			leg.PostOnly && leg.Limit == nil || leg.Limit != nil && r.PriceTick.Sign() > 0 && !leg.Limit.Mod(r.PriceTick).IsZero() {
			return nil, fmt.Errorf("invalid leg or instrument lot/tick constraints: %s", leg.ID)
		}
		if leg.Limit != nil && r.MinimumNotional != nil && leg.Limit.Mul(leg.Quantity).Mul(r.Multiplier).LessThan(*r.MinimumNotional) {
			return nil, fmt.Errorf("leg %q is below the instrument's minimum notional", leg.ID)
		}
		seen[leg.ID] = true
		e.addOrder(leg, spec.Sample.StartAt, false, nil)
		if r.MarketType != "spot" && e.funding[r.Key] == nil {
			e.funding[r.Key] = newFundingJournal()
		}
	}
	for _, c := range spec.Conditions {
		if c.Code == "" || !arbNumber(c.Threshold) || !slices.Contains([]string{"netPnl", "fundingPnl", "maxUnhedgedExposure", "nakedTimeMs", "costRatio"}, c.Metric) ||
			!slices.Contains([]string{">", ">=", "<", "<="}, c.Comparator) {
			return nil, errors.New("invalid falsification condition")
		}
	}
	e.refreshRisk(e.last)
	return e, nil
}

func aVenue(a *arbAccount) string {
	if a == nil {
		return ""
	}
	return a.Venue
}
func aCurrency(a *arbAccount) string {
	if a == nil {
		return ""
	}
	return a.Currency
}

func (e *ArbEngine) addOrder(leg ArbLeg, at int64, remediate bool, reasons []string) {
	o := &arbOrder{ArbLeg: leg, LiveAt: at + e.spec.Execution.OrderDelay, Status: "pending", Reasons: reasons, Remediation: remediate}
	if leg.Side == "buy" && leg.Limit != nil && e.rules[leg.Instrument].MarketType == "spot" {
		o.Reserved = leg.Limit.Mul(leg.Quantity).Mul(e.rules[leg.Instrument].Multiplier).
			Mul(unit.Add(decimal.Max(e.spec.Execution.Maker, e.spec.Execution.Taker)))
		a := e.accounts[leg.Account]
		a.Reserved = a.Reserved.Add(o.Reserved)
	}
	e.orders = append(e.orders, o)
}

func (e *ArbEngine) RequestCancel(id string, at int64) error {
	if at < e.last || at > e.spec.Sample.EndAt {
		return errors.New("cancel time is outside the revealed event range")
	}
	for _, o := range e.orders {
		if o.ID != id {
			continue
		}
		if o.working() && o.CancelRequested == nil {
			cancelAt := at + e.spec.Execution.CancelDelay
			o.CancelRequested, o.CancelAt = &at, &cancelAt
		}
		return nil
	}
	return fmt.Errorf("unknown order %q", id)
}

func (e *ArbEngine) release(o *arbOrder, amount decimal.Decimal) {
	take := decimal.Min(o.Reserved, amount)
	o.Reserved = o.Reserved.Sub(take)
	a := e.accounts[o.Account]
	a.Reserved = a.Reserved.Sub(take)
}

func (e *ArbEngine) closedOrder(o *arbOrder, status, reason string) {
	o.Status = status
	o.Reasons = append(o.Reasons, reason)
	e.release(o, o.Reserved)
}

func (e *ArbEngine) Apply(event MarketEvent) error {
	t, k, p := event.ObservedAt, event.Instrument, event.Payload
	if t < e.last || t > e.spec.Sample.EndAt {
		return fmt.Errorf("event %q is outside the ordered sample", event.ID)
	}
	if r, ok := e.rules[k]; ok && r.Venue != event.Venue {
		return fmt.Errorf("event %q venue does not match the frozen instrument", event.ID)
	}
	e.last = t
	e.provenance[event.Provenance] = true

	for _, o := range e.orders {
		if rule := e.rules[o.Instrument]; o.working() && rule.Expiry != nil && t >= rule.Expiry.At {
			e.closedOrder(o, "cancelled", "INSTRUMENT_EXPIRED")
		} else if o.working() && o.CancelAt != nil && t >= *o.CancelAt {
			e.closedOrder(o, "cancelled", "CANCELLED_AFTER_DELAY")
		}
	}
	e.mature(t, false)
	if event.Quality != "ok" {
		delete(e.books, k)
		delete(e.quotes, k)
		e.breaches["UNUSABLE_EVENT:"+event.ID] = true
		e.remediate(t)
		return nil
	}
	if p.Kind == "official-settlement" {
		e.settle(event)
	}
	if p.Kind == "halt" || p.Kind == "resume" {
		e.halted[k] = p.Kind == "halt"
		delete(e.books, k)
		delete(e.quotes, k)
	}
	updated := e.reveal(event)
	for _, o := range e.orders {
		if o.working() && o.LiveAt <= t && !e.halted[o.Instrument] && !e.settled[o.Instrument] {
			first := !o.Activated
			_, bookKnown := e.books[o.Instrument]
			_, quoteKnown := e.quoteFor(o)
			if first && o.PostOnly && !bookKnown && quoteKnown == nil {
				continue
			}
			if first {
				e.activate(o)
			}
			if o.working() && !o.PostOnly && (first || updated && k == o.Instrument) {
				e.aggress(o, t)
			}
		}
	}
	switch p.Kind {
	case "trade":
		if !e.halted[k] && !e.settled[k] {
			e.matchTrade(event)
		}
	case "mark", "index":
		marks := e.marks
		if p.Kind == "index" {
			marks = e.indices
		}
		marks[k] = arbMark{p.Price, event.ID}
		if j := e.funding[k]; j != nil {
			j.Prices = append(j.Prices, arbChange{t, p.Price})
		}
	case "funding-settlement":
		e.applyFunding(event)
	case "rule-change":
		e.convert(event)
	}
	e.remediate(t)
	return nil
}

func (e *ArbEngine) visibleFraction(q decimal.Decimal, old *arbLevel) decimal.Decimal {
	fraction := e.spec.Execution.BookFraction
	change := q
	base := decimal.Zero
	if old != nil {
		change = q.Sub(old.Observed)
		base = old.Quantity
	}
	if fraction != nil {
		change = change.Mul(*fraction)
	}
	return decimal.Max(decimal.Zero, base.Add(change))
}

func (e *ArbEngine) levels(levels []BookLevel, previous []arbLevel, id string, at int64, bid bool) []arbLevel {
	old := map[string]*arbLevel{}
	if e.spec.Execution.BookFraction != nil {
		for i := range previous {
			old[previous[i].Price.String()] = &previous[i]
		}
	}
	next := make([]arbLevel, 0, len(levels))
	for _, l := range levels {
		observed := l.Quantity
		l.Quantity = e.visibleFraction(observed, old[l.Price.String()])
		next = append(next, arbLevel{l, observed, id, at})
	}
	sortBook(next, bid)
	return next
}

func sortBook(levels []arbLevel, bid bool) {
	slices.SortStableFunc(levels, func(a, b arbLevel) int {
		if bid {
			return b.Price.Cmp(a.Price)
		}
		return a.Price.Cmp(b.Price)
	})
}

func (e *ArbEngine) reveal(event MarketEvent) bool {
	k, p := event.Instrument, event.Payload
	book, exists := e.books[k]
	if e.halted[k] || e.settled[k] {
		return false
	}
	switch p.Kind {
	case "book-snapshot":
		e.books[k] = arbBook{e.levels(p.Bids, book.Bids, event.ID, event.ObservedAt, true), e.levels(p.Asks, book.Asks, event.ID, event.ObservedAt, false)}
	case "book-delta":
		if !exists {
			e.breaches["DELTA_WITHOUT_SNAPSHOT:"+k] = true
			return false
		}
		levels := &book.Asks
		if p.Side == "bid" {
			levels = &book.Bids
		}
		i := slices.IndexFunc(*levels, func(l arbLevel) bool { return l.Price.Equal(p.Price) })
		switch {
		case i >= 0 && p.Quantity.IsZero():
			*levels = slices.Delete(*levels, i, i+1)
		case i >= 0:
			level := &(*levels)[i]
			level.Quantity = e.visibleFraction(p.Quantity, level)
			level.Observed, level.Source, level.At = p.Quantity, event.ID, event.ObservedAt
		case p.Quantity.Sign() > 0:
			*levels = append(*levels, arbLevel{BookLevel{p.Price, e.visibleFraction(p.Quantity, nil)}, p.Quantity, event.ID, event.ObservedAt})
			sortBook(*levels, p.Side == "bid")
		}
		e.books[k] = book
	case "quote":
		e.quotes[k] = arbQuote{p.Bid, p.Ask, event.ID, event.ObservedAt}
	default:
		return false
	}
	return true
}

func (o *arbOrder) within(price decimal.Decimal) bool {
	return o.Limit == nil || o.Side == "buy" && price.LessThanOrEqual(*o.Limit) || o.Side == "sell" && price.GreaterThanOrEqual(*o.Limit)
}

func (e *ArbEngine) activate(o *arbOrder) {
	o.Activated = true
	if o.Limit == nil {
		return
	}
	book, exists := e.books[o.Instrument]
	if exists {
		same, opposite := book.Asks, book.Bids
		if o.Side == "buy" {
			same, opposite = book.Bids, book.Asks
		}
		if e.spec.Execution.Queue == "queue-position" {
			for _, l := range same {
				if l.Price.Equal(*o.Limit) {
					o.QueueAhead = l.Quantity
					if e.spec.Execution.BookFraction != nil {
						o.QueueAhead = l.Observed
					}
					break
				}
			}
		}
		if o.PostOnly {
			for _, l := range opposite {
				if l.Observed.Sign() > 0 && o.within(l.Price) {
					e.closedOrder(o, "rejected", "POST_ONLY_WOULD_CROSS")
					break
				}
			}
		}
	} else if o.PostOnly {
		_, price := e.quoteFor(o)
		if price != nil && o.within(*price) {
			e.closedOrder(o, "rejected", "POST_ONLY_WOULD_CROSS")
		}
	}
}

func (e *ArbEngine) quoteFor(o *arbOrder) (arbQuote, *decimal.Decimal) {
	q := e.quotes[o.Instrument]
	if e.last-q.At > 30_000 {
		return q, nil
	}
	if o.Side == "buy" {
		return q, q.Ask
	}
	return q, q.Bid
}

func (e *ArbEngine) aggress(o *arbOrder, t int64) {
	book, exists := e.books[o.Instrument]
	if !exists {
		q, price := e.quoteFor(o)
		if price != nil && o.Limit == nil && e.spec.Execution.BookFraction == nil &&
			e.execute(o, *price, o.remaining(), t, "taker", "quote", q.Source).Sign() > 0 {
			e.breaches["QUOTE_ONLY_FILL:"+o.Instrument] = true
		}
		return
	}
	levels := book.Bids
	if o.Side == "buy" {
		levels = book.Asks
	}
	for i := range levels {
		l := &levels[i]
		if !o.working() || !o.within(l.Price) {
			break
		}
		if t-l.At > 30_000 {
			continue
		}
		l.Quantity = l.Quantity.Sub(e.execute(o, l.Price, l.Quantity, t, "taker", "book", l.Source))
	}
}

func (e *ArbEngine) matchTrade(ev MarketEvent) {
	p := ev.Payload
	if p.Aggressor != "buy" && p.Aggressor != "sell" {
		return
	}
	key := ev.Instrument + "\x00" + p.TradeID
	if e.trades[key] {
		return
	}
	e.trades[key] = true
	remaining := p.Quantity
	model := e.spec.Execution.Queue
	depth := decimal.Zero
	if e.spec.Execution.DepthShare != nil {
		depth = p.Quantity.Mul(*e.spec.Execution.DepthShare)
	}
	for _, o := range e.orders {
		if remaining.Sign() <= 0 {
			break
		}
		if !o.working() || !o.Activated || o.Instrument != ev.Instrument || o.Limit == nil ||
			p.Aggressor == o.Side || !o.within(p.Price) || model == "trade-through" && p.Price.Equal(*o.Limit) {
			continue
		}
		if model == "queue-position" && o.QueueAhead.Sign() > 0 {
			consumed := decimal.Min(o.QueueAhead, remaining)
			remaining = remaining.Sub(consumed)
			for _, resting := range e.orders {
				if resting.Instrument == o.Instrument && resting.Side == o.Side && resting.Limit != nil && resting.Limit.Equal(*o.Limit) {
					resting.QueueAhead = decimal.Max(decimal.Zero, resting.QueueAhead.Sub(consumed))
				}
			}
		}
		available := remaining
		if model == "depth-share" {
			available = decimal.Min(depth, remaining)
		}
		filled := e.execute(o, *o.Limit, available, ev.ObservedAt, "maker", "trade", ev.ID)
		remaining = remaining.Sub(filled)
		if model == "depth-share" {
			depth = depth.Sub(filled)
		}
	}
}

func (e *ArbEngine) execute(o *arbOrder, price, available decimal.Decimal, at int64, liquidity, reason, source string) decimal.Decimal {
	r := e.rules[o.Instrument]
	unadjusted := price
	if liquidity == "taker" {
		slip := e.spec.Execution.Slippage
		if o.Side == "sell" {
			slip = slip.Neg()
		}
		price = price.Mul(unit.Add(slip))
		if !o.within(price) {
			return decimal.Zero
		}
	}
	step := r.QuantityStep
	if step.IsZero() {
		step = decimal.New(1, -12)
	}
	qty := decimal.Min(o.remaining(), available)
	qty = qty.Sub(qty.Mod(step))
	if qty.Sign() <= 0 {
		return decimal.Zero
	}
	if r.MinimumNotional != nil && o.Filled.IsZero() && price.Mul(o.Quantity).Mul(r.Multiplier).LessThan(*r.MinimumNotional) {
		e.closedOrder(o, "rejected", "BELOW_MINIMUM_NOTIONAL")
		return decimal.Zero
	}
	a := e.accounts[o.Account]
	unitCost := price.Mul(r.Multiplier)
	rate := e.spec.Execution.Taker
	if liquidity == "maker" {
		rate = e.spec.Execution.Maker
	}
	if r.MarketType == "spot" && o.Side == "sell" {
		qty = decimal.Min(qty, a.Positions[o.Instrument].Quantity)
		if qty.Sign() <= 0 {
			e.breaches["INSUFFICIENT_SPOT_INVENTORY:"+o.ID] = true
			e.closedOrder(o, "rejected", "INSUFFICIENT_SPOT_INVENTORY")
			return decimal.Zero
		}
	}
	if r.MarketType == "spot" && o.Side == "buy" {
		// This order may spend its own reservation. Other orders' reservations remain committed.
		cash := decimal.Max(decimal.Zero, a.Cash.Sub(a.Reserved.Sub(o.Reserved)))
		perLot := unitCost.Mul(unit.Add(rate)).Mul(step)
		lots, _ := cash.QuoRem(perLot, 0)
		qty = decimal.Min(qty, lots.Mul(step))
		if qty.Sign() <= 0 {
			e.breaches["INSUFFICIENT_ACCOUNT_CASH:"+o.ID] = true
			e.closedOrder(o, "rejected", "INSUFFICIENT_ACCOUNT_CASH")
			return decimal.Zero
		}
	}
	base := qty.Mul(r.Multiplier)
	fee := price.Mul(base).Mul(rate)
	e.release(o, o.Reserved.Mul(qty).DivRound(o.remaining(), 48))
	e.postPosition(a, r, o.Side, qty, price, fee, at)
	o.Filled = o.Filled.Add(qty)
	o.Fees = o.Fees.Add(fee)
	o.Status = "partially-filled"
	if o.Filled.Equal(o.Quantity) {
		o.Status = "filled"
		e.release(o, o.Reserved)
	}
	if o.CancelRequested != nil && at >= *o.CancelRequested && at < *o.CancelAt {
		o.Late++
	}
	e.fills = append(e.fills, ArbFill{Order: o.ID, Instrument: o.Instrument, Account: o.Account, Side: o.Side,
		Price: arbRounded(price), Quantity: arbRounded(qty), Fee: arbRounded(fee), Slippage: arbRounded(price.Sub(unadjusted).Abs().Mul(base)),
		Liquidity: liquidity, At: at, Reason: reason, Source: source})
	for _, h := range []int64{30_000, 300_000, 900_000} {
		e.pending = append(e.pending, pendingMarkout{o.Instrument, o.Side, at, h, price, base})
	}
	return qty
}

func (e *ArbEngine) postPosition(a *arbAccount, r InstrumentRule, side string, qty, price, fee decimal.Decimal, at int64) {
	position, exists := a.Positions[r.Key]
	if !exists {
		position = arbPosition{Rule: r, Entry: price}
	}
	before := position.Quantity
	signed := qty
	if side == "sell" {
		signed = qty.Neg()
	}
	after := before.Add(signed)
	if r.MarketType == "spot" {
		a.Cash = a.Cash.Sub(signed.Mul(r.Multiplier).Mul(price))
	}
	closing := decimal.Zero
	if before.Sign() != 0 && before.Sign() != signed.Sign() {
		closing = decimal.Min(before.Abs(), qty)
		gain := price.Sub(position.Entry).Mul(closing).Mul(r.Multiplier).Mul(decimal.NewFromInt(int64(before.Sign())))
		a.Realized = a.Realized.Add(gain)
		if r.MarketType != "spot" {
			a.Cash = a.Cash.Add(gain)
		}
	}
	switch {
	case after.IsZero():
		delete(a.Positions, r.Key)
	default:
		if before.Sign() != after.Sign() {
			position.Entry = price
		} else if closing.IsZero() {
			position.Entry = position.Entry.Mul(before.Abs()).Add(price.Mul(qty)).DivRound(after.Abs(), 48)
		}
		position.Quantity = after
		a.Positions[r.Key] = position
	}
	a.Cash = a.Cash.Sub(fee)
	a.Fees = a.Fees.Add(fee)
	if j := e.funding[r.Key]; j != nil {
		j.position(a.Account, at, after.Mul(r.Multiplier))
	}
}

func ValidHypothesis(s string) bool {
	n := utf8.RuneCountInString(strings.TrimSpace(s))
	return n >= 10 && n <= 1_000
}

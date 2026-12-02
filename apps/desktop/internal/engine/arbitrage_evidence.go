package engine

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

type arbChange struct {
	At    int64
	Value decimal.Decimal
}
type fundingProblem struct {
	Invalid bool
	Detail  string
}
type fundingJournal struct {
	Positions map[string][]arbChange
	Prices    []arbChange
	Settled   map[int64]bool
	Problems  map[int64]fundingProblem
}

func newFundingJournal() *fundingJournal {
	return &fundingJournal{Positions: map[string][]arbChange{}, Settled: map[int64]bool{}, Problems: map[int64]fundingProblem{}}
}
func (j *fundingJournal) position(account string, at int64, value decimal.Decimal) {
	h := j.Positions[account]
	if len(h) == 0 && value.IsZero() {
		return
	}
	if len(h) > 0 && h[len(h)-1].At == at {
		h[len(h)-1].Value = value
	} else {
		h = append(h, arbChange{at, value})
	}
	if len(h) == 1 && h[0].Value.IsZero() {
		delete(j.Positions, account)
		return
	}
	j.Positions[account] = h
}
func changeAt(history []arbChange, at int64, inclusive bool) decimal.Decimal {
	index := sort.Search(len(history), func(i int) bool { return history[i].At > at || !inclusive && history[i].At == at })
	if index == 0 {
		return decimal.Zero
	}
	return history[index-1].Value
}

func (e *ArbEngine) applyFunding(event MarketEvent) {
	k, p := event.Instrument, event.Payload
	j := e.funding[k]
	if j == nil {
		return
	}
	at := p.SettlementTime
	key := k + ":" + strconv.FormatInt(at, 10)
	switch {
	case j.Settled[at]:
		e.breaches["DUPLICATE_FUNDING_SETTLEMENT:"+key] = true
		return
	case at < 0 || at > event.ObservedAt:
		j.Problems[at] = fundingProblem{true, "invalid funding settlement time for " + key}
		e.breaches["INVALID_FUNDING_SETTLEMENT_TIME:"+key] = true
		return
	case at < e.spec.Sample.StartAt:
		return
	case p.Currency != e.rules[k].Settle:
		j.Problems[at] = fundingProblem{true, "funding settlement currency mismatch for " + key}
		e.breaches["FUNDING_CURRENCY_MISMATCH:"+key] = true
		return
	}
	if !p.Rate.IsZero() {
		price := changeAt(j.Prices, at, true)
		for _, c := range e.spec.Capital {
			a := e.accounts[c.Account]
			qty := changeAt(j.Positions[a.Account], at, false)
			if qty.IsZero() {
				continue
			}
			if price.Sign() <= 0 {
				j.Problems[at] = fundingProblem{false, "mark or index visible at funding settlement for " + key}
				e.breaches["MISSING_FUNDING_PRICE:"+key] = true
				return
			}
			cash := qty.Mul(price).Mul(p.Rate).Neg()
			a.Cash = a.Cash.Add(cash)
			a.Funding = a.Funding.Add(cash)
		}
	}
	delete(j.Problems, at)
	j.Settled[at] = true
}

func (e *ArbEngine) convert(event MarketEvent) {
	r, ok := e.rules[event.Payload.SpecKey]
	if !ok || r.Conversion == nil || r.Conversion.EffectiveAt > event.ObservedAt {
		e.breaches["UNMODELLED_RULE_CHANGE:"+event.Payload.SpecKey] = true
		return
	}
	for _, a := range e.accounts {
		p, ok := a.Positions[r.Key]
		if !ok {
			continue
		}
		p.Quantity = p.Quantity.DivRound(r.Conversion.Ratio, 48)
		p.Entry = p.Entry.Mul(r.Conversion.Ratio)
		a.Positions[r.Key] = p
		if j := e.funding[r.Key]; j != nil {
			j.position(a.Account, event.ObservedAt, p.Quantity.Mul(r.Multiplier))
		}
	}
}

func (e *ArbEngine) settle(event MarketEvent) {
	k, p := event.Instrument, event.Payload
	key := fmt.Sprintf("%s:%d:%s", k, event.ObservedAt, p.Currency)
	if e.official[key] {
		return
	}
	e.official[key] = true
	r, ok := e.rules[k]
	if !ok || r.Settle != p.Currency {
		e.breaches["SETTLEMENT_CURRENCY_MISMATCH:"+k] = true
		return
	}
	for _, a := range e.accounts {
		held, ok := a.Positions[k]
		if !ok {
			continue
		}
		side := "sell"
		if held.Quantity.Sign() < 0 {
			side = "buy"
		}
		e.postPosition(a, r, side, held.Quantity.Abs(), p.Price, decimal.Zero, event.ObservedAt)
	}
	e.settled[k] = true
	delete(e.books, k)
	delete(e.quotes, k)
	for _, o := range e.orders {
		if o.Instrument == k && o.working() {
			e.closedOrder(o, "cancelled", "INSTRUMENT_SETTLED")
		}
	}
}

func (e *ArbEngine) valuation(k string) (arbMark, bool) {
	m, ok := e.marks[k]
	if ok {
		return m, true
	}
	m, ok = e.indices[k]
	return m, ok
}
func (e *ArbEngine) mature(at int64, inclusive bool) {
	keep := e.pending[:0]
	for _, p := range e.pending {
		if maturity := p.At + p.Horizon; at < maturity || at == maturity && !inclusive {
			keep = append(keep, p)
			continue
		}
		m, ok := e.valuation(p.Instrument)
		if !ok {
			continue
		}
		value := m.Price.Sub(p.Price).Mul(p.Base)
		if p.Side == "sell" {
			value = value.Neg()
		}
		e.markouts = append(e.markouts, ArbMarkout{p.Instrument, p.At, p.Horizon, arbRounded(value), true})
	}
	e.pending = keep
}

func (e *ArbEngine) refreshRisk(at int64) {
	type exposure struct{ net, gross, buys, sells decimal.Decimal }
	totals := map[string]exposure{}
	for _, a := range e.accounts {
		for _, p := range a.Positions {
			u := p.Rule.Underlying
			x := totals[u]
			n := p.Quantity.Mul(p.Rule.Multiplier)
			x.net = x.net.Add(n)
			x.gross = x.gross.Add(n.Abs())
			totals[u] = x
		}
	}
	for _, o := range e.orders {
		if !o.working() {
			continue
		}
		r := e.rules[o.Instrument]
		x := totals[r.Underlying]
		q := o.remaining().Mul(r.Multiplier)
		if o.Side == "buy" {
			x.buys = x.buys.Add(q)
		} else {
			x.sells = x.sells.Add(q)
		}
		totals[r.Underlying] = x
	}
	peak := decimal.Zero
	for u, x := range totals {
		r := e.risk[u]
		if r == nil {
			r = &arbRiskState{FlatAt: -1}
			e.risk[u] = r
		}
		net := x.net.Abs()
		potential := decimal.Max(x.net.Add(x.buys).Abs(), x.net.Sub(x.sells).Abs())
		r.Gross = decimal.Max(r.Gross, x.gross)
		r.Net = decimal.Max(r.Net, net)
		r.Potential = decimal.Max(r.Potential, potential)
		compare := net
		if e.spec.Policy.CountPending {
			compare = potential
		}
		peak = decimal.Max(peak, compare)
		if !net.IsZero() {
			if !r.Active && r.FlatAt != at {
				r.Since = at
			}
			r.Active = true
		}
	}
	if peak.GreaterThan(e.spec.Policy.MaxExposure) {
		e.breaches["EXPOSURE_LIMIT:"+arbRounded(peak).String()] = true
	}
	for u, r := range e.risk {
		if !r.Active {
			continue
		}
		elapsed := at - r.Since
		r.NakedMS = max(r.NakedMS, elapsed)
		if elapsed > e.spec.Policy.MaxNakedMS {
			e.breaches["NAKED_TIME_LIMIT:"+strconv.FormatInt(elapsed, 10)] = true
		}
		if totals[u].net.IsZero() {
			r.Active = false
			r.FlatAt = at
		}
	}
}

// Replacement orders are submitted after an event has been applied. They
// cannot fill on the event that caused the failure.
func (e *ArbEngine) remediate(at int64) {
	for _, o := range slices.Clone(e.orders) {
		if o.Remediation || (o.Status != "rejected" && o.Status != "cancelled") || o.remaining().Sign() <= 0 {
			continue
		}
		e.breaches["INCOMPLETE_LEG:"+o.ID] = true
		policy := e.spec.Policy.FailurePolicy
		if policy == "complete-missing" {
			leg := o.ArbLeg
			leg.Limit = e.spec.Policy.RemediationLimit
			leg.PostOnly = false
			leg.Quantity = o.remaining()
			leg.OrderType = "market"
			if leg.Limit != nil {
				leg.OrderType = "limit"
			}
			leg.ID = o.ID + ":remediate"
			if !e.halted[o.Instrument] && !e.settled[o.Instrument] &&
				!slices.ContainsFunc(e.orders, func(other *arbOrder) bool { return other.ID == leg.ID }) {
				e.addOrder(leg, at, true, []string{"REMEDIATION"})
			}
		}
		if policy == "unwind-unhedged" && !e.unwindStarted {
			e.unwindStarted = true
			for _, pending := range e.orders {
				if !pending.Remediation && pending.working() {
					_ = e.RequestCancel(pending.ID, at)
				}
			}
		}
	}
	if e.unwindStarted && !slices.ContainsFunc(e.orders, func(o *arbOrder) bool { return !o.Remediation && o.working() }) {
		e.unwindExposure(at)
	}
	e.refreshRisk(at)
}

func (e *ArbEngine) unwindExposure(at int64) {
	if slices.ContainsFunc(e.orders, func(o *arbOrder) bool { return o.Remediation }) {
		return
	}
	net := map[string]decimal.Decimal{}
	for _, a := range e.accounts {
		for _, p := range a.Positions {
			net[p.Rule.Underlying] = net[p.Rule.Underlying].Add(p.Quantity.Mul(p.Rule.Multiplier))
		}
	}
	for _, c := range e.spec.Capital {
		for _, key := range slices.Sorted(maps.Keys(e.accounts[c.Account].Positions)) {
			p := e.accounts[c.Account].Positions[key]
			r := p.Rule
			open := net[r.Underlying]
			if open.Sign() == 0 || open.Sign() != p.Quantity.Sign() || e.halted[key] || e.settled[key] {
				continue
			}
			step := r.QuantityStep
			if step.Sign() <= 0 {
				step = decimal.New(1, -12)
			}
			lots, _ := open.Abs().QuoRem(r.Multiplier.Mul(step), 0)
			qty := decimal.Min(p.Quantity.Abs(), lots.Mul(step))
			if qty.Sign() <= 0 {
				continue
			}
			side := "sell"
			if open.Sign() < 0 {
				side = "buy"
				net[r.Underlying] = open.Add(qty.Mul(r.Multiplier))
			} else {
				net[r.Underlying] = open.Sub(qty.Mul(r.Multiplier))
			}
			e.addOrder(ArbLeg{ID: "unwind:" + c.Account + ":" + key, Account: c.Account, Instrument: key,
				Side: side, Quantity: qty, OrderType: "limit", Limit: e.spec.Policy.RemediationLimit}, at, true, []string{"UNWIND"})
		}
	}
}

func (e *ArbEngine) Finish() ArbReport {
	at := e.spec.Sample.EndAt
	e.mature(at, true)
	for _, o := range e.orders {
		if o.working() {
			e.closedOrder(o, "cancelled", "SAMPLE_ENDED")
			if !o.Remediation {
				e.breaches["INCOMPLETE_LEG:"+o.ID] = true
			}
		}
	}
	if e.spec.Terminal == "close-at-last-event" {
		for _, c := range e.spec.Capital {
			a := e.accounts[c.Account]
			for _, k := range slices.Sorted(maps.Keys(a.Positions)) {
				p := a.Positions[k]
				if _, ok := e.books[k]; !ok || e.halted[k] || e.settled[k] {
					e.breaches["NO_TERMINAL_EXECUTABLE_BOOK:"+k] = true
					continue
				}
				side := "sell"
				if p.Quantity.Sign() < 0 {
					side = "buy"
				}
				o := &arbOrder{ArbLeg: ArbLeg{ID: "terminal:" + k + ":" + a.Account, Instrument: k, Account: a.Account,
					Side: side, Quantity: p.Quantity.Abs(), OrderType: "market", Limit: e.spec.Policy.ExitLimit}, Status: "pending"}
				e.aggress(o, at)
				if o.remaining().Sign() > 0 {
					e.breaches["TERMINAL_REMAINDER:"+k] = true
				}
			}
		}
	}
	e.refreshRisk(at)
	return e.report(at)
}

func (e *ArbEngine) Fills() []ArbFill { return slices.Clone(e.fills) }

func (e *ArbEngine) report(at int64) ArbReport {
	r := ArbReport{RunID: e.spec.ID, SpecID: e.spec.ID, Status: "completed", CreatedAt: time.UnixMilli(at).UTC().Format("2006-01-02T15:04:05.000Z"),
		Legs: []ArbLegReport{}, Accounts: []ArbAccountReport{}, Residual: map[string]decimal.Decimal{},
		Markout: slices.Clone(e.markouts), Findings: []ArbFinding{}, Risk: ArbRisk{ByUnderlying: map[string]ExposureReport{}}}
	r.PnL.ByCurrency = map[string]ArbCurrencyAmounts{}
	unmarked := []string{}
	for _, c := range e.spec.Capital {
		a := e.accounts[c.Account]
		flow := r.PnL.ByCurrency[a.Currency]
		flow.CashDelta = flow.CashDelta.Add(a.Cash.Sub(a.Amount))
		flow.PositionDelta = flow.PositionDelta.Sub(a.OpeningInventoryValue)
		flow.Prices = flow.Prices.Add(a.Realized)
		flow.Fees = flow.Fees.Add(a.Fees)
		flow.Funding = flow.Funding.Add(a.Funding)
		entry := ArbAccountReport{ID: "account:" + a.Account, Account: a.Account, Venue: a.Venue, Currency: a.Currency,
			Cash: arbRounded(a.Cash), Reserved: arbRounded(a.Reserved), Realized: arbRounded(a.Realized), Fees: arbRounded(a.Fees),
			Funding: arbRounded(a.Funding), Positions: []ArbPositionReport{}, Risk: "normal"}
		for _, key := range slices.Sorted(maps.Keys(a.Positions)) {
			p := a.Positions[key]
			base := p.Quantity.Mul(p.Rule.Multiplier)
			r.Residual[p.Rule.Underlying] = r.Residual[p.Rule.Underlying].Add(base)
			entry.Positions = append(entry.Positions, ArbPositionReport{key, p.Rule.Underlying, arbRounded(p.Quantity), arbRounded(base)})
			if e.spec.Terminal == "official-settlement" {
				r.Status = "awaiting-settlement"
				e.breaches["MISSING_OFFICIAL_SETTLEMENT:"+key] = true
				r.Evidence.Unavailable = append(r.Evidence.Unavailable, "official settlement for "+key)
			}
			m, ok := e.valuation(key)
			if !ok {
				unmarked = append(unmarked, key)
				continue
			}
			pricePnL := m.Price.Sub(p.Entry).Mul(base)
			flow.Prices = flow.Prices.Add(pricePnL)
			positionValue := pricePnL
			if p.Rule.MarketType == "spot" {
				positionValue = m.Price.Mul(base)
			}
			flow.PositionDelta = flow.PositionDelta.Add(positionValue)
		}
		r.PnL.ByCurrency[a.Currency] = flow
		r.Accounts = append(r.Accounts, entry)
	}
	for i := range e.spec.Legs {
		o := e.orders[i]
		r.Legs = append(r.Legs, ArbLegReport{o.ID, o.Instrument, arbRounded(o.Quantity), arbRounded(o.Filled), arbRounded(o.remaining()), o.Status, arbRounded(o.Fees), append([]string{}, o.Reasons...), o.Late})
	}
	for _, fill := range e.fills {
		if fill.Liquidity == "taker" {
			currency := e.accounts[fill.Account].Currency
			flow := r.PnL.ByCurrency[currency]
			flow.Slippage = flow.Slippage.Add(fill.Slippage)
			r.PnL.ByCurrency[currency] = flow
		}
	}
	for u, state := range e.risk {
		r.Risk.ByUnderlying[u] = ExposureReport{arbRounded(state.Gross), arbRounded(state.Net), arbRounded(state.Potential), state.NakedMS}
		r.Risk.MaxExposure = decimal.Max(r.Risk.MaxExposure, arbRounded(state.Net))
		r.Risk.NakedMS = max(r.Risk.NakedMS, state.NakedMS)
	}
	r.Risk.Breaches = slices.Sorted(maps.Keys(e.breaches))
	r.Evidence.Provenance = slices.Sorted(maps.Keys(e.provenance))
	r.FundingEvents, r.Evidence.Funding = e.fundingEvidence(at, &r.Evidence)
	r.Evidence.State = evidenceState(e.spec.Evidence, r.Evidence.Funding, r.Status)
	if e.spec.Evidence.FX == "missing" {
		r.Evidence.Unavailable = append(r.Evidence.Unavailable, "FX rates")
	}
	if e.spec.Evidence.Depth == "missing" {
		r.Evidence.Unavailable = append(r.Evidence.Unavailable, "order-book depth")
	}
	if e.spec.Evidence.Instruments != "observed" {
		r.Evidence.Unavailable = append(r.Evidence.Unavailable, "confirmed instrument rules")
	}
	if !e.hasDepth {
		r.Evidence.Unavailable = append(r.Evidence.Unavailable, "recorded depth")
	}
	slices.Sort(r.Evidence.Unavailable)
	r.Evidence.Unavailable = slices.Compact(r.Evidence.Unavailable)
	if len(r.PnL.ByCurrency) == 1 {
		currency := e.spec.Capital[0].Currency
		flow := r.PnL.ByCurrency[currency]
		r.PnL.Currency = &currency
		r.PnL.Prices, r.PnL.Fees, r.PnL.Funding = flow.Prices, flow.Fees, flow.Funding
		r.PnL.CashDelta, r.PnL.PositionDelta = flow.CashDelta, flow.PositionDelta
		r.Costs.Slippage = flow.Slippage
	}
	switch {
	case len(unmarked) > 0:
		note := "Open positions lack observed marks or indices: " + strings.Join(unmarked, ", ")
		r.PnL.Note = &note
	case r.PnL.Currency == nil:
		note := "Multiple settlement currencies. See individual native-currency ledgers."
		r.PnL.Note = &note
	default:
		cashAndPosition := arbRounded(r.PnL.CashDelta.Add(r.PnL.PositionDelta))
		expected := arbRounded(r.PnL.Prices.Sub(r.PnL.Fees).Add(r.PnL.Funding))
		r.PnL.Net = &cashAndPosition
		r.PnL.Comparable = true
		r.PnL.Reconciled = expected.Equal(cashAndPosition)
		if !r.PnL.Reconciled {
			note := "Cash and position deltas disagree with price P&L and costs."
			r.PnL.Note = &note
		}
	}
	r.PnL.Prices = arbRounded(r.PnL.Prices)
	r.PnL.Fees = arbRounded(r.PnL.Fees)
	r.PnL.Funding = arbRounded(r.PnL.Funding)
	r.PnL.CashDelta = arbRounded(r.PnL.CashDelta)
	r.PnL.PositionDelta = arbRounded(r.PnL.PositionDelta)
	r.Costs.Fees = r.PnL.Fees
	r.Costs.Funding = r.PnL.Funding
	r.Costs.Slippage = arbRounded(r.Costs.Slippage)
	for key, flow := range r.PnL.ByCurrency {
		r.PnL.ByCurrency[key] = ArbCurrencyAmounts{arbRounded(flow.Prices), arbRounded(flow.Fees), arbRounded(flow.Funding),
			arbRounded(flow.CashDelta), arbRounded(flow.PositionDelta), arbRounded(flow.Slippage)}
	}
	if r.PnL.Currency == nil {
		r.Costs.Unavailable = true
	}
	for k, v := range r.Residual {
		r.Residual[k] = arbRounded(v)
	}
	for _, c := range e.spec.Conditions {
		r.Findings = append(r.Findings, e.evaluateFinding(c, r))
	}
	return r
}

func evidenceState(d ArbEvidence, funding, status string) string {
	states := []string{d.Instruments, funding, d.FX, d.Depth}
	if status == "awaiting-settlement" {
		states = append(states, "missing")
	}
	for _, state := range []string{"invalid", "missing", "assumed"} {
		if slices.Contains(states, state) {
			return state
		}
	}
	return "observed"
}

func (e *ArbEngine) fundingEvidence(at int64, out *ArbResultEvidence) (int, string) {
	count := 0
	invalid := false
	missing := []string{}
	for _, k := range slices.Sorted(maps.Keys(e.funding)) {
		j := e.funding[k]
		count += len(j.Settled)
		for _, p := range j.Problems {
			missing = append(missing, p.Detail)
			invalid = invalid || p.Invalid
		}
		if len(j.Positions) == 0 {
			continue
		}
		f := e.rules[k].Funding
		if f == nil || f.Settlements == nil {
			if len(j.Settled) == 0 {
				missing = append(missing, "funding settlements for "+k)
			}
			continue
		}
		for _, t := range f.Settlements {
			if _, problem := j.Problems[t]; t < e.spec.Sample.StartAt || t > at || j.Settled[t] || problem {
				continue
			}
			for _, history := range j.Positions {
				if !changeAt(history, t, false).IsZero() {
					missing = append(missing, fmt.Sprintf("funding settlement for %s:%d", k, t))
					break
				}
			}
		}
	}
	if len(missing) > 0 {
		out.Unavailable = append(out.Unavailable, "funding settlements")
		out.Unavailable = append(out.Unavailable, missing...)
	}
	switch {
	case invalid:
		return count, "invalid"
	case len(missing) > 0:
		return count, "missing"
	case count > 0:
		return count, "observed"
	default:
		return count, "not-applicable"
	}
}

func (e *ArbEngine) evaluateFinding(c ArbCondition, r ArbReport) ArbFinding {
	out := ArbFinding{Code: c.Code, State: "observed", Detail: "Condition not met."}
	switch c.Metric {
	case "netPnl":
		out.Observed = r.PnL.Net
	case "fundingPnl":
		if r.Evidence.Funding == "observed" && r.PnL.Currency != nil {
			out.Observed = &r.PnL.Funding
		}
	case "maxUnhedgedExposure":
		out.Observed = &r.Risk.MaxExposure
	case "nakedTimeMs":
		n := decimal.NewFromInt(r.Risk.NakedMS)
		out.Observed = &n
	case "costRatio":
		if r.PnL.Currency != nil {
			var capital decimal.Decimal
			for _, c := range e.spec.Capital {
				capital = capital.Add(c.Amount).Add(e.accounts[c.Account].OpeningInventoryValue)
			}
			cost := r.Costs.Fees.Add(r.Costs.Slippage).Add(r.Costs.Borrow)
			ratio := arbRounded(cost.DivRound(capital, 48))
			out.Observed = &ratio
		}
	}
	if out.Observed == nil {
		out.State, out.Detail = "missing", "The recorded evidence does not determine this metric."
		if c.Metric == "fundingPnl" && r.Evidence.Funding == "invalid" {
			out.State = "invalid"
		}
		return out
	}
	n := out.Observed.Cmp(c.Threshold)
	out.Triggered = c.Comparator == ">" && n > 0 || c.Comparator == ">=" && n >= 0 || c.Comparator == "<" && n < 0 || c.Comparator == "<=" && n <= 0
	if out.Triggered {
		out.Detail = "Falsification condition met."
	}
	return out
}

func (e *ArbEngine) FillsSince(start int) []ArbFill { return e.fills[start:] }

func (e *ArbEngine) CheckpointState() []byte {
	// JSON struct fields and map ordering are stable. The caller separately
	// binds the immutable input IDs and the append-only fill digest.
	state := struct {
		Orders               []*arbOrder
		Accounts             map[string]*arbAccount
		Books                map[string]arbBook
		Quotes               map[string]arbQuote
		Risk                 map[string]*arbRiskState
		Funding              map[string]*fundingJournal
		Marks, Indices       map[string]arbMark
		Pending              []pendingMarkout
		Markouts             []ArbMarkout
		Halted, Settled      map[string]bool
		Trades, Official     map[string]bool
		Breaches, Provenance map[string]bool
		UnwindStarted        bool
	}{e.orders, e.accounts, e.books, e.quotes, e.risk, e.funding, e.marks, e.indices, e.pending, e.markouts,
		e.halted, e.settled, e.trades, e.official, e.breaches, e.provenance, e.unwindStarted}
	raw, err := json.Marshal(state)
	if err != nil {
		panic(err)
	} // This state contains only concrete JSON values.
	return raw
}

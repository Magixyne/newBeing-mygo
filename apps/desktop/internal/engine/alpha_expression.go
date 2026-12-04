package engine

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"math/bits"
	"slices"
)

const (
	alphaMaxArgs    = 32
	alphaMaxWork    = 256_000_000
	alphaMaxLive    = 48_000_000 // In units of one float64 cell.
	alphaCancelMask = 4095
)

var alphaFactorOps = []string{"||", "&&", "==", "!=", "<=", ">=", "**", "|", "&", "<", ">", "+", "-", "*", "/", "%", "^"}

type alphaOpKind uint8

const (
	alphaPointOp alphaOpKind = iota
	alphaFieldOp
	alphaTimeOp
	alphaSectionOp
	alphaGroupOp
	alphaTradeOp
)

type alphaFunction struct {
	op       string
	kind     alphaOpKind
	min, max int
}

var alphaFunctions = map[string]alphaFunction{
	"abs":              {"abs", alphaPointOp, 1, 1},
	"log":              {"log", alphaPointOp, 1, 1},
	"sqrt":             {"sqrt", alphaPointOp, 1, 1},
	"exp":              {"exp", alphaPointOp, 1, 1},
	"sign":             {"sign", alphaPointOp, 1, 1},
	"inverse":          {"inverse", alphaPointOp, 1, 1},
	"floor":            {"floor", alphaPointOp, 1, 1},
	"ceil":             {"ceil", alphaPointOp, 1, 1},
	"round":            {"round", alphaPointOp, 1, 1},
	"reverse":          {"un-", alphaPointOp, 1, 1},
	"not":              {"un!", alphaPointOp, 1, 1},
	"is_nan":           {"is_nan", alphaPointOp, 1, 1},
	"add":              {"+", alphaPointOp, 2, alphaMaxArgs},
	"subtract":         {"-", alphaPointOp, 2, 2},
	"multiply":         {"*", alphaPointOp, 2, alphaMaxArgs},
	"divide":           {"/", alphaPointOp, 2, 2},
	"power":            {"^", alphaPointOp, 2, 2},
	"signed_power":     {"signed_power", alphaPointOp, 2, 2},
	"mod":              {"%", alphaPointOp, 2, 2},
	"min":              {"min", alphaPointOp, 2, alphaMaxArgs},
	"max":              {"max", alphaPointOp, 2, alphaMaxArgs},
	"and":              {"&&", alphaPointOp, 2, 2},
	"or":               {"||", alphaPointOp, 2, 2},
	"less":             {"<", alphaPointOp, 2, 2},
	"less_equal":       {"<=", alphaPointOp, 2, 2},
	"greater":          {">", alphaPointOp, 2, 2},
	"greater_equal":    {">=", alphaPointOp, 2, 2},
	"equal":            {"==", alphaPointOp, 2, 2},
	"not_equal":        {"!=", alphaPointOp, 2, 2},
	"if_else":          {"?", alphaPointOp, 3, 3},
	"ts_delay":         {"ts_delay", alphaTimeOp, 2, 2},
	"ts_delta":         {"ts_delta", alphaTimeOp, 2, 2},
	"ts_sum":           {"ts_sum", alphaTimeOp, 2, 2},
	"ts_mean":          {"ts_mean", alphaTimeOp, 2, 2},
	"ts_std_dev":       {"ts_std_dev", alphaTimeOp, 2, 2},
	"ts_std":           {"ts_std_dev", alphaTimeOp, 2, 2},
	"ts_min":           {"ts_min", alphaTimeOp, 2, 2},
	"ts_max":           {"ts_max", alphaTimeOp, 2, 2},
	"ts_rank":          {"ts_rank", alphaTimeOp, 2, 2},
	"ts_corr":          {"ts_corr", alphaTimeOp, 3, 3},
	"ts_covariance":    {"ts_covariance", alphaTimeOp, 3, 3},
	"ts_zscore":        {"ts_zscore", alphaTimeOp, 2, 2},
	"ts_decay_linear":  {"ts_decay_linear", alphaTimeOp, 2, 2},
	"trade_when":       {"trade_when", alphaTradeOp, 3, 3},
	"rank":             {"rank", alphaSectionOp, 1, 1},
	"zscore":           {"zscore", alphaSectionOp, 1, 1},
	"scale":            {"scale", alphaSectionOp, 1, 2},
	"group_rank":       {"rank", alphaGroupOp, 2, 2},
	"group_neutralize": {"neutralize", alphaGroupOp, 2, 2},
	"group_zscore":     {"zscore", alphaGroupOp, 2, 2},
	"group_mean":       {"mean", alphaGroupOp, 2, 3},
}

func (p *factorParser) alphaCall(at int, name string) (*factorNode, error) {
	fn, ok := alphaFunctions[name]
	if !ok {
		return nil, p.fail(at, "validation", "Unsupported AlphaLab function: "+name)
	}
	n := &factorNode{op: "call", name: name, at: at}
	if !p.take(")") {
		for {
			p.space()
			if len(n.args) == fn.max {
				return nil, p.fail(p.i, "validation", fmt.Sprintf("%s accepts at most %d arguments", name, fn.max))
			}
			arg, err := p.parseExpr(1)
			if err != nil {
				return nil, err
			}
			n.args = append(n.args, arg)
			if p.take(")") {
				break
			}
			if !p.take(",") {
				return nil, p.fail(p.i, "syntax", "Expected ',' or ')'")
			}
		}
	}
	if len(n.args) < fn.min {
		return nil, p.fail(at, "validation", fmt.Sprintf("%s requires at least %d arguments", name, fn.min))
	}
	return n, nil
}

type alphaValue struct {
	column []float64
	scalar float64
}

func (v alphaValue) at(i int) float64 {
	if v.column != nil {
		return v.column[i]
	}
	return v.scalar
}

type alphaStep struct {
	node   *factorNode
	group  *factorNode
	op     string
	kind   alphaOpKind
	args   []int
	uses   int
	window int
	value  float64
	folded bool
}

type alphaProgram struct {
	parser *factorParser
	steps  []alphaStep
	seen   map[*factorNode]int
	fields map[string]int
}

func evaluateAlphaExpression(ctx context.Context, expression string, in alphaInputs) ([]float64, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p := &factorParser{text: expression, defined: map[string]*factorNode{}, alpha: true}
	if len(expression) > 8192 {
		return nil, p.fail(8192, "validation", "Expression exceeds 8192 bytes")
	}
	if in.rows < 0 || in.cols < 0 || in.rows > maxAlphaCells || in.cols > maxAlphaCells || in.rows > 0 && in.cols > maxAlphaCells/in.rows {
		return nil, p.fail(0, "validation", "Invalid AlphaLab panel dimensions")
	}
	if in.allowed != nil && len(in.allowed) != in.rows*in.cols {
		return nil, p.fail(0, "validation", "Invalid AlphaLab universe mask")
	}
	root, err := p.parse()
	if err != nil {
		return nil, err
	}
	program := alphaProgram{parser: p, seen: make(map[*factorNode]int), fields: make(map[string]int)}
	result, err := program.compile(root, 0)
	if err != nil {
		return nil, err
	}
	return program.run(ctx, in, result)
}

func (p *alphaProgram) compile(n *factorNode, depth int) (int, error) {
	if i, ok := p.seen[n]; ok {
		return i, nil
	}
	if depth > 64 {
		return 0, p.parser.fail(n.at, "validation", "Expression nesting exceeds 64")
	}
	s := alphaStep{node: n, op: n.op}
	var args []*factorNode
	switch n.op {
	case "number":
		s.folded, s.value = true, n.number
	case "field":
		if i, ok := p.fields[n.name]; ok {
			return i, nil
		}
		s.kind = alphaFieldOp
	case "call":
		fn := alphaFunctions[n.name]
		s.op, s.kind, args = fn.op, fn.kind, n.args
		last := args[len(args)-1]
		switch s.kind {
		case alphaGroupOp:
			if last.op != "field" {
				return 0, p.parser.fail(last.at, "validation", "Expected a group column name")
			}
			s.group, args = last, args[:len(args)-1]
		case alphaTimeOp:
			window, err := p.compile(last, depth+1)
			if err != nil {
				return 0, err
			}
			v := p.steps[window].value
			if !p.steps[window].folded || !Finite(v) || v != math.Trunc(v) || v < 1 || v > 10000 {
				return 0, p.parser.fail(last.at, "validation", "Window must be a constant integer between 1 and 10000")
			}
			s.window, args = int(v), args[:len(args)-1]
		}
	default:
		children := [...]*factorNode{n.left, n.right, n.other}
		args = children[:1]
		if n.right != nil {
			args = children[:2]
		}
		if n.other != nil {
			args = children[:3]
		}
	}
	s.args = make([]int, len(args))
	constant := s.kind == alphaPointOp && len(args) > 0
	for j, arg := range args {
		i, err := p.compile(arg, depth+1)
		if err != nil {
			return 0, err
		}
		s.args[j] = i
		constant = constant && p.steps[i].folded
		if s.op == "scale" && j == 1 && (!p.steps[i].folded || !Finite(p.steps[i].value) || p.steps[i].value < 0) {
			return 0, p.parser.fail(arg.at, "validation", "Scale target must be a finite nonnegative constant")
		}
	}
	if constant {
		var values [alphaMaxArgs]alphaValue
		for j, i := range s.args {
			values[j].scalar = p.steps[i].value
		}
		s.folded, s.value = true, alphaFinite(alphaPoint(s.op, values[:len(s.args)], 0, false))
	} else {
		for _, i := range s.args {
			p.steps[i].uses++
		}
	}
	i := len(p.steps)
	p.steps = append(p.steps, s)
	p.seen[n] = i
	if s.kind == alphaFieldOp {
		p.fields[n.name] = i
	}
	return i, nil
}

func (p *alphaProgram) run(ctx context.Context, in alphaInputs, root int) ([]float64, error) {
	cells := in.rows * in.cols
	values := make([]alphaValue, len(p.steps))
	work := int64(alphaMaxWork)
	live := 0
	var operands [alphaMaxArgs]alphaValue
	for i, step := range p.steps {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if step.folded {
			values[i].scalar = step.value
			continue
		}
		if step.uses == 0 && i != root {
			continue
		}
		args := operands[:len(step.args)]
		for j, dep := range step.args {
			args[j] = values[dep]
		}
		cost := int64(cells) * int64(max(1, len(args)-1))
		reserve, reuse := cells, -1
		switch step.kind {
		case alphaPointOp:
			for j, dep := range step.args {
				if p.steps[dep].uses == 1 && args[j].column != nil {
					reserve, reuse = 0, dep
					break
				}
			}
		case alphaTimeOp:
			if step.op != "ts_delay" && step.op != "ts_delta" && !alphaScalarOperands(args) {
				samples := int64(max(0, in.rows-step.window+1)*in.cols) * int64(step.window)
				switch {
				case step.op == "ts_min" || step.op == "ts_max":
					samples = min(samples, 2*int64(cells))
				case step.op == "ts_rank" && useRankTree(in.rows, step.window):
					samples = int64(cells) * rankTreeWork(in.rows)
					reserve += 2*in.rows + 1
				}
				cost += samples
			}
		case alphaGroupOp, alphaSectionOp:
			// Sorting costs up to a logarithmic number of comparisons per asset.
			if (step.kind == alphaGroupOp || step.op == "rank") && !(step.op == "rank" && args[0].column == nil) {
				cost += int64(cells) * int64(bits.Len(uint(in.cols)))
				if cells > 0 {
					reserve += in.cols
				}
			}
			if step.kind == alphaGroupOp {
				reserve += 2 * cells
				cost += int64(cells)
			}
		}
		work -= cost
		if work < 0 || live+reserve > alphaMaxLive {
			return nil, p.parser.fail(step.node.at, "validation", "AlphaLab expression exceeds the computation or matrix budget")
		}
		var out []float64
		var err error
		if step.kind == alphaFieldOp {
			var ok bool
			if in.field != nil {
				out, ok = in.field(step.node.name)
			}
			if !ok {
				return nil, p.parser.fail(step.node.at, "validation", "Unknown numeric column: "+step.node.name)
			}
			if len(out) != cells {
				return nil, p.parser.fail(step.node.at, "validation", "Invalid numeric column shape: "+step.node.name)
			}
		} else {
			var labels []string
			if step.group != nil {
				var ok bool
				if in.group != nil {
					labels, ok = in.group(step.group.name)
				}
				if !ok {
					return nil, p.parser.fail(step.group.at, "validation", "Unknown group column: "+step.group.name)
				}
				if len(labels) != cells {
					return nil, p.parser.fail(step.group.at, "validation", "Invalid group column shape: "+step.group.name)
				}
			}
			if reuse >= 0 {
				out = values[reuse].column
			} else {
				out = make([]float64, cells)
			}
			switch step.kind {
			case alphaPointOp:
				err = alphaFill(ctx, out, func(j int) float64 { return alphaPoint(step.op, args, j, false) })
			case alphaTimeOp:
				err = alphaTime(ctx, in.cols, step.op, step.window, args, out)
			case alphaTradeOp:
				err = alphaFill(ctx, out, func(j int) float64 { return alphaTrade(in.cols, args, out, j) })
			case alphaSectionOp, alphaGroupOp:
				err = alphaSection(ctx, in.cols, in.allowed, labels, step.op, args, out)
			}
		}
		if err != nil {
			return nil, err
		}
		if reuse < 0 {
			live += cells
		}
		values[i].column = out
		// Release an operand as soon as its final consumer finishes.
		for j, dep := range step.args {
			p.steps[dep].uses--
			if p.steps[dep].uses == 0 && values[dep].column != nil {
				values[dep].column = nil
				if dep != reuse {
					live -= cells
				}
			}
			args[j] = alphaValue{}
		}
	}
	v := values[root]
	var err error
	if v.column == nil {
		v.column = make([]float64, cells)
		err = alphaFill(ctx, v.column, func(int) float64 { return v.scalar })
	} else if p.steps[root].kind == alphaFieldOp {
		err = alphaFill(ctx, v.column, func(i int) float64 { return v.column[i] })
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return v.column, nil
}

func alphaScalarOperands(args []alphaValue) bool {
	for _, arg := range args {
		if arg.column != nil {
			return false
		}
	}
	return true
}

func alphaFill(ctx context.Context, out []float64, eval func(int) float64) error {
	for i := range out {
		if i&alphaCancelMask == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		out[i] = alphaFinite(eval(i))
	}
	return ctx.Err()
}

func alphaFinite(v float64) float64 {
	if Finite(v) {
		return v
	}
	return math.NaN()
}

func alphaPoint(op string, args []alphaValue, i int, shortCircuit bool) float64 {
	a := args[0].at(i)
	if op == "is_nan" {
		return factorBoolean(!Finite(a))
	}
	if !Finite(a) {
		return math.NaN()
	}
	switch op {
	case "?":
		if a != 0 {
			return args[1].at(i)
		}
		return args[2].at(i)
	case "un+":
		return a
	case "un-":
		return -a
	case "un!":
		return factorBoolean(a == 0)
	case "abs":
		return math.Abs(a)
	case "log":
		return math.Log(a)
	case "sqrt":
		return math.Sqrt(a)
	case "exp":
		return math.Exp(a)
	case "sign":
		return factorBoolean(a > 0) - factorBoolean(a < 0)
	case "inverse":
		return 1 / a
	case "floor":
		return math.Floor(a)
	case "ceil":
		return math.Ceil(a)
	case "round":
		return math.Round(a)
	case "+", "*", "min", "max":
		for _, arg := range args[1:] {
			b := arg.at(i)
			if !Finite(b) {
				return math.NaN()
			}
			switch op {
			case "+":
				a += b
			case "*":
				a *= b
			case "min":
				a = min(a, b)
			case "max":
				a = max(a, b)
			}
		}
		return a
	}
	if shortCircuit {
		if op == "&&" && a == 0 {
			return 0
		}
		if op == "||" && a != 0 {
			return 1
		}
	}
	b := args[1].at(i)
	if !Finite(b) {
		return math.NaN()
	}
	switch op {
	case "&", "&&":
		return factorBoolean(a != 0 && b != 0)
	case "|", "||":
		return factorBoolean(a != 0 || b != 0)
	case "^", "**":
		return math.Pow(a, b)
	case "signed_power":
		return math.Copysign(math.Pow(math.Abs(a), b), a)
	case "%":
		return math.Mod(a, b)
	case "-":
		return a - b
	case "/":
		if b != 0 {
			return a / b
		}
	case "==":
		return factorBoolean(a == b)
	case "!=":
		return factorBoolean(a != b)
	case "<":
		return factorBoolean(a < b)
	case ">":
		return factorBoolean(a > b)
	case "<=":
		return factorBoolean(a <= b)
	case ">=":
		return factorBoolean(a >= b)
	}
	return math.NaN()
}

func alphaTrade(cols int, args []alphaValue, out []float64, i int) float64 {
	if v := args[2].at(i); Finite(v) && v > 0 {
		return math.NaN()
	}
	if v := args[0].at(i); Finite(v) && v > 0 {
		return args[1].at(i)
	}
	if i < cols {
		return math.NaN()
	}
	return out[i-cols]
}

func alphaTime(ctx context.Context, cols int, op string, window int, args []alphaValue, out []float64) error {
	if len(out) == 0 {
		return ctx.Err()
	}
	lag := window - 1
	if op == "ts_delay" || op == "ts_delta" {
		lag++
	}
	if lag >= len(out)/cols {
		return alphaFill(ctx, out, func(int) float64 { return math.NaN() })
	}
	first := lag * cols
	x := args[0]
	if (op == "ts_min" || op == "ts_max") && x.column != nil && window > 1 {
		return alphaExtrema(ctx, cols, window, op == "ts_max", x.column, out)
	}
	if op == "ts_rank" && x.column != nil && useRankTree(len(out)/cols, window) {
		return alphaRollingRank(ctx, cols, window, x.column, out)
	}
	if err := alphaFill(ctx, out[:first], func(int) float64 { return math.NaN() }); err != nil {
		return err
	}
	if op == "ts_min" || op == "ts_max" {
		return alphaFill(ctx, out[first:], x.at)
	}
	if alphaScalarOperands(args) {
		v := alphaTimeAt(cols, op, window, args, first)
		return alphaFill(ctx, out[first:], func(int) float64 { return v })
	}
	mask := alphaCancelMask >> bits.Len(uint(window-1))
	for i := first; i < len(out); i++ {
		if i&mask == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		out[i] = alphaFinite(alphaTimeAt(cols, op, window, args, i))
	}
	return ctx.Err()
}

// alphaExtrema keeps a monotone deque for one instrument. Each observation
// enters once and leaves once, by expiration or domination.
func alphaExtrema(ctx context.Context, cols, window int, maximum bool, column, out []float64) error {
	type candidate struct {
		index int
		order uint64
	}
	// Each column appends at most once per observation.
	queue := make([]candidate, len(column)/cols)
	var reverse uint64
	if maximum {
		reverse = ^uint64(0)
	}
	span := window * cols
	missing := math.NaN()
	visited := 0
	for col := range cols {
		head, tail := 0, 0
		ready := span - cols + col
		for i := col; i < len(column); i += cols {
			if visited&alphaCancelMask == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			visited++
			value := column[i]
			if !Finite(value) {
				head, tail = 0, 0
				ready = i + span
			} else {
				if head != tail && queue[head].index == i-span {
					head++
				}
				order := alphaExtremumOrder(value) ^ reverse
				for head != tail && queue[tail-1].order >= order {
					tail--
				}
				queue[tail] = candidate{i, order}
				tail++
			}
			if i >= ready {
				out[i] = column[queue[head].index]
			} else {
				out[i] = missing
			}
		}
	}
	return ctx.Err()
}

// Finite IEEE 754 values sort by their bits after inverting negative encodings
// and moving positive encodings above them. This orders -0 before +0.
func alphaExtremumOrder(v float64) uint64 {
	bits := math.Float64bits(v)
	mask := uint64(int64(bits)>>63) | (1 << 63)
	return bits ^ mask
}

func alphaTimeAt(cols int, op string, n int, args []alphaValue, i int) float64 {
	x := args[0]
	if op == "ts_delay" {
		return x.at(i - n*cols)
	}
	current := x.at(i)
	if op == "ts_delta" {
		return current - x.at(i-n*cols)
	}
	if !Finite(current) {
		return math.NaN()
	}
	if op == "ts_rank" {
		if x.column == nil {
			return alphaRankValue(0, n, n)
		}
		return alphaScanRank(x.column, cols, n, i)
	}
	var sum, squares, mean, yMean, ySquares, covariance float64
	start := i - (n-1)*cols
	for k, j := 1, start; k <= n; k, j = k+1, j+cols {
		v := x.at(j)
		if !Finite(v) {
			return math.NaN()
		}
		switch op {
		case "ts_sum", "ts_mean":
			sum += v
		case "ts_decay_linear":
			sum += float64(k) * v
		case "ts_std_dev", "ts_zscore", "ts_corr", "ts_covariance":
			delta := v - mean
			mean += delta / float64(k)
			squares += delta * (v - mean)
			if len(args) == 2 {
				y := args[1].at(j)
				if !Finite(y) {
					return math.NaN()
				}
				yDelta := y - yMean
				yMean += yDelta / float64(k)
				ySquares += yDelta * (y - yMean)
				covariance += delta * (y - yMean)
			}
		}
	}
	switch op {
	case "ts_sum":
		return sum
	case "ts_mean":
		return sum / float64(n)
	case "ts_decay_linear":
		return sum / (float64(n) * float64(n+1) / 2)
	case "ts_std_dev":
		return math.Sqrt(squares / float64(n))
	case "ts_zscore":
		return alphaStandardized(current, mean, squares, n)
	case "ts_covariance":
		return covariance / float64(n)
	case "ts_corr":
		if squares > 0 && ySquares > 0 {
			return min(1, max(-1, covariance/math.Sqrt(squares)/math.Sqrt(ySquares)))
		}
	}
	return math.NaN()
}

func alphaSection(ctx context.Context, cols int, allowed []bool, labels []string, op string, args []alphaValue, out []float64) error {
	if len(out) == 0 {
		return ctx.Err()
	}
	x := args[0]
	if op == "rank" && x.column == nil {
		return alphaFill(ctx, out, func(i int) float64 {
			if !Finite(x.scalar) || allowed != nil && !allowed[i] || labels != nil && labels[i] == "" {
				return math.NaN()
			}
			return 0.5
		})
	}
	ordered := labels != nil || op == "rank"
	var order []int
	if ordered {
		order = make([]int, 0, cols)
	}
	weight := alphaValue{scalar: 1}
	if len(args) == 2 {
		weight = args[1]
	}
	for start := 0; start < len(out); start += cols {
		if err := ctx.Err(); err != nil {
			return err
		}
		end := start + cols
		order = order[:0]
		var stats alphaSectionStats
		for i := start; i < end; i++ {
			if i&alphaCancelMask == 0 && ctx.Err() != nil {
				return ctx.Err()
			}
			v, w := x.at(i), weight.at(i)
			if allowed != nil && !allowed[i] || labels != nil && labels[i] == "" || !Finite(v) || !Finite(w) {
				out[i] = math.NaN()
				continue
			}
			if ordered {
				order = append(order, i)
			} else {
				stats.add(op, v, 1)
			}
		}
		if !ordered {
			for i := start; i < end; i++ {
				if i&alphaCancelMask == 0 && ctx.Err() != nil {
					return ctx.Err()
				}
				if !math.IsNaN(out[i]) {
					out[i] = stats.apply(op, x.at(i), weight.at(i))
				}
			}
			continue
		}
		var comparisons int
		var canceled error
		slices.SortFunc(order, func(a, b int) int {
			comparisons++
			if comparisons&alphaCancelMask == 0 {
				canceled = ctx.Err()
			}
			if canceled != nil {
				return 0
			}
			if labels != nil {
				if c := cmp.Compare(labels[a], labels[b]); c != 0 {
					return c
				}
			}
			if op == "rank" {
				return cmp.Compare(x.at(a), x.at(b))
			}
			return cmp.Compare(a, b)
		})
		if canceled != nil {
			return canceled
		}
		for first := 0; first < len(order); {
			last := len(order)
			if labels != nil {
				label := labels[order[first]]
				for last = first + 1; last < len(order) && labels[order[last]] == label; last++ {
					if last&alphaCancelMask == 0 && ctx.Err() != nil {
						return ctx.Err()
					}
				}
			}
			if err := alphaSectionGroup(ctx, op, x, weight, order[first:last], out); err != nil {
				return err
			}
			first = last
		}
	}
	return ctx.Err()
}

func alphaSectionGroup(ctx context.Context, op string, x, weight alphaValue, order []int, out []float64) error {
	if op == "rank" {
		for start := 0; start < len(order); {
			if start&alphaCancelMask == 0 && ctx.Err() != nil {
				return ctx.Err()
			}
			v := x.at(order[start])
			end := start + 1
			for end < len(order) && x.at(order[end]) == v {
				if end&alphaCancelMask == 0 && ctx.Err() != nil {
					return ctx.Err()
				}
				end++
			}
			rank := 0.5
			if len(order) > 1 {
				rank = float64(start+end-1) / (2 * float64(len(order)-1))
			}
			for j := start; j < end; j++ {
				if j&alphaCancelMask == 0 && ctx.Err() != nil {
					return ctx.Err()
				}
				out[order[j]] = rank
			}
			start = end
		}
		return nil
	}
	var stats alphaSectionStats
	for j, i := range order {
		if j&alphaCancelMask == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		stats.add(op, x.at(i), weight.at(i))
	}
	for j, i := range order {
		if j&alphaCancelMask == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		out[i] = stats.apply(op, x.at(i), 1)
	}
	return nil
}

type alphaSectionStats struct {
	count                    int
	mean, squares, sum, mass float64
}

func (s *alphaSectionStats) add(op string, v, weight float64) {
	s.count++
	switch op {
	case "scale":
		s.mass += math.Abs(v)
	case "mean":
		s.sum += v * weight
		s.mass += weight
	default:
		delta := v - s.mean
		s.mean += delta / float64(s.count)
		if op == "zscore" {
			s.squares += delta * (v - s.mean)
		}
	}
}

func (s alphaSectionStats) apply(op string, v, target float64) float64 {
	switch op {
	case "scale":
		if s.mass == 0 {
			return 0
		}
		return alphaFinite(v / s.mass * target)
	case "mean":
		return alphaFinite(s.sum / s.mass)
	case "neutralize":
		return alphaFinite(v - s.mean)
	case "zscore":
		return alphaFinite(alphaStandardized(v, s.mean, s.squares, s.count))
	}
	return math.NaN()
}

func alphaStandardized(v, mean, squares float64, n int) float64 {
	if squares == 0 {
		return 0
	}
	return (v - mean) / math.Sqrt(squares/float64(n))
}

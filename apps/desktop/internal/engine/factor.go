package engine

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

type FactorError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Offset  int    `json:"offset"`
	Line    int    `json:"line"`
	Column  int    `json:"column"`
}

func (e FactorError) Error() string {
	return fmt.Sprintf("%s (line %d, column %d)", e.Message, e.Line, e.Column)
}

type FactorResult struct {
	OK     bool          `json:"ok"`
	Values []*float64    `json:"values"`
	Errors []FactorError `json:"errors"`
}

type factorNode struct {
	op, name           string
	at                 int
	number             float64
	left, right, other *factorNode
	args               []*factorNode
}
type factorParser struct {
	text            string
	i, depth, nodes int
	defined         map[string]*factorNode
	alpha           bool
}

var factorNumber = regexp.MustCompile(`^(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?`)
var factorName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*`)
var factorOps = []string{"||", "&&", "==", "!=", "<=", ">=", "<", ">", "+", "-", "*", "/"}
var factorFields = []string{"open", "high", "low", "close", "volume"}
var factorCalls = []string{"ts_delay", "ts_delta", "ts_sum", "ts_mean", "ts_std_dev", "ts_min", "ts_max", "ts_rank"}

func (p *factorParser) space() {
	for p.i < len(p.text) && unicode.IsSpace(rune(p.text[p.i])) {
		p.i++
	}
}
func (p *factorParser) take(s string) bool {
	p.space()
	if !strings.HasPrefix(p.text[p.i:], s) {
		return false
	}
	p.i += len(s)
	return true
}
func (p *factorParser) word() string {
	p.space()
	s := factorName.FindString(p.text[p.i:])
	p.i += len(s)
	return s
}
func (p *factorParser) fail(at int, code, msg string) error {
	prefix := p.text[:at]
	return FactorError{code, msg, at, 1 + strings.Count(prefix, "\n"), at - strings.LastIndex(prefix, "\n")}
}

func (p *factorParser) parse() (*factorNode, error) {
	for {
		p.space()
		save := p.i
		word := p.word()
		p.space()
		if word == "" || strings.HasPrefix(p.text[p.i:], "==") || !p.take("=") {
			p.i = save
			break
		}
		if (!p.alpha && slices.Contains(factorFields, word)) || p.defined[word] != nil {
			if p.alpha {
				return nil, p.fail(save, "validation", "Duplicate variable: "+word)
			}
			return nil, p.fail(save, "validation", "Cannot assign a field or duplicate variable")
		}
		n, err := p.parseExpr(1)
		if err != nil {
			return nil, err
		}
		if !p.take(";") {
			return nil, p.fail(p.i, "syntax", "Expected ';' after assignment")
		}
		p.defined[word] = n
	}
	n, err := p.parseExpr(1)
	if err != nil {
		return nil, err
	}
	p.take(";")
	p.space()
	if p.i < len(p.text) {
		return nil, p.fail(p.i, "syntax", "Unexpected token")
	}
	return n, nil
}

func precedence(op string) int {
	switch op {
	case "||", "|":
		return 1
	case "&&", "&":
		return 2
	case "==", "!=", "<", ">", "<=", ">=":
		return 3
	case "+", "-":
		return 4
	case "*", "/", "%":
		return 5
	case "^", "**":
		return 6
	default:
		return 0
	}
}

func (p *factorParser) parseExpr(minimum int) (*factorNode, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > 64 {
		return nil, p.fail(p.i, "validation", "Expression nesting exceeds 64")
	}
	left, err := p.prefix()
	if err != nil {
		return nil, err
	}
	ops := factorOps
	if p.alpha {
		ops = alphaFactorOps
	}
	for {
		p.space()
		at := p.i
		if minimum == 1 && p.take("?") {
			branch, err := p.parseExpr(1)
			if err != nil {
				return nil, err
			}
			if !p.take(":") {
				return nil, p.fail(p.i, "syntax", "Expected ':'")
			}
			other, err := p.parseExpr(1)
			if err != nil {
				return nil, err
			}
			left = &factorNode{op: "?", at: at, left: left, right: branch, other: other}
			continue
		}
		i := slices.IndexFunc(ops, func(op string) bool { return strings.HasPrefix(p.text[p.i:], op) })
		if i < 0 || precedence(ops[i]) < minimum {
			break
		}
		op := ops[i]
		p.i += len(op)
		next := precedence(op) + 1
		if op == "^" || op == "**" {
			next--
		}
		right, err := p.parseExpr(next)
		if err != nil {
			return nil, err
		}
		left = &factorNode{op: op, at: at, left: left, right: right}
	}
	return left, nil
}

func (p *factorParser) prefix() (*factorNode, error) {
	p.space()
	at := p.i
	p.nodes++
	if p.nodes > 2048 {
		return nil, p.fail(at, "validation", "Expression exceeds the syntax budget")
	}
	for _, op := range []string{"+", "-", "!"} {
		if p.take(op) {
			n, err := p.parseExpr(6)
			if err != nil {
				return nil, err
			}
			return &factorNode{op: "un" + op, at: at, left: n}, nil
		}
	}
	if p.take("(") {
		n, err := p.parseExpr(1)
		if err != nil {
			return nil, err
		}
		if !p.take(")") {
			return nil, p.fail(p.i, "syntax", "Expected ')'")
		}
		return n, nil
	}
	if s := factorNumber.FindString(p.text[p.i:]); s != "" {
		p.i += len(s)
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || !Finite(v) {
			return nil, p.fail(at, "validation", "A finite number is required")
		}
		return &factorNode{op: "number", number: v, at: at}, nil
	}
	name := p.word()
	if name == "" {
		return nil, p.fail(at, "syntax", "Expected expression")
	}
	if p.take("(") {
		if p.alpha {
			return p.alphaCall(at, name)
		}
		if !slices.Contains(factorCalls, name) {
			return nil, p.fail(at, "validation", "Unsupported single-series function: "+name)
		}
		arg, err := p.parseExpr(1)
		if err != nil {
			return nil, err
		}
		if !p.take(",") {
			return nil, p.fail(p.i, "syntax", "Expected a window argument")
		}
		p.space()
		literal := p.i
		window := factorNumber.FindString(p.text[p.i:])
		n, e := strconv.ParseFloat(window, 64)
		if e != nil || n != math.Trunc(n) || n < 1 || n > 10000 {
			return nil, p.fail(literal, "validation", "Window must be an integer literal between 1 and 10000")
		}
		p.i += len(window)
		if !p.take(")") {
			return nil, p.fail(p.i, "syntax", "Expected ')' after window")
		}
		return &factorNode{op: "call", name: name, left: arg, number: n, at: at}, nil
	}
	if p.alpha {
		if n := p.defined[name]; n != nil {
			return n, nil
		}
		return &factorNode{op: "field", name: name, at: at}, nil
	}
	if slices.Contains(factorFields, name) {
		return &factorNode{op: "field", name: name, at: at}, nil
	}
	if n := p.defined[name]; n != nil {
		return n, nil
	}
	return nil, p.fail(at, "validation", "Unknown or forward variable: "+name)
}

func EvaluateFactor(expression string, bars []Candle) FactorResult {
	fail := func(err error) FactorResult {
		var e FactorError
		if !errors.As(err, &e) {
			e = FactorError{"validation", err.Error(), 0, 1, 1}
		}
		return FactorResult{Errors: []FactorError{e}}
	}
	if len(expression) > 8192 {
		return fail(errors.New("expression exceeds 8192 bytes"))
	}
	p := factorParser{text: expression, defined: map[string]*factorNode{}}
	root, err := p.parse()
	if err != nil {
		return fail(err)
	}
	memo := map[*factorNode][]float64{}
	budget := 10_000_000
	var evaluate func(*factorNode, int) ([]float64, error)
	evaluate = func(n *factorNode, depth int) ([]float64, error) {
		if values, ok := memo[n]; ok {
			return values, nil
		}
		if depth > 64 {
			return nil, p.fail(n.at, "validation", "Expression nesting exceeds 64")
		}
		nsteps := len(bars)
		if n.op == "call" && n.name != "ts_delay" && n.name != "ts_delta" {
			nsteps *= min(int(n.number), len(bars))
		}
		budget -= nsteps
		if budget < 0 {
			return nil, p.fail(n.at, "validation", "Factor exceeds the computation budget")
		}
		var l, r, o []float64
		for i, c := range []*factorNode{n.left, n.right, n.other} {
			if c == nil {
				continue
			}
			values, err := evaluate(c, depth+1)
			if err != nil {
				return nil, err
			}
			switch i {
			case 0:
				l = values
			case 1:
				r = values
			case 2:
				o = values
			}
		}
		out := make([]float64, len(bars))
		for i, bar := range bars {
			switch n.op {
			case "number":
				out[i] = n.number
			case "field":
				switch n.name {
				case "open":
					out[i] = bar.Open
				case "high":
					out[i] = bar.High
				case "low":
					out[i] = bar.Low
				case "close":
					out[i] = bar.Close
				case "volume":
					out[i] = bar.Volume
				}
			case "call":
				out[i] = factorWindow(n.name, l, i, int(n.number))
			case "?":
				out[i] = math.NaN()
				if Finite(l[i]) {
					out[i] = o[i]
					if l[i] != 0 {
						out[i] = r[i]
					}
				}
			case "un+":
				out[i] = l[i]
			case "un-":
				out[i] = -l[i]
			case "un!":
				out[i] = math.NaN()
				if Finite(l[i]) {
					out[i] = factorBoolean(l[i] == 0)
				}
			default:
				out[i] = factorBinary(n.op, l[i], r[i])
			}
		}
		memo[n] = out
		return out, nil
	}
	out, err := evaluate(root, 0)
	if err != nil {
		return fail(err)
	}
	values := make([]*float64, len(out))
	for i, v := range out {
		if Finite(v) {
			values[i] = &v
		}
	}
	return FactorResult{OK: true, Values: values, Errors: []FactorError{}}
}

func factorBoolean(v bool) float64 {
	if v {
		return 1
	}
	return 0
}
func factorBinary(op string, a, b float64) float64 {
	if !Finite(a) {
		return math.NaN()
	}
	if op == "&&" && a == 0 {
		return 0
	}
	if op == "||" && a != 0 {
		return 1
	}
	if !Finite(b) {
		return math.NaN()
	}
	switch op {
	case "+":
		return a + b
	case "-":
		return a - b
	case "*":
		return a * b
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
	case "&&", "||":
		return factorBoolean(b != 0)
	}
	return math.NaN()
}

func factorWindow(name string, series []float64, i, n int) float64 {
	if name == "ts_delay" || name == "ts_delta" {
		if i < n {
			return math.NaN()
		}
		if name == "ts_delay" {
			return series[i-n]
		}
		return series[i] - series[i-n]
	}
	if i+1 < n {
		return math.NaN()
	}
	values := series[i+1-n : i+1]
	sum, low, high := 0.0, math.Inf(1), math.Inf(-1)
	less, same := 0, 0
	for _, v := range values {
		if !Finite(v) {
			return math.NaN()
		}
		sum += v
		low, high = min(low, v), max(high, v)
		if v < series[i] {
			less++
		} else if v == series[i] {
			same++
		}
	}
	switch name {
	case "ts_sum":
		return sum
	case "ts_mean":
		return sum / float64(n)
	case "ts_min":
		return low
	case "ts_max":
		return high
	case "ts_rank":
		return (float64(less) + float64(same+1)/2) / float64(n)
	case "ts_std_dev":
		mean := sum / float64(n)
		variance := 0.0
		for _, v := range values {
			variance += (v - mean) * (v - mean)
		}
		return math.Sqrt(variance / float64(n))
	}
	return math.NaN()
}

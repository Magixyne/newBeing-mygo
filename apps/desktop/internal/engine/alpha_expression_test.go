package engine

import (
	"context"
	"errors"
	"math"
	"slices"
	"testing"
)

func TestAlphaExpressionCrossSections(t *testing.T) {
	missing := math.NaN()
	in := expressionTestPanel(2, 5, map[string][]float64{
		"x": {1, 1, 4, missing, 9, 7, 3, missing, 8, math.Inf(1)},
		"y": {2, 6, 12, 4, 8, 3, 1, missing, 7, 9},
	})
	in.allowed = []bool{true, true, true, true, false, false, true, true, true, true}
	in.group = func(name string) ([]string, bool) {
		if name != "sector" {
			return nil, false
		}
		return []string{"A", "A", "B", "B", "A", "A", "A", "B", "", "B"}, true
	}
	cases := map[string][]float64{
		"rank(x)":                     {0.25, 0.25, 1, missing, missing, missing, 0, missing, 1, missing},
		"rank(1)":                     {0.5, 0.5, 0.5, 0.5, missing, missing, 0.5, 0.5, 0.5, 0.5},
		"group_rank(x, sector)":       {0.5, 0.5, 0.5, missing, missing, missing, 0.5, missing, missing, missing},
		"group_rank(1, sector)":       {0.5, 0.5, 0.5, 0.5, missing, missing, 0.5, 0.5, missing, 0.5},
		"group_mean(y, x, sector)":    {4, 4, 12, missing, missing, missing, 1, missing, missing, missing},
		"group_neutralize(y, sector)": {-2, 2, 4, -4, missing, missing, 0, missing, missing, 0},
		"group_zscore(y, sector)":     {-1, 1, 1, -1, missing, missing, 0, missing, missing, 0},
		"scale(x, 2)":                 {1.0 / 3, 1.0 / 3, 4.0 / 3, missing, missing, missing, 6.0 / 11, missing, 16.0 / 11, missing},
	}
	for expression, want := range cases {
		checkAlphaExpression(t, in, expression, want)
	}
}

func TestAlphaExpressionTimeAxis(t *testing.T) {
	missing := math.NaN()
	in := expressionTestPanel(4, 2, map[string][]float64{
		"x":     {1, 10, 3, 20, 7, missing, 11, 40},
		"y":     {2, 30, 6, 20, 14, 10, 22, 0},
		"entry": {0, 1, 1, 0, 0, 1, 1, 0},
		"exit":  {0, 0, 0, 0, 0, 1, 1, 0},
	})
	cases := map[string][]float64{
		"n = 1 + 1; ts_mean(x, n);":  {missing, missing, 2, 15, 5, missing, 9, missing},
		"ts_delay(x, 1)":             {missing, missing, 1, 10, 3, 20, 7, missing},
		"ts_delta(x, 1)":             {missing, missing, 2, 10, 4, missing, 4, missing},
		"ts_std(x, 2)":               {missing, missing, 1, 5, 2, missing, 2, missing},
		"ts_corr(x, y, 2)":           {missing, missing, 1, -1, 1, missing, 1, missing},
		"ts_covariance(x, y, 2)":     {missing, missing, 2, -25, 8, missing, 8, missing},
		"ts_zscore(x, 2)":            {missing, missing, 1, 1, 1, missing, 1, missing},
		"ts_decay_linear(x, 2)":      {missing, missing, 7.0 / 3, 50.0 / 3, 17.0 / 3, missing, 29.0 / 3, missing},
		"trade_when(entry, x, exit)": {missing, 10, 3, 10, 3, missing, missing, missing},
	}
	for expression, want := range cases {
		checkAlphaExpression(t, in, expression, want)
	}
}

func TestAlphaExpressionStrictMissingAndLegacyFactor(t *testing.T) {
	missing := math.NaN()
	in := expressionTestPanel(1, 5, map[string][]float64{
		"x": {0, 2, missing, math.Inf(1), -1},
		"y": {missing, 4, 2, 8, missing},
	})
	cases := map[string][]float64{
		"x > 0 & y > 0":    {missing, 1, missing, missing, missing},
		"x < 0 | y < 0":    {missing, 0, missing, missing, missing},
		"if_else(x, y, 7)": {7, 4, missing, missing, missing},
		"x ? 1 : 2":        {2, 1, missing, missing, 1},
		"min(x, y, 1)":     {missing, 1, missing, missing, missing},
		"max(x, y)":        {missing, 4, missing, missing, missing},
		"multiply(x, 0)":   {0, 0, missing, missing, 0},
		"1.5e-1 + 2 ** 3":  {8.15, 8.15, 8.15, 8.15, 8.15},
		"-2^2^2":           {-16, -16, -16, -16, -16},
		"v = x + 1; v + v": {2, 6, missing, missing, 0},
		"x + x * y - x":    {missing, 8, missing, missing, missing},
	}
	for expression, want := range cases {
		checkAlphaExpression(t, in, expression, want)
	}
	legacy := EvaluateFactor("0 && (close / 0);", []Candle{{Close: 10}})
	if !legacy.OK || len(legacy.Values) != 1 || legacy.Values[0] == nil || *legacy.Values[0] != 0 {
		t.Fatalf("legacy short-circuit result = %+v", legacy)
	}
	if legacy = EvaluateFactor("close & 1", nil); legacy.OK {
		t.Fatal("legacy syntax accepted the AlphaLab '&' operator")
	}
}

func TestAlphaExpressionDiagnosticsAndCancellation(t *testing.T) {
	in := expressionTestPanel(1, 1, nil)
	cases := []struct {
		expression, code string
		line, column     int
	}{
		{"x = 2;\n min(x, missing)", "validation", 2, 9},
		{"ts_mean(x, 1.5)", "validation", 1, 12},
		{"group_rank(1, rank(2))", "validation", 1, 15},
		{"rank(1\n + )", "syntax", 2, 4},
	}
	for _, tc := range cases {
		_, err := evaluateAlphaExpression(context.Background(), tc.expression, in)
		var diagnostic FactorError
		if !errors.As(err, &diagnostic) || diagnostic.Code != tc.code || diagnostic.Line != tc.line || diagnostic.Column != tc.column {
			t.Errorf("%q: diagnostic = %v, want %s at %d:%d", tc.expression, err, tc.code, tc.line, tc.column)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	in.field = func(string) ([]float64, bool) {
		cancel()
		return []float64{1}, true
	}
	if out, err := evaluateAlphaExpression(ctx, "x + 1", in); out != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled expression = %v, %v", out, err)
	}
}

func expressionTestPanel(rows, cols int, columns map[string][]float64) alphaInputs {
	return alphaInputs{rows: rows, cols: cols, field: func(name string) ([]float64, bool) {
		values, ok := columns[name]
		return slices.Clone(values), ok
	}}
}

func checkAlphaExpression(t *testing.T, in alphaInputs, expression string, want []float64) {
	t.Helper()
	got, err := evaluateAlphaExpression(context.Background(), expression, in)
	if err != nil || len(got) != len(want) {
		t.Fatalf("%q: got %v, %v; want %v", expression, got, err, want)
	}
	for i, v := range want {
		if math.IsNaN(got[i]) != math.IsNaN(v) || math.Abs(got[i]-v) > 1e-12 {
			t.Errorf("%q at cell %d: got %v, want %v", expression, i, got[i], v)
		}
	}
}

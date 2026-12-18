package payment

import (
	"math"
	"testing"
)

func TestParseEasyPayMaxAmountAdjustment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		input string
		want  float64
		valid bool
	}{
		{"", 0, true}, {"0", 0, true}, {"0.00", 0, true},
		{"0.01", 0.01, true}, {" 0.03 ", 0.03, true}, {"0.99", 0.99, true},
		{"1", 0, false}, {"1.00", 0, false}, {"-0.01", 0, false},
		{"0.001", 0, false}, {"0.010", 0, false}, {"1e-2", 0, false},
		{"NaN", 0, false}, {"Inf", 0, false}, {"invalid", 0, false},
	} {
		t.Run(tc.input, func(t *testing.T) {
			got, err := ParseEasyPayMaxAmountAdjustment(map[string]string{"maxAmountAdjustment": tc.input})
			if (err == nil) != tc.valid || got != tc.want {
				t.Fatalf("ParseEasyPayMaxAmountAdjustment(%q) = %v, %v; want %v, valid=%t", tc.input, got, err, tc.want, tc.valid)
			}
		})
	}
	if value, err := ParseEasyPayMaxAmountAdjustment(nil); err != nil || value != 0 {
		t.Fatalf("nil config = %v, %v; want disabled", value, err)
	}
}

func TestAmountsWithinToleranceDecimalBoundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		amount, expected, tolerance float64
		want                        bool
	}{
		{10.01, 10, 0.01, true}, {20.01, 20, 0.01, true},
		{10.02, 10, 0.01, false}, {20.02, 20, 0.01, false},
		{9.99, 10, 0.01, true}, {19.99, 20, 0.01, true},
		{1.001, 1, 0.0005, false}, {1.0005, 1, 0.0005, true},
		{10, 10, 0, true}, {10.01, 10, -1, false},
		{math.NaN(), 10, 0.01, false}, {10, math.NaN(), 0.01, false},
		{math.Inf(1), 10, 0.01, false}, {10, math.Inf(-1), 0.01, false},
		{10, 10, math.NaN(), false}, {10, 10, math.Inf(1), false},
	} {
		if got := AmountsWithinTolerance(tc.amount, tc.expected, tc.tolerance); got != tc.want {
			t.Errorf("AmountsWithinTolerance(%v, %v, %v) = %t; want %t", tc.amount, tc.expected, tc.tolerance, got, tc.want)
		}
	}
}

package payment

import (
	"math"

	"github.com/shopspring/decimal"
)

// AmountsWithinTolerance compares decimal amounts without introducing a second
// rounding error by subtracting their float64 representations first.
func AmountsWithinTolerance(amount, expected, tolerance float64) bool {
	if math.IsNaN(amount) || math.IsInf(amount, 0) ||
		math.IsNaN(expected) || math.IsInf(expected, 0) ||
		math.IsNaN(tolerance) || math.IsInf(tolerance, 0) || tolerance < 0 {
		return false
	}
	return decimal.NewFromFloat(amount).Sub(decimal.NewFromFloat(expected)).Abs().
		LessThanOrEqual(decimal.NewFromFloat(tolerance))
}

func YuanToFen(yuanStr string) (int64, error) {
	return AmountToMinorUnit(yuanStr, DefaultPaymentCurrency)
}

func FenToYuan(fen int64) float64 {
	return MinorUnitToAmount(fen, DefaultPaymentCurrency)
}

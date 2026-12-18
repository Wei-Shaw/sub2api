package payment

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/shopspring/decimal"
)

var easyPayAmountAdjustmentPattern = regexp.MustCompile(`^[0-9]+(?:\.[0-9]{1,2})?$`)

// ParseEasyPayMaxAmountAdjustment reads an optional, explicitly enabled upward
// adjustment in CNY. Empty and zero keep the original amount validation policy.
func ParseEasyPayMaxAmountAdjustment(config map[string]string) (float64, error) {
	raw := strings.TrimSpace(config["maxAmountAdjustment"])
	if raw == "" {
		return 0, nil
	}
	if !easyPayAmountAdjustmentPattern.MatchString(raw) {
		return 0, fmt.Errorf("easypay maxAmountAdjustment must be between 0 and 0.99 CNY with at most two decimal places")
	}
	amount, err := decimal.NewFromString(raw)
	if err != nil || amount.IsNegative() || amount.GreaterThan(decimal.NewFromInt(99).Shift(-2)) {
		return 0, fmt.Errorf("easypay maxAmountAdjustment must be between 0 and 0.99 CNY with at most two decimal places")
	}
	return amount.InexactFloat64(), nil
}

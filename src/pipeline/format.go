package pipeline

import (
	"fmt"
	"math/big"
)

// toHuman renders a raw token amount (wei-like, scaled by decimals) as a
// fixed-point string for display.
func toHuman(amount *big.Int, decimals int) string {
	divisor := new(big.Float).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil))
	f := new(big.Float).SetInt(amount)
	result := new(big.Float).Quo(f, divisor)
	return fmt.Sprintf("%.4f", result)
}

// formatPrice renders a price, switching to scientific notation below 1e-6 so
// tiny launch prices stay readable.
func formatPrice(price *big.Float, baseSymbol string) string {
	threshold := big.NewFloat(0.000001)
	if price.Cmp(threshold) < 0 {
		f, _ := price.Float64()
		return fmt.Sprintf("%e %s", f, baseSymbol)
	}
	return fmt.Sprintf("%.10f %s", price, baseSymbol)
}

// normalizeReserve scales a raw reserve down by its decimals into a big.Float.
func normalizeReserve(reserve *big.Int, decimals int) *big.Float {
	divisor := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil)
	return new(big.Float).Quo(
		new(big.Float).SetInt(reserve),
		new(big.Float).SetFloat64(float64(divisor.Int64())),
	)
}

// calcLaunchPrice returns "1 target = N base" as a display string.
func calcLaunchPrice(reserveBase, reserveTarget *big.Int, baseDecimals, targetDecimals int, baseSymbol string) string {
	baseNorm := normalizeReserve(reserveBase, baseDecimals)
	targetNorm := normalizeReserve(reserveTarget, targetDecimals)

	if targetNorm.Sign() == 0 {
		return "N/A"
	}

	price := new(big.Float).Quo(baseNorm, targetNorm)
	return formatPrice(price, baseSymbol)
}

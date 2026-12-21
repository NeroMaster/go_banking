// Package currency converts transfer amounts between supported account currencies.
// Rates are expressed as integer millionths of a unit per 1 USD so conversion
// uses integer arithmetic and does not drift across a round trip.
package currency

import (
	"errors"
	"strings"

	"banktransfer/internal/model"
)

// ErrUnsupportedCurrency is returned when an account currency is not in the table.
var ErrUnsupportedCurrency = errors.New("unsupported currency")

const scale int64 = 1_000_000

// Table is an immutable set of FX rates quoted as units of each currency per 1 USD.
type Table struct {
	perUSD map[string]int64
}

// DefaultTable returns illustrative rates: 1 USD = 0.92 EUR = 0.79 GBP = 90 RUB.
func DefaultTable() *Table {
	return &Table{perUSD: map[string]int64{
		"USD": 1 * scale,
		"EUR": 920_000,
		"GBP": 790_000,
		"RUB": 90 * scale,
	}}
}

// Supported reports whether code is a known currency.
func (t *Table) Supported(code string) bool {
	_, ok := t.perUSD[strings.ToUpper(strings.TrimSpace(code))]
	return ok
}

// Convert converts amount from one currency to another.
// The returned rate is the multiplier applied to the source amount
// (1 when both currencies match).
func (t *Table) Convert(amount float64, from, to string) (converted float64, rate float64, err error) {
	from = strings.ToUpper(strings.TrimSpace(from))
	to = strings.ToUpper(strings.TrimSpace(to))
	fromN, okFrom := t.perUSD[from]
	toN, okTo := t.perUSD[to]
	if !okFrom || !okTo || fromN <= 0 || toN <= 0 {
		return 0, 0, ErrUnsupportedCurrency
	}
	cents := model.Cents(amount)
	if cents <= 0 {
		return 0, 0, model.ErrInvalidAmount
	}
	if from == to {
		return model.FromCents(cents), 1, nil
	}
	// Round half up: (cents * toN + fromN/2) / fromN.
	out := (cents*toN + fromN/2) / fromN
	if out <= 0 {
		return 0, 0, model.ErrInvalidAmount
	}
	rate = float64(toN) / float64(fromN)
	return model.FromCents(out), rate, nil
}

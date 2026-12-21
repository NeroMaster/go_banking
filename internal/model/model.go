// Package model holds the bank account and transfer types shared by the API,
// the service, and the database.
package model

import (
	"errors"
	"math"
	"time"
)

const (
	StatusPending   = "pending"
	StatusCompleted = "completed"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
)

var (
	ErrAccountNotFound       = errors.New("account not found")
	ErrTransactionNotFound   = errors.New("transaction not found")
	ErrInsufficientFunds     = errors.New("insufficient funds")
	ErrInvalidAmount         = errors.New("amount must be greater than zero")
	ErrSameAccount           = errors.New("cannot transfer to the same account")
	ErrAccountHolderRequired = errors.New("account holder is required")
	ErrInvalidAccountID      = errors.New("account id is required")
	ErrInvalidEmail          = errors.New("invalid email")
	ErrTransferTimeout       = errors.New("transfer timed out and was cancelled")
)

// BankAccount is a customer account stored by the service.
type BankAccount struct {
	ID            string  `json:"id"`
	AccountHolder string  `json:"accountHolder"`
	Balance       float64 `json:"balance"`
	Currency      string  `json:"currency"`
	Email         string  `json:"email,omitempty"`
}

// Transaction is a transfer between two accounts.
// Amount is debited in the sender currency. ConvertedAmount is credited
// in the receiver currency.
type Transaction struct {
	ID              string    `json:"transactionId"`
	FromAccount     string    `json:"fromAccount"`
	ToAccount       string    `json:"toAccount"`
	Amount          float64   `json:"amount"`
	ConvertedAmount float64   `json:"convertedAmount,omitempty"`
	Rate            float64   `json:"rate,omitempty"`
	Timestamp       time.Time `json:"timestamp"`
	Status          string    `json:"status"`
	Seq             int64     `json:"-"`
}

// Cents converts a money amount to minor units (2 decimal places).
func Cents(v float64) int64 {
	return int64(math.Round(v * 100))
}

// FromCents converts minor units back to a major-unit amount.
func FromCents(c int64) float64 {
	return float64(c) / 100
}

// ValidAmount reports whether v is a finite, positive sum of at most
// one trillion major units and at least one minor unit.
func ValidAmount(v float64) bool {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > 1_000_000_000_000 {
		return false
	}
	cents := math.Round(v * 100)
	if cents <= 0 {
		return false
	}
	// Reject sub-cent values instead of silently rounding them.
	return math.Abs(v*100-cents) < 1e-6
}

// Package store persists accounts and transactions.
// Memory is an in-process implementation. Postgres stores the same data in PostgreSQL.
// SettleTransfer locks both accounts and writes the money movement in one step,
// so a crash cannot leave the two balances half-updated.
package store

import (
	"context"
	"time"

	"banktransfer/internal/model"
)

// Store is the persistence port used by the transfer service.
type Store interface {
	CreateAccount(ctx context.Context, acc model.BankAccount) (model.BankAccount, error)
	GetAccount(ctx context.Context, id string) (model.BankAccount, error)
	Deposit(ctx context.Context, id string, amount float64) (model.BankAccount, error)
	InsertTransaction(ctx context.Context, tx model.Transaction) error
	GetTransaction(ctx context.Context, id string) (model.Transaction, error)
	// SettleTransfer records the transfer and moves the money in one step.
	// When the sender cannot pay, it stores a failed transaction and returns
	// ErrInsufficientFunds. Balances stay unchanged in that case.
	SettleTransfer(ctx context.Context, tx model.Transaction) (model.Transaction, error)
	ListTransactions(ctx context.Context, accountID string) ([]model.Transaction, error)
	// CancelExpired marks pending transactions older than cutoff as cancelled.
	CancelExpired(ctx context.Context, cutoff time.Time) ([]model.Transaction, error)
}

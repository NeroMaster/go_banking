package store

import (
	"context"
	"fmt"
	"math"
	"sort"
	"sync"
	"time"

	"banktransfer/internal/model"
)

// Memory keeps accounts and transactions in process memory.
// All mutations share one mutex, so concurrent transfers cannot overdraw an account.
type Memory struct {
	mu       sync.Mutex
	accounts map[string]model.BankAccount
	txns     map[string]model.Transaction
	seq      int64
}

func NewMemory() *Memory {
	return &Memory{
		accounts: make(map[string]model.BankAccount),
		txns:     make(map[string]model.Transaction),
	}
}

func (m *Memory) CreateAccount(ctx context.Context, acc model.BankAccount) (model.BankAccount, error) {
	if err := ctx.Err(); err != nil {
		return model.BankAccount{}, err
	}
	if acc.ID == "" || acc.AccountHolder == "" || acc.Currency == "" {
		return model.BankAccount{}, fmt.Errorf("incomplete account")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.accounts[acc.ID]; exists {
		return model.BankAccount{}, fmt.Errorf("account %s already exists", acc.ID)
	}
	acc.Balance = model.FromCents(model.Cents(acc.Balance))
	m.accounts[acc.ID] = acc
	return acc, nil
}

func (m *Memory) GetAccount(ctx context.Context, id string) (model.BankAccount, error) {
	if err := ctx.Err(); err != nil {
		return model.BankAccount{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	acc, ok := m.accounts[id]
	if !ok {
		return model.BankAccount{}, model.ErrAccountNotFound
	}
	return acc, nil
}

func (m *Memory) Deposit(ctx context.Context, id string, amount float64) (model.BankAccount, error) {
	if err := ctx.Err(); err != nil {
		return model.BankAccount{}, err
	}
	if !model.ValidAmount(amount) {
		return model.BankAccount{}, model.ErrInvalidAmount
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	acc, ok := m.accounts[id]
	if !ok {
		return model.BankAccount{}, model.ErrAccountNotFound
	}
	next := model.Cents(acc.Balance) + model.Cents(amount)
	acc.Balance = model.FromCents(next)
	m.accounts[id] = acc
	return acc, nil
}

func (m *Memory) InsertTransaction(ctx context.Context, tx model.Transaction) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.accounts[tx.FromAccount]; !ok {
		return model.ErrAccountNotFound
	}
	if _, ok := m.accounts[tx.ToAccount]; !ok {
		return model.ErrAccountNotFound
	}
	if _, exists := m.txns[tx.ID]; exists {
		return fmt.Errorf("transaction %s already exists", tx.ID)
	}
	m.seq++
	tx.Seq = m.seq
	m.txns[tx.ID] = tx
	return nil
}

func (m *Memory) GetTransaction(ctx context.Context, id string) (model.Transaction, error) {
	if err := ctx.Err(); err != nil {
		return model.Transaction{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, ok := m.txns[id]
	if !ok {
		return model.Transaction{}, model.ErrTransactionNotFound
	}
	return tx, nil
}

func (m *Memory) SettleTransfer(ctx context.Context, tx model.Transaction) (model.Transaction, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return model.Transaction{}, err
	}
	if _, exists := m.txns[tx.ID]; exists {
		return model.Transaction{}, fmt.Errorf("transaction %s already exists", tx.ID)
	}
	m.seq++
	tx.Seq = m.seq
	if tx.FromAccount == tx.ToAccount {
		return model.Transaction{}, model.ErrSameAccount
	}
	from, ok := m.accounts[tx.FromAccount]
	if !ok {
		return model.Transaction{}, model.ErrAccountNotFound
	}
	to, ok := m.accounts[tx.ToAccount]
	if !ok {
		return model.Transaction{}, model.ErrAccountNotFound
	}
	fromCents := model.Cents(from.Balance)
	amountCents := model.Cents(tx.Amount)
	if fromCents < amountCents {
		tx.Status = model.StatusFailed
		m.txns[tx.ID] = tx
		return tx, model.ErrInsufficientFunds
	}
	credit := model.Cents(tx.ConvertedAmount)
	toCents := model.Cents(to.Balance)
	if credit < 0 || toCents > math.MaxInt64-credit {
		return model.Transaction{}, fmt.Errorf("receiver balance overflow")
	}
	from.Balance = model.FromCents(fromCents - amountCents)
	to.Balance = model.FromCents(toCents + credit)
	m.accounts[from.ID] = from
	m.accounts[to.ID] = to
	tx.Status = model.StatusCompleted
	m.txns[tx.ID] = tx
	return tx, nil
}

func (m *Memory) ListTransactions(ctx context.Context, accountID string) ([]model.Transaction, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.accounts[accountID]; !ok {
		return nil, model.ErrAccountNotFound
	}
	out := make([]model.Transaction, 0)
	for _, tx := range m.txns {
		if tx.FromAccount == accountID || tx.ToAccount == accountID {
			out = append(out, tx)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Seq != out[j].Seq {
			return out[i].Seq < out[j].Seq
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *Memory) CancelExpired(ctx context.Context, cutoff time.Time) ([]model.Transaction, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]model.Transaction, 0)
	for id, tx := range m.txns {
		if tx.Status == model.StatusPending && tx.Timestamp.Before(cutoff) {
			tx.Status = model.StatusCancelled
			m.txns[id] = tx
			out = append(out, tx)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

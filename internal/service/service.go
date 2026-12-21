// Package service executes account and transfer use cases.
//
// Each transfer is processed in its own goroutine. Transfer waits for that
// goroutine on a result channel, bounded by a timeout. On timeout the pending
// row is cancelled and the balances stay as they were. A background sweeper
// cancels pending rows whose worker never finished.
package service

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"banktransfer/internal/currency"
	"banktransfer/internal/model"
	"banktransfer/internal/notify"
	"banktransfer/internal/store"
)

// Service is the application entry point used by the HTTP API.
type Service struct {
	store    store.Store
	rates    *currency.Table
	notifier notify.Notifier
	timeout  time.Duration
	now      func() time.Time

	mu   sync.Mutex
	last time.Time
}

// Option configures a Service.
type Option func(*Service)

// WithClock replaces the clock. Tests use it to expire pending transfers.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

func New(st store.Store, rates *currency.Table, n notify.Notifier, timeout time.Duration, opts ...Option) *Service {
	if rates == nil {
		rates = currency.DefaultTable()
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	s := &Service{
		store:    st,
		rates:    rates,
		notifier: n,
		timeout:  timeout,
		now:      time.Now,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// CreateAccount opens an account with a zero balance.
func (s *Service) CreateAccount(ctx context.Context, holder, cur, email string) (model.BankAccount, error) {
	holder = strings.TrimSpace(holder)
	if holder == "" {
		return model.BankAccount{}, model.ErrAccountHolderRequired
	}
	cur = strings.ToUpper(strings.TrimSpace(cur))
	if !s.rates.Supported(cur) {
		return model.BankAccount{}, currency.ErrUnsupportedCurrency
	}
	email = strings.TrimSpace(email)
	if !validEmail(email) {
		return model.BankAccount{}, model.ErrInvalidEmail
	}
	acc := model.BankAccount{
		ID:            newID(),
		AccountHolder: holder,
		Balance:       0,
		Currency:      cur,
		Email:         email,
	}
	return s.store.CreateAccount(ctx, acc)
}

// GetBalance returns the current balance of an account.
func (s *Service) GetBalance(ctx context.Context, id string) (float64, error) {
	acc, err := s.account(ctx, id)
	if err != nil {
		return 0, err
	}
	return acc.Balance, nil
}

// Deposit adds funds to an account. The public API needs it because new accounts start at zero.
func (s *Service) Deposit(ctx context.Context, id string, amount float64) (model.BankAccount, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return model.BankAccount{}, model.ErrInvalidAccountID
	}
	if !model.ValidAmount(amount) {
		return model.BankAccount{}, model.ErrInvalidAmount
	}
	return s.store.Deposit(ctx, id, amount)
}

// Transfer moves amount from one account to another.
// The amount is denominated in the sender's currency and converted when the
// receiver uses a different currency. The call blocks until the worker finishes
// or the timeout cancels the transfer.
func (s *Service) Transfer(ctx context.Context, from, to string, amount float64) (model.Transaction, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	type result struct {
		tx  model.Transaction
		err error
	}
	ch := make(chan result, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				ch <- result{err: fmt.Errorf("transfer panic: %v", rec)}
			}
		}()
		tx, err := s.process(ctx, from, to, amount)
		ch <- result{tx, err}
	}()

	select {
	case res := <-ch:
		return res.tx, res.err
	case <-ctx.Done():
		select {
		case res := <-ch:
			return res.tx, res.err
		case <-time.After(2 * time.Second):
			return model.Transaction{}, model.ErrTransferTimeout
		}
	}
}

// TransactionHistory returns every transfer that touched the account, oldest first.
func (s *Service) TransactionHistory(ctx context.Context, accountID string) ([]model.Transaction, error) {
	if _, err := s.account(ctx, accountID); err != nil {
		return nil, err
	}
	list, err := s.store.ListTransactions(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []model.Transaction{}
	}
	return list, nil
}

// CancelExpired cancels pending transfers that have been running longer than the timeout.
func (s *Service) CancelExpired(ctx context.Context) (int, error) {
	cutoff := s.now().UTC().Add(-s.timeout)
	cancelled, err := s.store.CancelExpired(ctx, cutoff)
	if err != nil {
		return 0, err
	}
	for _, tx := range cancelled {
		from, _ := s.store.GetAccount(ctx, tx.FromAccount)
		to, _ := s.store.GetAccount(ctx, tx.ToAccount)
		s.notify(tx, from, to, false)
	}
	return len(cancelled), nil
}

// RunSweeper calls CancelExpired on each tick until ctx is cancelled.
func (s *Service) RunSweeper(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n, err := s.CancelExpired(ctx)
			if err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("cancel expired transfers: %v", err)
				continue
			}
			if n > 0 {
				log.Printf("cancelled %d expired transfers", n)
			}
		}
	}
}

func (s *Service) process(ctx context.Context, from, to string, amount float64) (model.Transaction, error) {
	from = strings.TrimSpace(from)
	to = strings.TrimSpace(to)
	if err := validateTransfer(from, to, amount); err != nil {
		return model.Transaction{}, err
	}
	if err := ctx.Err(); err != nil {
		return model.Transaction{}, model.ErrTransferTimeout
	}

	fromAcc, err := s.store.GetAccount(ctx, from)
	if err != nil {
		return model.Transaction{}, asTimeout(err)
	}
	toAcc, err := s.store.GetAccount(ctx, to)
	if err != nil {
		return model.Transaction{}, asTimeout(err)
	}
	converted, rate, err := s.rates.Convert(amount, fromAcc.Currency, toAcc.Currency)
	if err != nil {
		return model.Transaction{}, err
	}

	pending := model.Transaction{
		ID:              newID(),
		FromAccount:     from,
		ToAccount:       to,
		Amount:          model.FromCents(model.Cents(amount)),
		ConvertedAmount: converted,
		Rate:            rate,
		Timestamp:       s.timestamp(),
		Status:          model.StatusPending,
	}
	if err := ctx.Err(); err != nil {
		return model.Transaction{}, model.ErrTransferTimeout
	}

	settled, err := s.store.SettleTransfer(ctx, pending)
	if err == nil {
		s.notify(settled, fromAcc, toAcc, true)
		return settled, nil
	}
	if errors.Is(err, model.ErrInsufficientFunds) {
		s.notify(settled, fromAcc, toAcc, false)
		return settled, err
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		pending.Status = model.StatusCancelled
		// The request context is already cancelled. Record the outcome on a fresh one.
		if insErr := s.store.InsertTransaction(context.Background(), pending); insErr != nil {
			return model.Transaction{}, insErr
		}
		s.notify(pending, fromAcc, toAcc, false)
		return pending, model.ErrTransferTimeout
	}
	return model.Transaction{}, asTimeout(err)
}

func (s *Service) notify(tx model.Transaction, from, to model.BankAccount, success bool) {
	if s.notifier == nil {
		return
	}
	body := fmt.Sprintf(
		"Transaction %s: %s (%s) -> %s (%s), debit %.2f %s, credit %.2f %s, status %s.",
		tx.ID,
		from.AccountHolder, tx.FromAccount,
		to.AccountHolder, tx.ToAccount,
		tx.Amount, from.Currency,
		tx.ConvertedAmount, to.Currency,
		tx.Status,
	)
	subject := "Transfer " + tx.Status
	seen := make(map[string]struct{}, 2)
	for _, acc := range []model.BankAccount{from, to} {
		if _, ok := seen[acc.ID]; ok {
			continue
		}
		seen[acc.ID] = struct{}{}
		if err := s.notifier.Notify(context.Background(), notify.Notification{
			Email:         acc.Email,
			AccountHolder: acc.AccountHolder,
			Subject:       subject,
			Body:          body,
			Success:       success,
		}); err != nil {
			log.Printf("notify %s: %v", acc.ID, err)
		}
	}
}

// timestamp returns a UTC time that moves forward even when the wall clock does not.
// History is ordered by this value, so two transfers in the same tick stay in call order.
func (s *Service) timestamp() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UTC()
	if !now.After(s.last) {
		now = s.last.Add(time.Nanosecond)
	}
	s.last = now
	return now
}

func (s *Service) account(ctx context.Context, id string) (model.BankAccount, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return model.BankAccount{}, model.ErrInvalidAccountID
	}
	return s.store.GetAccount(ctx, id)
}

func validateTransfer(from, to string, amount float64) error {
	if from == "" || to == "" {
		return model.ErrInvalidAccountID
	}
	if from == to {
		return model.ErrSameAccount
	}
	if !model.ValidAmount(amount) {
		return model.ErrInvalidAmount
	}
	return nil
}

func asTimeout(err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return model.ErrTransferTimeout
	}
	return err
}

func validEmail(email string) bool {
	if email == "" {
		return true
	}
	if strings.ContainsAny(email, " \t\r\n") {
		return false
	}
	at := strings.IndexByte(email, '@')
	return at > 0 && at < len(email)-1 && strings.Count(email, "@") == 1
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

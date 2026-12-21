package service

import (
	"context"
	"errors"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"banktransfer/internal/currency"
	"banktransfer/internal/model"
	"banktransfer/internal/notify"
	"banktransfer/internal/store"
)

type capture struct {
	mu    sync.Mutex
	items []notify.Notification
}

func (c *capture) Notify(ctx context.Context, n notify.Notification) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items = append(c.items, n)
	return nil
}

func (c *capture) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

func (c *capture) all() []notify.Notification {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]notify.Notification, len(c.items))
	copy(out, c.items)
	return out
}

func newSvc(n notify.Notifier) *Service {
	if n == nil {
		n = notify.Func(func(context.Context, notify.Notification) error { return nil })
	}
	return New(store.NewMemory(), currency.DefaultTable(), n, 5*time.Second)
}

func mustAccount(t *testing.T, svc *Service, holder, cur string, deposit float64) string {
	t.Helper()
	email := strings.ReplaceAll(holder, " ", ".") + "@example.com"
	acc, err := svc.CreateAccount(context.Background(), holder, cur, email)
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	if acc.Balance != 0 {
		t.Fatalf("opening balance = %v", acc.Balance)
	}
	if deposit > 0 {
		if _, err := svc.Deposit(context.Background(), acc.ID, deposit); err != nil {
			t.Fatalf("deposit: %v", err)
		}
	}
	return acc.ID
}

func TestCreateAccountAndBalance(t *testing.T) {
	svc := newSvc(nil)
	ctx := context.Background()
	acc, err := svc.CreateAccount(ctx, " John Doe ", "usd", "")
	if err != nil {
		t.Fatal(err)
	}
	if acc.AccountHolder != "John Doe" || acc.Currency != "USD" || acc.Balance != 0 || acc.ID == "" {
		t.Fatalf("account = %+v", acc)
	}
	bal, err := svc.GetBalance(ctx, acc.ID)
	if err != nil || bal != 0 {
		t.Fatalf("balance %v err %v", bal, err)
	}
	if _, err := svc.Deposit(ctx, acc.ID, 500); err != nil {
		t.Fatal(err)
	}
	bal, err = svc.GetBalance(ctx, acc.ID)
	if err != nil || bal != 500 {
		t.Fatalf("balance %v err %v", bal, err)
	}
	if _, err := svc.GetBalance(ctx, "missing"); !errors.Is(err, model.ErrAccountNotFound) {
		t.Fatalf("missing balance err = %v", err)
	}
}

func TestCreateAccountValidation(t *testing.T) {
	svc := newSvc(nil)
	ctx := context.Background()
	if _, err := svc.CreateAccount(ctx, " ", "USD", ""); !errors.Is(err, model.ErrAccountHolderRequired) {
		t.Fatalf("holder err = %v", err)
	}
	if _, err := svc.CreateAccount(ctx, "Ann", "JPY", ""); !errors.Is(err, currency.ErrUnsupportedCurrency) {
		t.Fatalf("currency err = %v", err)
	}
	if _, err := svc.CreateAccount(ctx, "Ann", "USD", "not-an-email"); !errors.Is(err, model.ErrInvalidEmail) {
		t.Fatalf("email err = %v", err)
	}
}

func TestTransferAndHistory(t *testing.T) {
	notes := &capture{}
	svc := newSvc(notes)
	ctx := context.Background()
	from := mustAccount(t, svc, "John Doe", "USD", 500)
	to := mustAccount(t, svc, "Jane Roe", "USD", 0)

	tx, err := svc.Transfer(ctx, from, to, 100)
	if err != nil {
		t.Fatal(err)
	}
	if tx.Status != model.StatusCompleted || tx.ID == "" || tx.Amount != 100 {
		t.Fatalf("tx = %+v", tx)
	}
	fromBal, _ := svc.GetBalance(ctx, from)
	toBal, _ := svc.GetBalance(ctx, to)
	if fromBal != 400 || toBal != 100 {
		t.Fatalf("balances from=%v to=%v", fromBal, toBal)
	}

	second, err := svc.Transfer(ctx, from, to, 50)
	if err != nil {
		t.Fatal(err)
	}
	history, err := svc.TransactionHistory(ctx, from)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 || history[0].ID != tx.ID || history[1].ID != second.ID {
		t.Fatalf("history = %+v", history)
	}
	if history[0].FromAccount != from || history[0].ToAccount != to || history[0].Timestamp.IsZero() {
		t.Fatalf("history item = %+v", history[0])
	}
	incoming, err := svc.TransactionHistory(ctx, to)
	if err != nil || len(incoming) != 2 {
		t.Fatalf("incoming %v err %v", incoming, err)
	}
	if notes.len() != 4 { // two parties, two transfers
		t.Fatalf("notifications = %d", notes.len())
	}
	for _, n := range notes.all() {
		if !n.Success || !strings.Contains(n.Body, "status completed") {
			t.Fatalf("notification = %+v", n)
		}
	}
}

func TestTransferInsufficientFunds(t *testing.T) {
	notes := &capture{}
	svc := newSvc(notes)
	ctx := context.Background()
	from := mustAccount(t, svc, "John Doe", "USD", 40)
	to := mustAccount(t, svc, "Jane Roe", "USD", 10)

	tx, err := svc.Transfer(ctx, from, to, 100)
	if !errors.Is(err, model.ErrInsufficientFunds) {
		t.Fatalf("err = %v", err)
	}
	if tx.Status != model.StatusFailed {
		t.Fatalf("status = %s", tx.Status)
	}
	fromBal, _ := svc.GetBalance(ctx, from)
	toBal, _ := svc.GetBalance(ctx, to)
	if fromBal != 40 || toBal != 10 {
		t.Fatalf("balances changed from=%v to=%v", fromBal, toBal)
	}
	history, err := svc.TransactionHistory(ctx, from)
	if err != nil || len(history) != 1 || history[0].Status != model.StatusFailed {
		t.Fatalf("history %+v err %v", history, err)
	}
	if notes.len() != 2 {
		t.Fatalf("notifications = %d", notes.len())
	}
	for _, n := range notes.all() {
		if n.Success {
			t.Fatal("failure was reported as success")
		}
	}

	if _, err := svc.Transfer(ctx, from, "missing", 1); !errors.Is(err, model.ErrAccountNotFound) {
		t.Fatalf("missing err = %v", err)
	}
	if _, err := svc.Transfer(ctx, from, from, 1); !errors.Is(err, model.ErrSameAccount) {
		t.Fatalf("same account err = %v", err)
	}
	if _, err := svc.Transfer(ctx, from, to, 0); !errors.Is(err, model.ErrInvalidAmount) {
		t.Fatalf("amount err = %v", err)
	}
}

func TestCurrencyConversionRoundTrip(t *testing.T) {
	svc := newSvc(nil)
	ctx := context.Background()
	usd := mustAccount(t, svc, "Ann", "USD", 100)
	eur := mustAccount(t, svc, "Bob", "EUR", 0)

	tx, err := svc.Transfer(ctx, usd, eur, 100)
	if err != nil {
		t.Fatal(err)
	}
	if tx.ConvertedAmount != 92 || tx.Status != model.StatusCompleted {
		t.Fatalf("tx = %+v", tx)
	}
	usdBal, _ := svc.GetBalance(ctx, usd)
	eurBal, _ := svc.GetBalance(ctx, eur)
	if usdBal != 0 || eurBal != 92 {
		t.Fatalf("after convert usd=%v eur=%v", usdBal, eurBal)
	}

	back, err := svc.Transfer(ctx, eur, usd, 92)
	if err != nil {
		t.Fatal(err)
	}
	if back.ConvertedAmount != 100 {
		t.Fatalf("reverse converted = %v", back.ConvertedAmount)
	}
	usdBal, _ = svc.GetBalance(ctx, usd)
	eurBal, _ = svc.GetBalance(ctx, eur)
	if usdBal != 100 || eurBal != 0 {
		t.Fatalf("after round trip usd=%v eur=%v", usdBal, eurBal)
	}
}

func TestConcurrentTransfersConserveMoney(t *testing.T) {
	svc := newSvc(nil)
	ctx := context.Background()
	a := mustAccount(t, svc, "Ann", "USD", 500)
	b := mustAccount(t, svc, "Bob", "USD", 500)

	const n = 80
	var wg sync.WaitGroup
	wg.Add(n * 2)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			_, _ = svc.Transfer(ctx, a, b, 10)
		}()
		go func() {
			defer wg.Done()
			_, _ = svc.Transfer(ctx, b, a, 10)
		}()
	}
	wg.Wait()

	balA, errA := svc.GetBalance(ctx, a)
	balB, errB := svc.GetBalance(ctx, b)
	if errA != nil || errB != nil {
		t.Fatalf("balance errors %v %v", errA, errB)
	}
	if balA < 0 || balB < 0 {
		t.Fatalf("negative balance %v %v", balA, balB)
	}
	if model.Cents(balA)+model.Cents(balB) != 100_000 {
		t.Fatalf("money not conserved: %v + %v", balA, balB)
	}
}

func TestConcurrentTransfersCannotOverdraft(t *testing.T) {
	svc := newSvc(nil)
	ctx := context.Background()
	from := mustAccount(t, svc, "Ann", "USD", 100)
	to := mustAccount(t, svc, "Bob", "USD", 0)

	const n = 20
	var wg sync.WaitGroup
	var mu sync.Mutex
	okN, failN := 0, 0
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			_, err := svc.Transfer(ctx, from, to, 100)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				okN++
			case errors.Is(err, model.ErrInsufficientFunds):
				failN++
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
	if okN != 1 || failN != n-1 {
		t.Fatalf("completed=%d failed=%d", okN, failN)
	}
	fromBal, _ := svc.GetBalance(ctx, from)
	toBal, _ := svc.GetBalance(ctx, to)
	if fromBal != 0 || toBal != 100 {
		t.Fatalf("balances from=%v to=%v", fromBal, toBal)
	}
}

type blockingStore struct {
	*store.Memory
	enter   chan uint64
	release chan struct{}
}

func (b *blockingStore) SettleTransfer(ctx context.Context, tx model.Transaction) (model.Transaction, error) {
	if b.enter != nil {
		b.enter <- goid()
	}
	select {
	case <-b.release:
		return b.Memory.SettleTransfer(ctx, tx)
	case <-ctx.Done():
		return model.Transaction{}, ctx.Err()
	}
}

func TestTransferRunsInAnotherGoroutine(t *testing.T) {
	mem := store.NewMemory()
	blocked := &blockingStore{
		Memory:  mem,
		enter:   make(chan uint64, 1),
		release: make(chan struct{}),
	}
	svc := New(blocked, currency.DefaultTable(), nil, 5*time.Second)
	ctx := context.Background()
	from := mustAccount(t, svc, "Ann", "USD", 100)
	to := mustAccount(t, svc, "Bob", "USD", 0)

	callerCh := make(chan uint64, 1)
	errCh := make(chan error, 1)
	go func() {
		callerCh <- goid()
		_, err := svc.Transfer(ctx, from, to, 10)
		errCh <- err
	}()

	caller := <-callerCh
	worker := <-blocked.enter
	if caller == worker {
		t.Fatal("transfer was processed on the caller goroutine")
	}
	close(blocked.release)
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
	fromBal, _ := svc.GetBalance(ctx, from)
	if fromBal != 90 {
		t.Fatalf("balance = %v", fromBal)
	}
}

func TestTransferTimeoutCancelsPending(t *testing.T) {
	mem := store.NewMemory()
	blocked := &blockingStore{Memory: mem, release: make(chan struct{})}
	svc := New(blocked, currency.DefaultTable(), nil, 200*time.Millisecond)
	ctx := context.Background()
	from := mustAccount(t, svc, "Ann", "USD", 100)
	to := mustAccount(t, svc, "Bob", "USD", 0)

	tx, err := svc.Transfer(ctx, from, to, 25)
	if !errors.Is(err, model.ErrTransferTimeout) {
		t.Fatalf("err = %v", err)
	}
	if tx.Status != model.StatusCancelled || tx.ID == "" {
		t.Fatalf("tx = %+v", tx)
	}
	fromBal, _ := svc.GetBalance(ctx, from)
	toBal, _ := svc.GetBalance(ctx, to)
	if fromBal != 100 || toBal != 0 {
		t.Fatalf("balances changed from=%v to=%v", fromBal, toBal)
	}
	history, err := svc.TransactionHistory(ctx, from)
	if err != nil || len(history) != 1 || history[0].Status != model.StatusCancelled {
		t.Fatalf("history %+v err %v", history, err)
	}
}

func TestCancelExpired(t *testing.T) {
	mem := store.NewMemory()
	notes := &capture{}
	start := time.Date(2025, 3, 1, 12, 0, 0, 0, time.UTC)
	now := start
	svc := New(mem, currency.DefaultTable(), notes, 5*time.Second, WithClock(func() time.Time { return now }))
	ctx := context.Background()
	from := mustAccount(t, svc, "Ann", "USD", 80)
	to := mustAccount(t, svc, "Bob", "EUR", 0)

	pending := model.Transaction{
		ID:              "stale",
		FromAccount:     from,
		ToAccount:       to,
		Amount:          10,
		ConvertedAmount: 9.2,
		Rate:            0.92,
		Timestamp:       start,
		Status:          model.StatusPending,
	}
	if err := mem.InsertTransaction(ctx, pending); err != nil {
		t.Fatal(err)
	}
	if n, err := svc.CancelExpired(ctx); err != nil || n != 0 {
		t.Fatalf("early cancel n=%d err=%v", n, err)
	}

	now = start.Add(6 * time.Second)
	n, err := svc.CancelExpired(ctx)
	if err != nil || n != 1 {
		t.Fatalf("cancel n=%d err=%v", n, err)
	}
	history, err := svc.TransactionHistory(ctx, from)
	if err != nil || len(history) != 1 || history[0].Status != model.StatusCancelled {
		t.Fatalf("history %+v err %v", history, err)
	}
	fromBal, _ := svc.GetBalance(ctx, from)
	if fromBal != 80 {
		t.Fatalf("balance = %v", fromBal)
	}
	if notes.len() != 2 {
		t.Fatalf("notifications = %d", notes.len())
	}
}

func goid() uint64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	line := strings.TrimPrefix(string(buf[:n]), "goroutine ")
	i := strings.IndexByte(line, ' ')
	if i < 0 {
		panic("cannot parse goroutine id")
	}
	id, err := strconv.ParseUint(line[:i], 10, 64)
	if err != nil {
		panic(err)
	}
	return id
}

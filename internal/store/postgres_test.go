package store_test

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"banktransfer/internal/currency"
	"banktransfer/internal/model"
	"banktransfer/internal/service"
	"banktransfer/internal/store"
)

func openPostgres(t *testing.T) *store.Postgres {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := store.OpenPostgres(ctx, dsn)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Reset(context.Background()); err != nil {
		t.Fatalf("reset: %v", err)
	}
	return db
}

func TestPostgresAccountsTransactionsAndHistory(t *testing.T) {
	db := openPostgres(t)
	ctx := context.Background()
	svc := service.New(db, currency.DefaultTable(), nil, 5*time.Second)

	fromAcc, err := svc.CreateAccount(ctx, "John Doe", "USD", "john@example.com")
	if err != nil {
		t.Fatal(err)
	}
	toAcc, err := svc.CreateAccount(ctx, "Jane Roe", "EUR", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Deposit(ctx, fromAcc.ID, 500); err != nil {
		t.Fatal(err)
	}
	bal, err := svc.GetBalance(ctx, fromAcc.ID)
	if err != nil || bal != 500 {
		t.Fatalf("balance %v err %v", bal, err)
	}

	tx, err := svc.Transfer(ctx, fromAcc.ID, toAcc.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	if tx.Status != model.StatusCompleted || tx.ConvertedAmount != 92 {
		t.Fatalf("tx = %+v", tx)
	}
	stored, err := db.GetTransaction(ctx, tx.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != model.StatusCompleted || stored.FromAccount != fromAcc.ID || stored.Amount != 100 {
		t.Fatalf("stored = %+v", stored)
	}

	fromBal, _ := svc.GetBalance(ctx, fromAcc.ID)
	toBal, _ := svc.GetBalance(ctx, toAcc.ID)
	if fromBal != 400 || toBal != 92 {
		t.Fatalf("balances from=%v to=%v", fromBal, toBal)
	}

	failed, err := svc.Transfer(ctx, fromAcc.ID, toAcc.ID, 10_000)
	if !errors.Is(err, model.ErrInsufficientFunds) || failed.Status != model.StatusFailed {
		t.Fatalf("failed tx %+v err %v", failed, err)
	}
	fromBal, _ = svc.GetBalance(ctx, fromAcc.ID)
	if fromBal != 400 {
		t.Fatalf("balance changed on failure: %v", fromBal)
	}

	history, err := svc.TransactionHistory(ctx, fromAcc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 || history[0].Status != model.StatusCompleted || history[1].Status != model.StatusFailed {
		t.Fatalf("history = %+v", history)
	}

	pending := model.Transaction{
		ID:              "stale-pg",
		FromAccount:     fromAcc.ID,
		ToAccount:       toAcc.ID,
		Amount:          1,
		ConvertedAmount: 0.92,
		Rate:            0.92,
		Timestamp:       time.Now().UTC().Add(-time.Hour).Truncate(time.Second),
		Status:          model.StatusPending,
	}
	if err := db.InsertTransaction(ctx, pending); err != nil {
		t.Fatal(err)
	}
	cancelled, err := db.CancelExpired(ctx, time.Now().UTC().Add(-30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(cancelled) != 1 || cancelled[0].ID != pending.ID || cancelled[0].Status != model.StatusCancelled {
		t.Fatalf("cancelled = %+v", cancelled)
	}
}

func TestPostgresConcurrentTransfers(t *testing.T) {
	db := openPostgres(t)
	ctx := context.Background()
	svc := service.New(db, currency.DefaultTable(), nil, 5*time.Second)

	fromAcc, err := svc.CreateAccount(ctx, "Ann", "USD", "")
	if err != nil {
		t.Fatal(err)
	}
	toAcc, err := svc.CreateAccount(ctx, "Bob", "USD", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Deposit(ctx, fromAcc.ID, 100); err != nil {
		t.Fatal(err)
	}

	const n = 15
	var wg sync.WaitGroup
	var mu sync.Mutex
	okN := 0
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			_, err := svc.Transfer(ctx, fromAcc.ID, toAcc.ID, 100)
			if err == nil {
				mu.Lock()
				okN++
				mu.Unlock()
			} else if !errors.Is(err, model.ErrInsufficientFunds) {
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
	if okN != 1 {
		t.Fatalf("completed = %d", okN)
	}
	fromBal, _ := svc.GetBalance(ctx, fromAcc.ID)
	toBal, _ := svc.GetBalance(ctx, toAcc.ID)
	if fromBal != 0 || toBal != 100 {
		t.Fatalf("balances from=%v to=%v", fromBal, toBal)
	}
}

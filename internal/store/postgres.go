package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"

	"banktransfer/internal/model"
)

//go:embed schema.sql
var schemaSQL string

// Postgres stores accounts and transactions in PostgreSQL.
type Postgres struct {
	db *sql.DB
}

// OpenPostgres opens a pool, checks the connection, and creates tables when they are missing.
func OpenPostgres(ctx context.Context, dsn string) (*Postgres, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(30 * time.Minute)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	if err := execSchema(ctx, db, schemaSQL); err != nil {
		db.Close()
		return nil, err
	}
	if err := ensureSequence(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return &Postgres{db: db}, nil
}

func (p *Postgres) Close() error {
	return p.db.Close()
}

// Reset removes every account and transaction. Tests use it to start from an empty database.
func (p *Postgres) Reset(ctx context.Context) error {
	_, err := p.db.ExecContext(ctx, `TRUNCATE TABLE transactions, bank_accounts RESTART IDENTITY CASCADE`)
	return err
}

func execSchema(ctx context.Context, db *sql.DB, script string) error {
	for _, part := range strings.Split(script, ";") {
		stmt := strings.TrimSpace(part)
		if stmt == "" {
			continue
		}
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("apply schema: %w", err)
		}
	}
	return nil
}

func ensureSequence(ctx context.Context, db *sql.DB) error {
	statements := []string{
		`CREATE SEQUENCE IF NOT EXISTS transactions_seq`,
		`ALTER TABLE transactions ADD COLUMN IF NOT EXISTS seq BIGINT`,
		`UPDATE transactions SET seq = nextval('transactions_seq') WHERE seq IS NULL`,
		`ALTER TABLE transactions ALTER COLUMN seq SET NOT NULL`,
		`ALTER TABLE transactions ALTER COLUMN seq SET DEFAULT nextval('transactions_seq')`,
	}
	for _, stmt := range statements {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("transaction sequence: %w", err)
		}
	}
	return nil
}

type scanner interface {
	Scan(dest ...any) error
}

func (p *Postgres) CreateAccount(ctx context.Context, acc model.BankAccount) (model.BankAccount, error) {
	_, err := p.db.ExecContext(ctx, `
		INSERT INTO bank_accounts (id, account_holder, balance, currency, email)
		VALUES ($1, $2, $3, $4, $5)`,
		acc.ID, acc.AccountHolder, formatMoney(acc.Balance), acc.Currency, acc.Email)
	if err != nil {
		return model.BankAccount{}, err
	}
	acc.Balance = model.FromCents(model.Cents(acc.Balance))
	return acc, nil
}

func (p *Postgres) GetAccount(ctx context.Context, id string) (model.BankAccount, error) {
	row := p.db.QueryRowContext(ctx, `
		SELECT id, account_holder, balance::text, currency, email
		FROM bank_accounts WHERE id = $1`, id)
	acc, err := scanAccount(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.BankAccount{}, model.ErrAccountNotFound
	}
	return acc, err
}

func (p *Postgres) Deposit(ctx context.Context, id string, amount float64) (model.BankAccount, error) {
	if !model.ValidAmount(amount) {
		return model.BankAccount{}, model.ErrInvalidAmount
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return model.BankAccount{}, err
	}
	defer tx.Rollback()

	acc, err := loadAccountForUpdate(ctx, tx, id)
	if err != nil {
		return model.BankAccount{}, err
	}
	next := model.Cents(acc.Balance) + model.Cents(amount)
	acc.Balance = model.FromCents(next)
	if _, err := tx.ExecContext(ctx, `UPDATE bank_accounts SET balance = $2 WHERE id = $1`, acc.ID, formatMoney(acc.Balance)); err != nil {
		return model.BankAccount{}, err
	}
	if err := tx.Commit(); err != nil {
		return model.BankAccount{}, err
	}
	return acc, nil
}

func (p *Postgres) InsertTransaction(ctx context.Context, tr model.Transaction) error {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Lock the accounts before the insert. The foreign key check takes a key-share
	// lock, which deadlocks with a transfer that already holds FOR UPDATE if the
	// two operations lock the accounts in different orders.
	if _, _, err := lockAccounts(ctx, tx, tr.FromAccount, tr.ToAccount); err != nil {
		return err
	}
	if err := insertTxn(ctx, tx, tr); err != nil {
		return err
	}
	return tx.Commit()
}

func (p *Postgres) GetTransaction(ctx context.Context, id string) (model.Transaction, error) {
	row := p.db.QueryRowContext(ctx, txnSelect+` WHERE id = $1`, id)
	tr, err := scanTxn(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Transaction{}, model.ErrTransactionNotFound
	}
	return tr, err
}

func (p *Postgres) SettleTransfer(ctx context.Context, tr model.Transaction) (model.Transaction, error) {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return model.Transaction{}, err
	}
	defer tx.Rollback()

	from, to, err := lockAccounts(ctx, tx, tr.FromAccount, tr.ToAccount)
	if err != nil {
		return model.Transaction{}, err
	}
	fromCents := model.Cents(from.Balance)
	amountCents := model.Cents(tr.Amount)
	if fromCents < amountCents {
		tr.Status = model.StatusFailed
		if err := insertTxn(ctx, tx, tr); err != nil {
			return model.Transaction{}, err
		}
		if err := tx.Commit(); err != nil {
			return model.Transaction{}, err
		}
		return tr, model.ErrInsufficientFunds
	}
	credit := model.Cents(tr.ConvertedAmount)
	toCents := model.Cents(to.Balance)
	if credit < 0 || toCents > math.MaxInt64-credit {
		return model.Transaction{}, fmt.Errorf("receiver balance overflow")
	}
	from.Balance = model.FromCents(fromCents - amountCents)
	to.Balance = model.FromCents(toCents + credit)
	if _, err := tx.ExecContext(ctx, `UPDATE bank_accounts SET balance = $2 WHERE id = $1`, from.ID, formatMoney(from.Balance)); err != nil {
		return model.Transaction{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE bank_accounts SET balance = $2 WHERE id = $1`, to.ID, formatMoney(to.Balance)); err != nil {
		return model.Transaction{}, err
	}
	tr.Status = model.StatusCompleted
	if err := insertTxn(ctx, tx, tr); err != nil {
		return model.Transaction{}, err
	}
	if err := tx.Commit(); err != nil {
		return model.Transaction{}, err
	}
	return tr, nil
}

func (p *Postgres) ListTransactions(ctx context.Context, accountID string) ([]model.Transaction, error) {
	if _, err := p.GetAccount(ctx, accountID); err != nil {
		return nil, err
	}
	rows, err := p.db.QueryContext(ctx, txnSelect+`
		WHERE from_account = $1 OR to_account = $1
		ORDER BY seq ASC, id ASC`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]model.Transaction, 0)
	for rows.Next() {
		tr, err := scanTxn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tr)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (p *Postgres) CancelExpired(ctx context.Context, cutoff time.Time) ([]model.Transaction, error) {
	rows, err := p.db.QueryContext(ctx, `
		UPDATE transactions
		SET status = 'cancelled'
		WHERE status = 'pending' AND timestamp < $1
		RETURNING id, from_account, to_account, amount::text, converted_amount::text, rate::text, timestamp, status, seq`,
		cutoff.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]model.Transaction, 0)
	for rows.Next() {
		tr, err := scanTxn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tr)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

const txnSelect = `
	SELECT id, from_account, to_account, amount::text, converted_amount::text, rate::text, timestamp, status, seq
	FROM transactions`

func lockAccounts(ctx context.Context, tx *sql.Tx, a, b string) (model.BankAccount, model.BankAccount, error) {
	if a == b {
		return model.BankAccount{}, model.BankAccount{}, model.ErrSameAccount
	}
	first, second := a, b
	if first > second {
		first, second = second, first
	}
	locked := make(map[string]model.BankAccount, 2)
	for _, id := range []string{first, second} {
		acc, err := loadAccountForUpdate(ctx, tx, id)
		if err != nil {
			return model.BankAccount{}, model.BankAccount{}, err
		}
		locked[id] = acc
	}
	return locked[a], locked[b], nil
}

func insertTxn(ctx context.Context, tx *sql.Tx, tr model.Transaction) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO transactions
			(id, from_account, to_account, amount, converted_amount, rate, timestamp, status, seq)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, nextval('transactions_seq'))`,
		tr.ID, tr.FromAccount, tr.ToAccount,
		formatMoney(tr.Amount), formatMoney(tr.ConvertedAmount), formatRate(tr.Rate),
		tr.Timestamp.UTC(), tr.Status)
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return model.ErrAccountNotFound
	}
	return err
}

func loadAccountForUpdate(ctx context.Context, tx *sql.Tx, id string) (model.BankAccount, error) {
	row := tx.QueryRowContext(ctx, `
		SELECT id, account_holder, balance::text, currency, email
		FROM bank_accounts WHERE id = $1 FOR UPDATE`, id)
	acc, err := scanAccount(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.BankAccount{}, model.ErrAccountNotFound
	}
	return acc, err
}

func scanAccount(sc scanner) (model.BankAccount, error) {
	var acc model.BankAccount
	var balance string
	if err := sc.Scan(&acc.ID, &acc.AccountHolder, &balance, &acc.Currency, &acc.Email); err != nil {
		return model.BankAccount{}, err
	}
	parsed, err := parseDecimal(balance)
	if err != nil {
		return model.BankAccount{}, err
	}
	acc.Balance = model.FromCents(model.Cents(parsed))
	return acc, nil
}

func scanTxn(sc scanner) (model.Transaction, error) {
	var tr model.Transaction
	var amount, converted, rate string
	if err := sc.Scan(
		&tr.ID, &tr.FromAccount, &tr.ToAccount,
		&amount, &converted, &rate,
		&tr.Timestamp, &tr.Status, &tr.Seq,
	); err != nil {
		return model.Transaction{}, err
	}
	var err error
	if tr.Amount, err = parseDecimal(amount); err != nil {
		return model.Transaction{}, err
	}
	if tr.ConvertedAmount, err = parseDecimal(converted); err != nil {
		return model.Transaction{}, err
	}
	if tr.Rate, err = parseDecimal(rate); err != nil {
		return model.Transaction{}, err
	}
	tr.Amount = model.FromCents(model.Cents(tr.Amount))
	tr.ConvertedAmount = model.FromCents(model.Cents(tr.ConvertedAmount))
	tr.Timestamp = tr.Timestamp.UTC()
	return tr, nil
}

func parseDecimal(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	return strconv.ParseFloat(s, 64)
}

func formatMoney(v float64) string {
	return strconv.FormatFloat(model.FromCents(model.Cents(v)), 'f', 2, 64)
}

func formatRate(v float64) string {
	return strconv.FormatFloat(v, 'f', 8, 64)
}

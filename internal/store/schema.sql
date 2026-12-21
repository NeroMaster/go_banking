CREATE TABLE IF NOT EXISTS bank_accounts (
    id TEXT PRIMARY KEY,
    account_holder TEXT NOT NULL,
    balance NUMERIC(18, 2) NOT NULL DEFAULT 0,
    currency TEXT NOT NULL,
    email TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS transactions (
    id TEXT PRIMARY KEY,
    from_account TEXT NOT NULL REFERENCES bank_accounts (id),
    to_account TEXT NOT NULL REFERENCES bank_accounts (id),
    amount NUMERIC(18, 2) NOT NULL,
    converted_amount NUMERIC(18, 2) NOT NULL DEFAULT 0,
    rate NUMERIC(18, 8) NOT NULL DEFAULT 0,
    timestamp TIMESTAMPTZ NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('pending', 'completed', 'failed', 'cancelled'))
);

CREATE INDEX IF NOT EXISTS idx_transactions_from_account ON transactions (from_account);

CREATE INDEX IF NOT EXISTS idx_transactions_to_account ON transactions (to_account);

CREATE INDEX IF NOT EXISTS idx_transactions_pending ON transactions (timestamp) WHERE status = 'pending';

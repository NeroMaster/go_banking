# go_banking

Study project of a banking service in Go: accounts, deposits, transfers, and transaction history over HTTP.

## Features

- Create accounts and check balances
- Deposit funds
- Transfer money between accounts, including currency conversion
- Transaction history
- In-memory store by default, PostgreSQL when `DATABASE_URL` is set
- Email-style notifications (logged; SMTP when configured)

## Run

```bash
go run ./cmd/server
```

The server listens on `:8080`. Open http://localhost:8080 for the UI.

### PostgreSQL

```bash
docker compose up -d
$env:DATABASE_URL = "postgres://bank:bank@localhost:5432/bank?sslmode=disable"
go run ./cmd/server
```

## API

| Method | Path | Description |
| --- | --- | --- |
| `GET` | `/health` | Health check |
| `POST` | `/accounts` | Create an account |
| `GET` | `/accounts/{id}/balance` | Get balance |
| `POST` | `/accounts/{id}/deposit` | Deposit funds |
| `POST` | `/transactions` | Transfer between accounts |
| `GET` | `/transactions/{accountId}` | Transaction history |

## Tests

```bash
go test ./...
```

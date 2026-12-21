package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"banktransfer/internal/currency"
	"banktransfer/internal/model"
	"banktransfer/internal/service"
	"banktransfer/internal/store"
)

func newServer(t *testing.T) *httptest.Server {
	t.Helper()
	svc := service.New(store.NewMemory(), currency.DefaultTable(), nil, 5*time.Second)
	return httptest.NewServer(NewMux(svc))
}

func doJSON(t *testing.T, method, url string, body any) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res, data
}

func TestHTTPTransferFlow(t *testing.T) {
	srv := newServer(t)
	defer srv.Close()

	res, body := doJSON(t, http.MethodPost, srv.URL+"/accounts", map[string]string{
		"accountHolder": "John Doe",
		"currency":      "USD",
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create status %d body %s", res.StatusCode, body)
	}
	var created model.BankAccount
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatal(err)
	}
	if created.AccountHolder != "John Doe" || created.Currency != "USD" || created.Balance != 0 || created.ID == "" {
		t.Fatalf("created = %+v", created)
	}

	res, body = doJSON(t, http.MethodPost, srv.URL+"/accounts", map[string]string{
		"accountHolder": "Jane Roe",
		"currency":      "USD",
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create recipient %d %s", res.StatusCode, body)
	}
	var recipient model.BankAccount
	if err := json.Unmarshal(body, &recipient); err != nil {
		t.Fatal(err)
	}

	res, body = doJSON(t, http.MethodPost, srv.URL+"/accounts/"+created.ID+"/deposit", map[string]float64{"amount": 500})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("deposit %d %s", res.StatusCode, body)
	}

	res, body = doJSON(t, http.MethodGet, srv.URL+"/accounts/"+created.ID+"/balance", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("balance %d %s", res.StatusCode, body)
	}
	var balance struct {
		Balance float64 `json:"balance"`
	}
	if err := json.Unmarshal(body, &balance); err != nil {
		t.Fatal(err)
	}
	if balance.Balance != 500 {
		t.Fatalf("balance = %v", balance.Balance)
	}

	res, body = doJSON(t, http.MethodPost, srv.URL+"/transactions", map[string]any{
		"fromAccount": created.ID,
		"toAccount":   recipient.ID,
		"amount":      100.0,
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("transfer %d %s", res.StatusCode, body)
	}
	var transferred struct {
		TransactionID string `json:"transactionId"`
		Status        string `json:"status"`
	}
	if err := json.Unmarshal(body, &transferred); err != nil {
		t.Fatal(err)
	}
	if transferred.Status != model.StatusCompleted || transferred.TransactionID == "" {
		t.Fatalf("transfer = %+v", transferred)
	}

	res, body = doJSON(t, http.MethodGet, srv.URL+"/transactions/"+created.ID, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("history %d %s", res.StatusCode, body)
	}
	var history []model.Transaction
	if err := json.Unmarshal(body, &history); err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].ID != transferred.TransactionID || history[0].Amount != 100 || history[0].Status != model.StatusCompleted {
		t.Fatalf("history = %+v", history)
	}

	res, body = doJSON(t, http.MethodGet, srv.URL+"/accounts/"+created.ID+"/balance", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatal(string(body))
	}
	if err := json.Unmarshal(body, &balance); err != nil {
		t.Fatal(err)
	}
	if balance.Balance != 400 {
		t.Fatalf("balance after transfer = %v", balance.Balance)
	}
}

func TestHTTPErrors(t *testing.T) {
	srv := newServer(t)
	defer srv.Close()

	res, body := doJSON(t, http.MethodGet, srv.URL+"/accounts/missing/balance", nil)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("missing balance %d %s", res.StatusCode, body)
	}

	res, body = doJSON(t, http.MethodPost, srv.URL+"/accounts", map[string]string{
		"accountHolder": "John Doe",
		"currency":      "USD",
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatal(string(body))
	}
	var acc model.BankAccount
	if err := json.Unmarshal(body, &acc); err != nil {
		t.Fatal(err)
	}
	res, body = doJSON(t, http.MethodPost, srv.URL+"/accounts/"+acc.ID+"/deposit", map[string]float64{"amount": 20})
	if res.StatusCode != http.StatusOK {
		t.Fatal(string(body))
	}

	res, body = doJSON(t, http.MethodPost, srv.URL+"/transactions", map[string]any{
		"fromAccount": acc.ID,
		"toAccount":   "missing",
		"amount":      5,
	})
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("missing account transfer %d %s", res.StatusCode, body)
	}

	otherRes, otherBody := doJSON(t, http.MethodPost, srv.URL+"/accounts", map[string]string{
		"accountHolder": "Jane Roe",
		"currency":      "EUR",
	})
	if otherRes.StatusCode != http.StatusCreated {
		t.Fatal(string(otherBody))
	}
	var other model.BankAccount
	if err := json.Unmarshal(otherBody, &other); err != nil {
		t.Fatal(err)
	}

	res, body = doJSON(t, http.MethodPost, srv.URL+"/transactions", map[string]any{
		"fromAccount": acc.ID,
		"toAccount":   other.ID,
		"amount":      100,
	})
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("insufficient %d %s", res.StatusCode, body)
	}
	var apiErr struct {
		Error  string `json:"error"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(body, &apiErr); err != nil {
		t.Fatal(err)
	}
	if apiErr.Error != model.ErrInsufficientFunds.Error() || apiErr.Status != model.StatusFailed {
		t.Fatalf("error body = %+v", apiErr)
	}

	res, body = doJSON(t, http.MethodPost, srv.URL+"/accounts", map[string]string{"accountHolder": "Ann"})
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad create %d %s", res.StatusCode, body)
	}
	res, _ = doJSON(t, http.MethodPost, srv.URL+"/accounts", map[string]string{
		"accountHolder": "Ann",
		"currency":      "USD",
		"extra":         "no",
	})
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown field status %d", res.StatusCode)
	}
	res, _ = doJSON(t, http.MethodGet, srv.URL+"/transactions/missing", nil)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("missing history %d", res.StatusCode)
	}
	res, _ = doJSON(t, http.MethodGet, srv.URL+"/health", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("health %d", res.StatusCode)
	}
}

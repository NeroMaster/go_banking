// Package api exposes the bank over HTTP.
//
//	GET  /
//	POST /accounts
//	GET  /accounts/{id}/balance
//	POST /accounts/{id}/deposit
//	POST /transactions
//	GET  /transactions/{accountId}
package api

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"banktransfer/internal/currency"
	"banktransfer/internal/model"
	"banktransfer/internal/service"
)

type handler struct {
	svc *service.Service
}

// NewMux returns the HTTP routes for the bank.
func NewMux(svc *service.Service) http.Handler {
	h := &handler{svc: svc}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", h.home)
	mux.HandleFunc("POST /accounts", h.createAccount)
	mux.HandleFunc("GET /accounts/{id}/balance", h.balance)
	mux.HandleFunc("POST /accounts/{id}/deposit", h.deposit)
	mux.HandleFunc("POST /transactions", h.transfer)
	mux.HandleFunc("GET /transactions/{accountId}", h.history)
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	return mux
}

func (h *handler) createAccount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccountHolder string `json:"accountHolder"`
		Currency      string `json:"currency"`
		Email         string `json:"email,omitempty"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON", model.Transaction{})
		return
	}
	acc, err := h.svc.CreateAccount(r.Context(), req.AccountHolder, req.Currency, req.Email)
	if err != nil {
		writeServiceError(w, err, model.Transaction{})
		return
	}
	writeJSON(w, http.StatusCreated, acc)
}

func (h *handler) balance(w http.ResponseWriter, r *http.Request) {
	bal, err := h.svc.GetBalance(r.Context(), r.PathValue("id"))
	if err != nil {
		writeServiceError(w, err, model.Transaction{})
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Balance float64 `json:"balance"`
	}{Balance: bal})
}

func (h *handler) deposit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Amount float64 `json:"amount"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON", model.Transaction{})
		return
	}
	acc, err := h.svc.Deposit(r.Context(), r.PathValue("id"), req.Amount)
	if err != nil {
		writeServiceError(w, err, model.Transaction{})
		return
	}
	writeJSON(w, http.StatusOK, acc)
}

func (h *handler) transfer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FromAccount string  `json:"fromAccount"`
		ToAccount   string  `json:"toAccount"`
		Amount      float64 `json:"amount"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON", model.Transaction{})
		return
	}
	tx, err := h.svc.Transfer(r.Context(), req.FromAccount, req.ToAccount, req.Amount)
	if err != nil {
		writeServiceError(w, err, tx)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		TransactionID string `json:"transactionId"`
		Status        string `json:"status"`
	}{TransactionID: tx.ID, Status: tx.Status})
}

func (h *handler) history(w http.ResponseWriter, r *http.Request) {
	list, err := h.svc.TransactionHistory(r.Context(), r.PathValue("accountId"))
	if err != nil {
		writeServiceError(w, err, model.Transaction{})
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func writeServiceError(w http.ResponseWriter, err error, tx model.Transaction) {
	writeError(w, statusCode(err), err.Error(), tx)
}

func statusCode(err error) int {
	switch {
	case errors.Is(err, model.ErrAccountNotFound), errors.Is(err, model.ErrTransactionNotFound):
		return http.StatusNotFound
	case errors.Is(err, model.ErrInsufficientFunds),
		errors.Is(err, model.ErrInvalidAmount),
		errors.Is(err, model.ErrSameAccount),
		errors.Is(err, model.ErrAccountHolderRequired),
		errors.Is(err, model.ErrInvalidAccountID),
		errors.Is(err, model.ErrInvalidEmail),
		errors.Is(err, currency.ErrUnsupportedCurrency):
		return http.StatusBadRequest
	case errors.Is(err, model.ErrTransferTimeout):
		return http.StatusRequestTimeout
	default:
		return http.StatusInternalServerError
	}
}

type errorBody struct {
	Error         string `json:"error"`
	TransactionID string `json:"transactionId,omitempty"`
	Status        string `json:"status,omitempty"`
}

func writeError(w http.ResponseWriter, code int, message string, tx model.Transaction) {
	body := errorBody{Error: message}
	if tx.ID != "" {
		body.TransactionID = tx.ID
		body.Status = tx.Status
	}
	writeJSON(w, code, body)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("write json: %v", err)
	}
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("request body must contain a single JSON value")
	}
	return nil
}

package main

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type merchantCustomerRequest struct {
	ExternalID string `json:"external_id"`
	Name       string `json:"name"`
}

type merchantCustomer struct {
	ID         string    `json:"id"`
	ExternalID string    `json:"external_id"`
	Name       string    `json:"name"`
	CreatedAt  time.Time `json:"created_at"`
}

type merchantProfile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

func (s *server) getMerchantProfile(w http.ResponseWriter, r *http.Request) {
	principal, ok := merchantIDFromRequest(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "merchant API key required")
		return
	}
	var result merchantProfile
	result.Role = principal.Role
	err := s.db.QueryRow(r.Context(), `
		SELECT id, name FROM pgledger_merchants WHERE id = $1`, principal.ID).Scan(&result.ID, &result.Name)
	if err != nil {
		writeDatabaseUnavailable(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *server) createMerchantCustomer(w http.ResponseWriter, r *http.Request) {
	principal, ok := merchantIDFromRequest(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "merchant API key required")
		return
	}
	var request merchantCustomerRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	request.ExternalID = strings.TrimSpace(request.ExternalID)
	request.Name = strings.TrimSpace(request.Name)
	if request.ExternalID == "" || request.Name == "" || len(request.ExternalID) > 200 || len(request.Name) > maxAccountNameLength {
		writeError(w, http.StatusBadRequest, "external_id and name are required and must be at most 200 characters")
		return
	}
	var result merchantCustomer
	err := s.db.QueryRow(r.Context(), `
		INSERT INTO pgledger_customers (merchant_id, external_id, name)
		VALUES ($1, $2, $3)
		RETURNING id, external_id, name, created_at`, principal.ID, request.ExternalID, request.Name).Scan(
		&result.ID, &result.ExternalID, &result.Name, &result.CreatedAt)
	if err != nil {
		writeMerchantCustomerError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, result)
}

func (s *server) getMerchantCustomers(w http.ResponseWriter, r *http.Request) {
	principal, ok := merchantIDFromRequest(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "merchant API key required")
		return
	}
	limit, offset, err := parsePage(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rows, err := s.db.Query(r.Context(), `
		SELECT id, external_id, name, created_at
		FROM pgledger_customers WHERE merchant_id = $1
		ORDER BY created_at DESC, id DESC LIMIT $2 OFFSET $3`, principal.ID, limit, offset)
	if err != nil {
		writeDatabaseUnavailable(w, err)
		return
	}
	defer rows.Close()
	results := make([]merchantCustomer, 0)
	for rows.Next() {
		var result merchantCustomer
		if err := rows.Scan(&result.ID, &result.ExternalID, &result.Name, &result.CreatedAt); err != nil {
			writeDatabaseUnavailable(w, err)
			return
		}
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		writeDatabaseUnavailable(w, err)
		return
	}
	writeJSON(w, http.StatusOK, results)
}

func (s *server) getMerchantPaymentIntents(w http.ResponseWriter, r *http.Request) {
	principal, ok := merchantIDFromRequest(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "merchant API key required")
		return
	}
	limit, offset, err := parsePage(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rows, err := s.db.Query(r.Context(), `
		SELECT id, from_account_id, to_account_id, amount::text, currency, status,
			ledger_transfer_id, failure_reason, event_at, metadata, created_at, updated_at,
			idempotency_key, COALESCE(customer_id, '')
		FROM pgledger_payment_intents WHERE merchant_id = $1
		ORDER BY created_at DESC, id DESC LIMIT $2 OFFSET $3`, principal.ID, limit, offset)
	if err != nil {
		writeDatabaseUnavailable(w, err)
		return
	}
	defer rows.Close()
	results := make([]paymentIntent, 0)
	for rows.Next() {
		var result paymentIntent
		if err := rows.Scan(paymentIntentScanTargets(&result)...); err != nil {
			writeDatabaseUnavailable(w, err)
			return
		}
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		writeDatabaseUnavailable(w, err)
		return
	}
	writeJSON(w, http.StatusOK, results)
}

func writeMerchantCustomerError(w http.ResponseWriter, err error) {
	if isUniqueViolation(err) {
		writeError(w, http.StatusConflict, "external_id already exists for this merchant")
		return
	}
	writeDatabaseUnavailable(w, err)
}

func isUniqueViolation(err error) bool {
	var postgresError *pgconn.PgError
	return errors.As(err, &postgresError) && postgresError.Code == "23505"
}

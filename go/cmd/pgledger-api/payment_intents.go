package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type paymentIntentRequest struct {
	FromAccountID string          `json:"from_account_id"`
	ToAccountID   string          `json:"to_account_id"`
	Amount        string          `json:"amount"`
	EventAt       *time.Time      `json:"event_at,omitempty"`
	Metadata      json.RawMessage `json:"metadata,omitempty"`
}

type paymentIntent struct {
	ID             string          `json:"id"`
	FromAccountID  string          `json:"from_account_id"`
	ToAccountID    string          `json:"to_account_id"`
	Amount         string          `json:"amount"`
	Currency       string          `json:"currency"`
	Status         string          `json:"status"`
	TransferID     *string         `json:"ledger_transfer_id,omitempty"`
	FailureReason  *string         `json:"failure_reason,omitempty"`
	EventAt        *time.Time      `json:"event_at,omitempty"`
	Metadata       json.RawMessage `json:"metadata,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
	IdempotencyKey string          `json:"-"`
}

func (s *server) createPaymentIntent(w http.ResponseWriter, r *http.Request) {
	var request paymentIntentRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	if request.FromAccountID == "" || request.ToAccountID == "" || request.Amount == "" {
		writeError(w, http.StatusBadRequest, "from_account_id, to_account_id, and amount are required")
		return
	}
	key, ok := requiredIdempotencyKey(w, r)
	if !ok {
		return
	}
	if request.FromAccountID == request.ToAccountID {
		writeError(w, http.StatusBadRequest, "from_account_id and to_account_id must differ")
		return
	}

	ctx := r.Context()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		writeDatabaseUnavailable(w, err)
		return
	}
	defer tx.Rollback(context.Background())

	currencies := make(map[string]string, 2)
	rows, err := tx.Query(ctx, `SELECT id, currency FROM pgledger_accounts_view WHERE id = ANY($1::text[]) FOR KEY SHARE`,
		[]string{request.FromAccountID, request.ToAccountID})
	if err != nil {
		writeDatabaseUnavailable(w, err)
		return
	}
	for rows.Next() {
		var id, currency string
		if err := rows.Scan(&id, &currency); err != nil {
			rows.Close()
			writeDatabaseUnavailable(w, err)
			return
		}
		currencies[id] = currency
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		writeDatabaseUnavailable(w, err)
		return
	}
	rows.Close()
	if len(currencies) != 2 {
		writeError(w, http.StatusUnprocessableEntity, "both payment accounts must exist")
		return
	}
	if currencies[request.FromAccountID] != currencies[request.ToAccountID] {
		writeError(w, http.StatusUnprocessableEntity, "payment accounts must use the same currency")
		return
	}

	var result paymentIntent
	created := true
	err = tx.QueryRow(ctx, `
		INSERT INTO pgledger_payment_intents
			(idempotency_key, from_account_id, to_account_id, amount, currency, event_at, metadata)
		VALUES ($1, $2, $3, $4::numeric, $5, $6, $7::jsonb)
		ON CONFLICT (idempotency_key) DO NOTHING
		RETURNING id, from_account_id, to_account_id, amount::text, currency, status,
			ledger_transfer_id, failure_reason, event_at, metadata, created_at, updated_at, idempotency_key`,
		key, request.FromAccountID, request.ToAccountID, request.Amount, currencies[request.FromAccountID],
		request.EventAt, nullableJSON(request.Metadata)).Scan(paymentIntentScanTargets(&result)...)
	if errors.Is(err, pgx.ErrNoRows) {
		created = false
		var matches bool
		err = tx.QueryRow(ctx, `
			SELECT id, from_account_id, to_account_id, amount::text, currency, status,
				ledger_transfer_id, failure_reason, event_at, metadata, created_at, updated_at, idempotency_key,
				(from_account_id = $5 AND to_account_id = $6 AND amount = $2::numeric
				 AND event_at IS NOT DISTINCT FROM $3::timestamptz
				 AND metadata IS NOT DISTINCT FROM $4::jsonb) AS matches
			FROM pgledger_payment_intents WHERE idempotency_key = $1`,
			key, request.Amount, request.EventAt, nullableJSON(request.Metadata), request.FromAccountID, request.ToAccountID).Scan(
			append(paymentIntentScanTargets(&result), &matches)...)
		if err == nil && !matches {
			writeError(w, http.StatusConflict, "Idempotency-Key was already used for a different payment intent")
			return
		}
	}
	if err != nil {
		writePaymentIntentDatabaseError(w, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeDatabaseUnavailable(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, result)
}

func (s *server) getPaymentIntent(w http.ResponseWriter, r *http.Request) {
	var result paymentIntent
	err := s.db.QueryRow(r.Context(), `
		SELECT id, from_account_id, to_account_id, amount::text, currency, status,
			ledger_transfer_id, failure_reason, event_at, metadata, created_at, updated_at, idempotency_key
		FROM pgledger_payment_intents WHERE id = $1`, r.PathValue("id")).Scan(paymentIntentScanTargets(&result)...)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "payment intent not found")
		return
	}
	if err != nil {
		writeDatabaseUnavailable(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *server) confirmPaymentIntent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		writeDatabaseUnavailable(w, err)
		return
	}
	defer tx.Rollback(context.Background())

	var result paymentIntent
	err = tx.QueryRow(ctx, `
		SELECT id, from_account_id, to_account_id, amount::text, currency, status,
			ledger_transfer_id, failure_reason, event_at, metadata, created_at, updated_at, idempotency_key
		FROM pgledger_payment_intents WHERE id = $1 FOR UPDATE`, r.PathValue("id")).Scan(paymentIntentScanTargets(&result)...)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "payment intent not found")
		return
	}
	if err != nil {
		writeDatabaseUnavailable(w, err)
		return
	}
	switch result.Status {
	case "succeeded", "failed", "cancelled":
		if err := tx.Commit(ctx); err != nil {
			writeDatabaseUnavailable(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
		return
	case "pending":
	default:
		writeError(w, http.StatusConflict, "payment intent cannot be confirmed from its current state")
		return
	}

	metadata := map[string]any{"payment_intent_id": result.ID}
	if len(result.Metadata) != 0 && string(result.Metadata) != "null" {
		metadata["payment_metadata"] = json.RawMessage(result.Metadata)
	}
	encodedMetadata, _ := json.Marshal(metadata)
	var posted transfer
	err = tx.QueryRow(ctx, `
		SELECT id, from_account_id, to_account_id, amount::text, created_at, event_at, metadata
		FROM pgledger_create_transfer($1, $2, $3::numeric, $4, $5::jsonb, $6)`,
		result.FromAccountID, result.ToAccountID, result.Amount, result.EventAt, string(encodedMetadata),
		"payment-intent:"+result.ID).Scan(&posted.ID, &posted.FromAccountID, &posted.ToAccountID,
		&posted.Amount, &posted.CreatedAt, &posted.EventAt, &posted.Metadata)
	if err != nil {
		if isLedgerRejection(err) {
			if rollbackErr := tx.Rollback(ctx); rollbackErr != nil && !errors.Is(rollbackErr, pgx.ErrTxClosed) {
				writeDatabaseUnavailable(w, rollbackErr)
				return
			}
			failure := "ledger rejected the payment"
			updateTag, updateErr := s.db.Exec(ctx, `
				UPDATE pgledger_payment_intents SET status = 'failed', failure_reason = $2, updated_at = now()
				WHERE id = $1 AND status = 'pending'`, result.ID, failure)
			if updateErr != nil {
				writeDatabaseUnavailable(w, updateErr)
				return
			}
			if updateTag.RowsAffected() == 1 {
				result.Status = "failed"
				result.FailureReason = &failure
				result.UpdatedAt = time.Now().UTC()
			} else if err := s.db.QueryRow(ctx, `
				SELECT id, from_account_id, to_account_id, amount::text, currency, status,
					ledger_transfer_id, failure_reason, event_at, metadata, created_at, updated_at, idempotency_key
				FROM pgledger_payment_intents WHERE id = $1`, result.ID).Scan(paymentIntentScanTargets(&result)...); err != nil {
				writeDatabaseUnavailable(w, err)
				return
			}
			writeJSON(w, http.StatusOK, result)
			return
		}
		writePaymentIntentDatabaseError(w, err)
		return
	}
	result.Status = "succeeded"
	result.TransferID = &posted.ID
	result.FailureReason = nil
	result.UpdatedAt = time.Now().UTC()
	err = tx.QueryRow(ctx, `
		UPDATE pgledger_payment_intents
		SET status = 'succeeded', ledger_transfer_id = $2, failure_reason = NULL, updated_at = now()
		WHERE id = $1
		RETURNING updated_at`, result.ID, posted.ID).Scan(&result.UpdatedAt)
	if err != nil {
		writeDatabaseUnavailable(w, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeDatabaseUnavailable(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *server) cancelPaymentIntent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		writeDatabaseUnavailable(w, err)
		return
	}
	defer tx.Rollback(context.Background())

	var result paymentIntent
	err = tx.QueryRow(ctx, `
		SELECT id, from_account_id, to_account_id, amount::text, currency, status,
			ledger_transfer_id, failure_reason, event_at, metadata, created_at, updated_at, idempotency_key
		FROM pgledger_payment_intents WHERE id = $1 FOR UPDATE`, r.PathValue("id")).Scan(paymentIntentScanTargets(&result)...)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "payment intent not found")
		return
	}
	if err != nil {
		writeDatabaseUnavailable(w, err)
		return
	}
	if result.Status == "pending" {
		if err := tx.QueryRow(ctx, `
			UPDATE pgledger_payment_intents SET status = 'cancelled', updated_at = now()
			WHERE id = $1 RETURNING updated_at`, result.ID).Scan(&result.UpdatedAt); err != nil {
			writeDatabaseUnavailable(w, err)
			return
		}
		result.Status = "cancelled"
	} else if result.Status != "cancelled" {
		writeError(w, http.StatusConflict, "only pending payment intents can be cancelled")
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeDatabaseUnavailable(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func requiredIdempotencyKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" {
		writeError(w, http.StatusBadRequest, "Idempotency-Key is required")
		return "", false
	}
	if len(key) > maxIdempotencyLength {
		writeError(w, http.StatusBadRequest, "Idempotency-Key must be at most 255 bytes")
		return "", false
	}
	return key, true
}

func paymentIntentScanTargets(result *paymentIntent) []any {
	return []any{&result.ID, &result.FromAccountID, &result.ToAccountID, &result.Amount, &result.Currency,
		&result.Status, &result.TransferID, &result.FailureReason, &result.EventAt, &result.Metadata,
		&result.CreatedAt, &result.UpdatedAt, &result.IdempotencyKey}
}

func isLedgerRejection(err error) bool {
	var postgresError *pgconn.PgError
	return errors.As(err, &postgresError) && postgresError.Code == "P0001"
}

func writePaymentIntentDatabaseError(w http.ResponseWriter, err error) {
	if isLedgerRejection(err) {
		writeDatabaseError(w, err)
		return
	}
	log.Printf("payment intent request failed: %v", err)
	var postgresError *pgconn.PgError
	if errors.As(err, &postgresError) && (postgresError.Code == "22P02" || postgresError.Code == "22003" || postgresError.Code == "23514") {
		writeError(w, http.StatusBadRequest, "amount must be a positive finite decimal")
		return
	}
	writeDatabaseUnavailable(w, err)
}

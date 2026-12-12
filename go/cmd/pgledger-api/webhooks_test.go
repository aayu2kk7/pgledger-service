package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pgr0ss/pgledger/internal/webhooksecret"
	"github.com/pgr0ss/pgledger/internal/webhookworker"
	"github.com/pgr0ss/pgledger/testhelpers"
)

func TestWebhookOutboxDeliveryRetriesAndSigns(t *testing.T) {
	db := testDatabase(t)
	masterKey := []byte("0123456789abcdef0123456789abcdef")
	signingSecret := []byte("sample webhook signing secret")

	var merchantID string
	if err := db.QueryRow(t.Context(), `INSERT INTO pgledger_merchants (name) VALUES ($1) RETURNING id`,
		fmt.Sprintf("webhook-test-%d", time.Now().UnixNano())).Scan(&merchantID); err != nil {
		t.Fatal(err)
	}
	from := testhelpers.CreateAccount(t, db, fmt.Sprintf("webhook-from-%d", time.Now().UnixNano()), "USD")
	to := testhelpers.CreateAccount(t, db, fmt.Sprintf("webhook-to-%d", time.Now().UnixNano()), "USD")
	if _, err := db.Exec(t.Context(), `UPDATE pgledger_account_owners SET merchant_id = $1 WHERE account_id = ANY($2::text[])`,
		merchantID, []string{from.ID, to.ID}); err != nil {
		t.Fatal(err)
	}

	var mutex sync.Mutex
	attemptsByDelivery := make(map[string]int)
	receiverErrors := make(chan string, 8)
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			receiverErrors <- fmt.Sprintf("read body: %v", err)
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		parts := strings.Split(r.Header.Get("X-Pgledger-Signature"), ",")
		if len(parts) != 2 || !strings.HasPrefix(parts[0], "t=") || !strings.HasPrefix(parts[1], "v1=") {
			receiverErrors <- "signature header is malformed"
			http.Error(w, "bad signature header", http.StatusBadRequest)
			return
		}
		timestamp := strings.TrimPrefix(parts[0], "t=")
		provided, err := hex.DecodeString(strings.TrimPrefix(parts[1], "v1="))
		mac := hmac.New(sha256.New, signingSecret)
		_, _ = mac.Write([]byte(timestamp + "."))
		_, _ = mac.Write(body)
		if err != nil || !hmac.Equal(mac.Sum(nil), provided) {
			receiverErrors <- "signature did not match the raw request body"
			http.Error(w, "bad signature", http.StatusBadRequest)
			return
		}
		var payload struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(body, &payload); err != nil || payload.Type != r.Header.Get("X-Pgledger-Event") {
			receiverErrors <- "event header and signed payload do not match"
			http.Error(w, "bad event", http.StatusBadRequest)
			return
		}
		mutex.Lock()
		attemptsByDelivery[r.Header.Get("X-Pgledger-Delivery")]++
		attempt := attemptsByDelivery[r.Header.Get("X-Pgledger-Delivery")]
		mutex.Unlock()
		if attempt == 1 {
			http.Error(w, "temporary receiver failure", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()

	ciphertext, err := webhooksecret.Encrypt(masterKey, signingSecret)
	if err != nil {
		t.Fatal(err)
	}
	var endpointID string
	if err := db.QueryRow(t.Context(), `
		INSERT INTO pgledger_webhook_endpoints (merchant_id, url, secret_ciphertext)
		VALUES ($1, $2, $3) RETURNING id`, merchantID, receiver.URL, ciphertext).Scan(&endpointID); err != nil {
		t.Fatal(err)
	}
	var intentID string
	if err := db.QueryRow(t.Context(), `
		INSERT INTO pgledger_payment_intents (merchant_id, idempotency_key, from_account_id,
			to_account_id, amount, currency)
		VALUES ($1, $2, $3, $4, 7.50, 'USD') RETURNING id`,
		merchantID, fmt.Sprintf("webhook-test-%d", time.Now().UnixNano()), from.ID, to.ID).Scan(&intentID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), `UPDATE pgledger_payment_intents SET status = 'cancelled' WHERE id = $1`, intentID); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_, _ = db.Exec(context.Background(), `DELETE FROM pgledger_webhook_deliveries WHERE endpoint_id = $1`, endpointID)
		_, _ = db.Exec(context.Background(), `DELETE FROM pgledger_webhook_events WHERE payment_intent_id = $1`, intentID)
		_, _ = db.Exec(context.Background(), `DELETE FROM pgledger_webhook_endpoints WHERE id = $1`, endpointID)
		_, _ = db.Exec(context.Background(), `DELETE FROM pgledger_payment_intents WHERE id = $1`, intentID)
		_, _ = db.Exec(context.Background(), `DELETE FROM pgledger_account_owners WHERE account_id = ANY($1::text[])`, []string{from.ID, to.ID})
		_, _ = db.Exec(context.Background(), `DELETE FROM pgledger_accounts WHERE id = ANY($1::text[])`, []string{from.ID, to.ID})
		_, _ = db.Exec(context.Background(), `DELETE FROM pgledger_merchants WHERE id = $1`, merchantID)
	})

	var events int
	if err := db.QueryRow(t.Context(), `SELECT count(*) FROM pgledger_webhook_events WHERE payment_intent_id = $1`, intentID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 2 {
		t.Fatalf("expected created and cancelled outbox events, got %d", events)
	}

	worker := webhookworker.New(db, masterKey)
	worker.Client = receiver.Client()
	ctx, cancel := context.WithCancel(t.Context())
	workerDone := make(chan error, 1)
	go func() { workerDone <- worker.Run(ctx, 10*time.Millisecond) }()

	deadline := time.NewTimer(8 * time.Second)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer deadline.Stop()
	defer ticker.Stop()
	for {
		var delivered int
		if err := db.QueryRow(t.Context(), `SELECT count(*) FROM pgledger_webhook_deliveries WHERE endpoint_id = $1 AND status = 'delivered'`, endpointID).Scan(&delivered); err != nil {
			cancel()
			t.Fatal(err)
		}
		if delivered == 2 {
			break
		}
		select {
		case err := <-receiverErrors:
			cancel()
			t.Fatalf("test receiver rejected webhook: %s", err)
		case err := <-workerDone:
			t.Fatalf("webhook worker stopped unexpectedly: %v", err)
		case <-deadline.C:
			cancel()
			t.Fatal("timed out waiting for webhook retries to succeed")
		case <-ticker.C:
		}
	}
	cancel()
	if err := <-workerDone; err != context.Canceled {
		t.Fatalf("expected worker cancellation, got %v", err)
	}

	var attempts int
	var lastStatus int
	if err := db.QueryRow(t.Context(), `
		SELECT sum(attempts), min(http_status) FROM pgledger_webhook_deliveries
		WHERE endpoint_id = $1 AND status = 'delivered'`, endpointID).Scan(&attempts, &lastStatus); err != nil {
		t.Fatal(err)
	}
	if attempts != 4 || lastStatus != http.StatusNoContent {
		t.Fatalf("expected two deliveries with two attempts each and final HTTP 204; attempts=%d status=%d", attempts, lastStatus)
	}
	mutex.Lock()
	defer mutex.Unlock()
	if len(attemptsByDelivery) != 2 {
		t.Fatalf("expected two unique delivery IDs, got %d", len(attemptsByDelivery))
	}
	for deliveryID, count := range attemptsByDelivery {
		if deliveryID == "" || count != 2 {
			t.Errorf("expected each delivery ID to be sent twice, got %q with %d attempts", deliveryID, count)
		}
	}
}

func TestWebhookEndpointSecretEncryption(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	secret := []byte("only shown once")
	ciphertext, err := webhooksecret.Encrypt(key, secret)
	if err != nil {
		t.Fatal(err)
	}
	plaintext, err := webhooksecret.Decrypt(key, ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	if string(plaintext) != string(secret) {
		t.Fatalf("decrypted secret differs: %q", plaintext)
	}
	if _, err := webhooksecret.Decrypt([]byte("wrong master key"), ciphertext); err == nil {
		t.Fatal("expected incorrect encryption key to fail decryption")
	}
}

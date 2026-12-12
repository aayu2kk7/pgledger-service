// pgledger-admin provisions merchant-scoped API keys. Plaintext keys are
// printed once; only a SHA-256 digest is stored in PostgreSQL.
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgr0ss/pgledger/internal/dburl"
	"github.com/pgr0ss/pgledger/internal/merchantkey"
	"github.com/pgr0ss/pgledger/internal/webhooksecret"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	if len(os.Args) < 2 {
		return errors.New("usage: pgledger-admin create-merchant|create-key|revoke-key|create-webhook|revoke-webhook [flags]")
	}
	ctx := context.Background()
	databaseURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if databaseURL == "" {
		databaseURL = dburl.URL()
	}
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("ping PostgreSQL: %w", err)
	}

	switch os.Args[1] {
	case "create-merchant":
		return createMerchant(ctx, pool, os.Args[2:])
	case "create-key":
		return createKey(ctx, pool, os.Args[2:])
	case "revoke-key":
		return revokeKey(ctx, pool, os.Args[2:])
	case "create-webhook":
		return createWebhook(ctx, pool, os.Args[2:])
	case "revoke-webhook":
		return revokeWebhook(ctx, pool, os.Args[2:])
	default:
		return fmt.Errorf("unknown command %q; use create-merchant, create-key, revoke-key, create-webhook, or revoke-webhook", os.Args[1])
	}
}

func createMerchant(ctx context.Context, pool *pgxpool.Pool, args []string) error {
	flags := flag.NewFlagSet("create-merchant", flag.ContinueOnError)
	name := flags.String("name", "", "merchant display name")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*name) == "" {
		return errors.New("--name is required")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var merchantID string
	if err := tx.QueryRow(ctx, `INSERT INTO pgledger_merchants (name) VALUES ($1) RETURNING id`, strings.TrimSpace(*name)).Scan(&merchantID); err != nil {
		return fmt.Errorf("create merchant: %w", err)
	}
	keyID, key, secretHash, err := merchantkey.Generate()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO pgledger_merchant_api_keys (key_id, key_hash, merchant_id, role) VALUES ($1, $2, $3, 'merchant')`,
		keyID, secretHash[:], merchantID); err != nil {
		return fmt.Errorf("create merchant API key: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit merchant: %w", err)
	}
	fmt.Printf("Merchant ID: %s\nAPI key (shown once): %s\n", merchantID, key)
	return nil
}

func createKey(ctx context.Context, pool *pgxpool.Pool, args []string) error {
	flags := flag.NewFlagSet("create-key", flag.ContinueOnError)
	merchantID := flags.String("merchant-id", "", "merchant ID")
	role := flags.String("role", "merchant", "key role: merchant or viewer")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *merchantID == "" {
		return errors.New("--merchant-id is required")
	}
	if *role != "merchant" && *role != "viewer" {
		return errors.New("--role must be merchant or viewer")
	}
	keyID, key, secretHash, err := merchantkey.Generate()
	if err != nil {
		return err
	}
	_, err = pool.Exec(ctx, `INSERT INTO pgledger_merchant_api_keys (key_id, key_hash, merchant_id, role) VALUES ($1, $2, $3, $4)`,
		keyID, secretHash[:], *merchantID, *role)
	if err != nil {
		return fmt.Errorf("create merchant API key: %w", err)
	}
	fmt.Printf("API key ID: %s\nAPI key (shown once): %s\n", keyID, key)
	return nil
}

func revokeKey(ctx context.Context, pool *pgxpool.Pool, args []string) error {
	flags := flag.NewFlagSet("revoke-key", flag.ContinueOnError)
	keyID := flags.String("key-id", "", "non-secret API key ID")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *keyID == "" {
		return errors.New("--key-id is required")
	}
	tag, err := pool.Exec(ctx, `UPDATE pgledger_merchant_api_keys SET revoked_at = now() WHERE key_id = $1 AND revoked_at IS NULL`, *keyID)
	if err != nil {
		return fmt.Errorf("revoke merchant API key: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errors.New("active API key ID was not found")
	}
	fmt.Printf("Revoked API key %s\n", *keyID)
	return nil
}

func createWebhook(ctx context.Context, pool *pgxpool.Pool, args []string) error {
	flags := flag.NewFlagSet("create-webhook", flag.ContinueOnError)
	merchantID := flags.String("merchant-id", "", "merchant ID")
	endpointURL := flags.String("url", "", "HTTPS URL that receives webhook POSTs")
	eventsFlag := flags.String("events", "payment_intent.created,payment_intent.succeeded,payment_intent.failed,payment_intent.cancelled", "comma-separated payment event types")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *merchantID == "" {
		return errors.New("--merchant-id is required")
	}
	parsedURL, err := url.ParseRequestURI(strings.TrimSpace(*endpointURL))
	if err != nil || parsedURL.Scheme != "https" || parsedURL.Hostname() == "" || parsedURL.User != nil || parsedURL.Fragment != "" {
		return errors.New("--url must be a valid HTTPS URL without embedded credentials or a fragment")
	}
	allowed := map[string]bool{
		"payment_intent.created": true, "payment_intent.succeeded": true,
		"payment_intent.failed": true, "payment_intent.cancelled": true,
	}
	events := make([]string, 0)
	seen := make(map[string]bool)
	for event := range strings.SplitSeq(*eventsFlag, ",") {
		event = strings.TrimSpace(event)
		if !allowed[event] {
			return fmt.Errorf("unsupported event %q", event)
		}
		if !seen[event] {
			seen[event] = true
			events = append(events, event)
		}
	}
	if len(events) == 0 {
		return errors.New("at least one --events value is required")
	}
	masterKey, err := webhooksecret.ParseKey(os.Getenv("PGLEDGER_WEBHOOK_ENCRYPTION_KEY"))
	if err != nil {
		return err
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return fmt.Errorf("generate webhook signing secret: %w", err)
	}
	ciphertext, err := webhooksecret.Encrypt(masterKey, secret)
	if err != nil {
		return fmt.Errorf("encrypt webhook signing secret: %w", err)
	}
	secretText := base64.RawURLEncoding.EncodeToString(secret)
	var endpointID string
	err = pool.QueryRow(ctx, `
		INSERT INTO pgledger_webhook_endpoints (merchant_id, url, secret_ciphertext, event_types)
		VALUES ($1, $2, $3, $4)
		RETURNING id`, *merchantID, parsedURL.String(), ciphertext, events).Scan(&endpointID)
	if err != nil {
		return fmt.Errorf("create webhook endpoint: %w", err)
	}
	fmt.Printf("Webhook endpoint ID: %s\nSigning secret (shown once): %s\nSubscribed events: %s\n", endpointID, secretText, strings.Join(events, ", "))
	return nil
}

func revokeWebhook(ctx context.Context, pool *pgxpool.Pool, args []string) error {
	flags := flag.NewFlagSet("revoke-webhook", flag.ContinueOnError)
	endpointID := flags.String("endpoint-id", "", "webhook endpoint ID")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *endpointID == "" {
		return errors.New("--endpoint-id is required")
	}
	tag, err := pool.Exec(ctx, `UPDATE pgledger_webhook_endpoints SET revoked_at = now() WHERE id = $1 AND revoked_at IS NULL`, *endpointID)
	if err != nil {
		return fmt.Errorf("revoke webhook endpoint: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errors.New("active webhook endpoint ID was not found")
	}
	fmt.Printf("Revoked webhook endpoint %s\n", *endpointID)
	return nil
}

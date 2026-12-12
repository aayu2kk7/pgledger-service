// pgledger-admin provisions merchant-scoped API keys. Plaintext keys are
// printed once; only a SHA-256 digest is stored in PostgreSQL.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgr0ss/pgledger/internal/dburl"
	"github.com/pgr0ss/pgledger/internal/merchantkey"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	if len(os.Args) < 2 {
		return errors.New("usage: pgledger-admin create-merchant|create-key|revoke-key [flags]")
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
	default:
		return fmt.Errorf("unknown command %q; use create-merchant, create-key, or revoke-key", os.Args[1])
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
	defer tx.Rollback(ctx)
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

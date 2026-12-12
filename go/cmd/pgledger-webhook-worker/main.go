package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgr0ss/pgledger/internal/dburl"
	"github.com/pgr0ss/pgledger/internal/webhooksecret"
	"github.com/pgr0ss/pgledger/internal/webhookworker"
)

func main() {
	interval := flag.Duration("interval", time.Second, "poll interval when no webhook deliveries are ready")
	flag.Parse()
	if *interval <= 0 {
		log.Fatal("--interval must be positive")
	}
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		databaseURL = dburl.URL()
	}
	key, err := webhooksecret.ParseKey(os.Getenv("PGLEDGER_WEBHOOK_ENCRYPTION_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	db, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		log.Fatalf("connect to PostgreSQL: %v", err)
	}
	defer db.Close()
	if err := db.Ping(ctx); err != nil {
		log.Fatalf("ping PostgreSQL: %v", err)
	}
	log.Printf("pgledger webhook worker polling every %s", *interval)
	if err := webhookworker.New(db, key).Run(ctx, *interval); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}

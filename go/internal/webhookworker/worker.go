package webhookworker

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgr0ss/pgledger/internal/webhooksecret"
)

const maxAttempts = 8

type Worker struct {
	DB     *pgxpool.Pool
	Key    []byte
	Client *http.Client
}

type delivery struct {
	ID         string
	Attempt    int
	EventType  string
	URL        string
	Ciphertext []byte
	Payload    []byte
}

type deliveryFailure struct {
	status  int
	message string
}

func (e *deliveryFailure) Error() string { return e.message }

func New(db *pgxpool.Pool, key []byte) *Worker {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = safeDialContext
	return &Worker{
		DB:  db,
		Key: key,
		Client: &http.Client{
			Transport: transport,
			Timeout:   10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// Run drains ready work and then waits for the next poll. Multiple workers may
// run together; PostgreSQL row locks make each delivery claim exclusive.
func (w *Worker) Run(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		return errors.New("webhook worker interval must be positive")
	}
	for {
		worked, err := w.runOne(ctx)
		if err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("webhook worker: %v", err)
		}
		if worked {
			continue
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (w *Worker) runOne(ctx context.Context) (bool, error) {
	if _, err := w.DB.Exec(ctx, `
		UPDATE pgledger_webhook_deliveries AS deliveries
		SET status = 'failed', locked_at = NULL, last_error = 'webhook endpoint revoked'
	FROM pgledger_webhook_endpoints AS endpoints
	WHERE endpoints.id = deliveries.endpoint_id AND endpoints.revoked_at IS NOT NULL
	  AND deliveries.status IN ('pending', 'processing')`); err != nil {
		return false, err
	}
	var item delivery
	err := w.DB.QueryRow(ctx, `
		WITH picked AS (
			SELECT deliveries.id
			FROM pgledger_webhook_deliveries AS deliveries
			WHERE (deliveries.status = 'pending' AND deliveries.next_attempt_at <= now())
			   OR (deliveries.status = 'processing' AND deliveries.locked_at < now() - interval '2 minutes')
			ORDER BY deliveries.next_attempt_at, deliveries.created_at, deliveries.id
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE pgledger_webhook_deliveries AS deliveries
		SET status = 'processing', attempts = deliveries.attempts + 1, locked_at = now()
		FROM picked, pgledger_webhook_events AS events, pgledger_webhook_endpoints AS endpoints
		WHERE deliveries.id = picked.id
		  AND events.id = deliveries.event_id
		  AND endpoints.id = deliveries.endpoint_id
		  AND endpoints.revoked_at IS NULL
		RETURNING deliveries.id, deliveries.attempts, events.event_type, endpoints.url,
			endpoints.secret_ciphertext, events.payload::text`).Scan(
		&item.ID, &item.Attempt, &item.EventType, &item.URL, &item.Ciphertext, &item.Payload)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if err := w.deliver(ctx, item); err != nil {
		return true, w.recordFailure(ctx, item, err)
	}
	return true, nil
}

func (w *Worker) deliver(ctx context.Context, item delivery) error {
	secret, err := webhooksecret.Decrypt(w.Key, item.Ciphertext)
	if err != nil {
		return fmt.Errorf("decrypt endpoint secret: %w", err)
	}
	parsed, err := url.ParseRequestURI(item.URL)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" {
		return errors.New("stored webhook URL is invalid; endpoint requires HTTPS")
	}
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(timestamp + "."))
	_, _ = mac.Write(item.Payload)
	signature := hex.EncodeToString(mac.Sum(nil))

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, item.URL, bytes.NewReader(item.Payload))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "pgledger-webhooks/1.0")
	request.Header.Set("X-Pgledger-Event", item.EventType)
	request.Header.Set("X-Pgledger-Delivery", item.ID)
	request.Header.Set("X-Pgledger-Signature", "t="+timestamp+",v1="+signature)
	response, err := w.Client.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return &deliveryFailure{status: response.StatusCode, message: fmt.Sprintf("webhook returned HTTP %d", response.StatusCode)}
	}
	_, err = w.DB.Exec(ctx, `
		UPDATE pgledger_webhook_deliveries
		SET status = 'delivered', delivered_at = now(), http_status = $2,
			last_error = NULL, locked_at = NULL
		WHERE id = $1 AND status = 'processing'`, item.ID, response.StatusCode)
	return err
}

func (w *Worker) recordFailure(ctx context.Context, item delivery, cause error) error {
	message := strings.TrimSpace(cause.Error())
	if len(message) > 1000 {
		message = message[:1000]
	}
	status := "pending"
	var retryAt any
	var httpStatus any
	var responseFailure *deliveryFailure
	if errors.As(cause, &responseFailure) {
		httpStatus = responseFailure.status
	}
	if item.Attempt >= maxAttempts {
		status = "failed"
	} else {
		seconds := 1 << min(item.Attempt-1, 10)
		if seconds > 900 {
			seconds = 900
		}
		retryAt = time.Now().Add(time.Duration(seconds) * time.Second)
	}
	_, err := w.DB.Exec(ctx, `
		UPDATE pgledger_webhook_deliveries
		SET status = $2, next_attempt_at = COALESCE($3::timestamptz, next_attempt_at),
			http_status = $5, last_error = $4, locked_at = NULL
		WHERE id = $1 AND status = 'processing'`, item.ID, status, retryAt, message, httpStatus)
	if err != nil {
		return fmt.Errorf("delivery failed (%v), then could not save retry state: %w", cause, err)
	}
	return nil
}

func safeDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ip := net.ParseIP(host)
	var addresses []net.IPAddr
	if ip != nil {
		addresses = []net.IPAddr{{IP: ip}}
	} else {
		addresses, err = net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	for _, candidate := range addresses {
		if !isPublicAddress(candidate.IP) {
			continue
		}
		connection, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(candidate.IP.String(), port))
		if dialErr == nil {
			return connection, nil
		}
		err = dialErr
	}
	if err != nil {
		return nil, fmt.Errorf("no public webhook destination address available: %w", err)
	}
	return nil, errors.New("webhook destination resolved only to a non-public address")
}

func isPublicAddress(ip net.IP) bool {
	return ip != nil && ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() &&
		!ip.IsLinkLocalUnicast() && !ip.IsUnspecified()
}

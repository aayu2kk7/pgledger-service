package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgr0ss/pgledger/internal/merchantkey"
)

func validateServerConfig(requireAuth bool, username, password, databaseURL string) error {
	if (username == "") != (password == "") {
		return errors.New("PGLEDGER_HTTP_USER and PGLEDGER_HTTP_PASSWORD must be set together")
	}
	if requireAuth && username == "" {
		return errors.New("PGLEDGER_REQUIRE_AUTH=true requires PGLEDGER_HTTP_USER and PGLEDGER_HTTP_PASSWORD")
	}
	if requireAuth && databaseURL == "" {
		return errors.New("PGLEDGER_REQUIRE_AUTH=true requires an explicit DATABASE_URL")
	}
	if requireAuth && !databaseRequiresTLS(databaseURL) {
		return errors.New("protected deployments require DATABASE_URL with sslmode=require, verify-ca, or verify-full")
	}
	return nil
}

func databaseRequiresTLS(databaseURL string) bool {
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		return false
	}
	switch parsed.Query().Get("sslmode") {
	case "require", "verify-ca", "verify-full":
		return true
	default:
		return false
	}
}

func authMiddleware(next http.Handler, username, password string) http.Handler {
	if username == "" && password == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Merchant routes use scoped API keys and perform their own auth.
		if strings.HasPrefix(r.URL.Path, "/v1/merchant/") {
			next.ServeHTTP(w, r)
			return
		}
		providedUser, providedPassword, ok := r.BasicAuth()
		if !ok || subtle.ConstantTimeCompare([]byte(providedUser), []byte(username)) != 1 ||
			subtle.ConstantTimeCompare([]byte(providedPassword), []byte(password)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="pgledger", charset="UTF-8"`)
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

type merchantPrincipal struct {
	ID   string
	Role string
}

type merchantPrincipalKey struct{}

func merchantIDFromRequest(r *http.Request) (merchantPrincipal, bool) {
	principal, ok := r.Context().Value(merchantPrincipalKey{}).(merchantPrincipal)
	return principal, ok
}

func (s *server) merchantScopeID(r *http.Request) (string, error) {
	if principal, ok := merchantIDFromRequest(r); ok {
		return principal.ID, nil
	}
	var merchantID string
	err := s.db.QueryRow(r.Context(), `SELECT id FROM pgledger_merchants WHERE is_legacy`).Scan(&merchantID)
	return merchantID, err
}

func merchantAuthMiddleware(db *pgxpool.Pool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const prefix = "Bearer plmk_"
		header := r.Header.Get("Authorization")
		if !strings.HasPrefix(header, prefix) {
			writeError(w, http.StatusUnauthorized, "merchant API key required")
			return
		}
		keyParts := strings.SplitN(strings.TrimPrefix(header, "Bearer plmk_"), ".", 2)
		if len(keyParts) != 2 || keyParts[0] == "" || keyParts[1] == "" {
			writeError(w, http.StatusUnauthorized, "merchant API key required")
			return
		}

		keyHash := merchantkey.Hash(keyParts[1])
		var principal merchantPrincipal
		err := db.QueryRow(r.Context(), `
			SELECT keys.merchant_id, keys.role
			FROM pgledger_merchant_api_keys AS keys
			JOIN pgledger_merchants AS merchants ON merchants.id = keys.merchant_id
			WHERE keys.key_id = $1 AND keys.key_hash = $2
				AND keys.revoked_at IS NULL AND merchants.status = 'active'`,
			keyParts[0], keyHash[:]).Scan(&principal.ID, &principal.Role)
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusUnauthorized, "invalid merchant API key")
			return
		}
		if err != nil {
			writeDatabaseUnavailable(w, err)
			return
		}
		if r.Method == http.MethodPost && principal.Role != "merchant" {
			writeError(w, http.StatusForbidden, "merchant role required for this operation")
			return
		}
		ctx := context.WithValue(r.Context(), merchantPrincipalKey{}, principal)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

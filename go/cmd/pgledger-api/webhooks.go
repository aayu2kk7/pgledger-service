package main

import (
	"net/http"
	"time"
)

type webhookDeliveryView struct {
	ID              string     `json:"id"`
	EventID         string     `json:"event_id"`
	EventType       string     `json:"event_type"`
	PaymentIntentID string     `json:"payment_intent_id"`
	EndpointID      string     `json:"endpoint_id"`
	Status          string     `json:"status"`
	Attempts        int        `json:"attempts"`
	NextAttemptAt   *time.Time `json:"next_attempt_at,omitempty"`
	HTTPStatus      *int       `json:"http_status,omitempty"`
	LastError       *string    `json:"last_error,omitempty"`
	DeliveredAt     *time.Time `json:"delivered_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
}

func (s *server) getMerchantWebhookDeliveries(w http.ResponseWriter, r *http.Request) {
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
		SELECT deliveries.id, events.id, events.event_type, events.payment_intent_id,
			endpoints.id, deliveries.status, deliveries.attempts, deliveries.next_attempt_at,
			deliveries.http_status, deliveries.last_error, deliveries.delivered_at, deliveries.created_at
		FROM pgledger_webhook_deliveries AS deliveries
		JOIN pgledger_webhook_events AS events ON events.id = deliveries.event_id
		JOIN pgledger_webhook_endpoints AS endpoints ON endpoints.id = deliveries.endpoint_id
		WHERE events.merchant_id = $1
		ORDER BY deliveries.created_at DESC, deliveries.id DESC
		LIMIT $2 OFFSET $3`, principal.ID, limit, offset)
	if err != nil {
		writeDatabaseUnavailable(w, err)
		return
	}
	defer rows.Close()
	results := make([]webhookDeliveryView, 0)
	for rows.Next() {
		var item webhookDeliveryView
		if err := rows.Scan(&item.ID, &item.EventID, &item.EventType, &item.PaymentIntentID,
			&item.EndpointID, &item.Status, &item.Attempts, &item.NextAttemptAt,
			&item.HTTPStatus, &item.LastError, &item.DeliveredAt, &item.CreatedAt); err != nil {
			writeDatabaseUnavailable(w, err)
			return
		}
		results = append(results, item)
	}
	if err := rows.Err(); err != nil {
		writeDatabaseUnavailable(w, err)
		return
	}
	writeJSON(w, http.StatusOK, results)
}

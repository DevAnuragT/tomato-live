package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
)

func (a *App) Orders(r chi.Router) {
	r.Post("/api/eval/actors", a.seed)
	r.Post("/api/payments/webhook", a.webhook)
	r.With(a.Auth).Post("/api/orders", a.createOrder)
	r.With(a.Auth).Get("/api/orders/{id}", a.readOrder)
	r.With(a.Auth).Post("/api/orders/{id}/status", a.transition)
}

type orderView struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	Total      int64  `json:"total"`
	Payment    string `json:"payment_status"`
	Restaurant string `json:"restaurant_id"`
	Rider      string `json:"rider_id,omitempty"`
	customer   string
	Route      []stop `json:"route,omitempty"`
	Version    int64  `json:"route_version,omitempty"`
	Risk       bool   `json:"late_risk,omitempty"`
}

const orderSelect = `SELECT o.id,o.status,o.total,o.payment_status,o.restaurant_id,o.customer_id,
 COALESCE((SELECT rider_id::text FROM assignments WHERE order_id=o.id AND state IN ('ACTIVE','DELIVERED') LIMIT 1),'')
 FROM orders o WHERE o.id=$1`

func (o *orderView) read(row pgx.Row) error {
	return row.Scan(&o.ID, &o.Status, &o.Total, &o.Payment, &o.Restaurant, &o.customer, &o.Rider)
}

func orderDenied() error { return fail(403, "FORBIDDEN", "Not authorized for this order") }

func (o orderView) visibleTo(actor Actor) bool {
	switch actor.Role {
	case "admin":
		return true
	case "restaurant":
		return o.Restaurant == actor.ID
	case "customer":
		return o.customer == actor.ID
	case "rider":
		return o.Rider == actor.ID
	}
	return false
}

func (a *App) readOrder(w http.ResponseWriter, r *http.Request) {
	id := param(r, "id")
	if id == "" {
		reject(w, r, fail(400, "INVALID_ID", "Invalid order ID"))
		return
	}
	var o orderView
	if err := o.read(a.DB.QueryRow(r.Context(), orderSelect, id)); err != nil {
		reject(w, r, err)
		return
	}
	if !o.visibleTo(current(r)) {
		reject(w, r, orderDenied())
		return
	}
	// Recheck active ownership together with the route to fence reassignment.
	if current(r).Role == "rider" && (o.Status == "READY" || o.Status == "PICKED_UP") {
		err := a.DB.QueryRow(r.Context(), `SELECT r.route,r.route_version,b.late_risk
        FROM assignments a JOIN riders r ON r.id=a.rider_id JOIN budgets b ON b.order_id=a.order_id
        WHERE a.order_id=$1 AND a.rider_id=$2 AND a.state='ACTIVE'`, id, current(r).ID).Scan(&o.Route, &o.Version, &o.Risk)
		if err != nil {
			reject(w, r, err)
			return
		}
	}
	send(w, 200, o)
}

func (a *App) createOrder(w http.ResponseWriter, r *http.Request) {
	actor := current(r)
	if actor.Role != "customer" {
		reject(w, r, orderDenied())
		return
	}
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" || len(key) > 256 {
		reject(w, r, fail(400, "INVALID_KEY", "Supply a 1–256 byte Idempotency-Key"))
		return
	}
	var req struct {
		Restaurant  string      `json:"restaurant_id"`
		Total       int64       `json:"total"`
		Promised    *time.Time  `json:"promised_at,omitempty"`
		Destination *orderPoint `json:"delivery_location"`
	}
	if err := decode(r, &req); err != nil {
		reject(w, r, err)
		return
	}
	req.Restaurant = strings.ToLower(req.Restaurant)
	if !validID(req.Restaurant) || req.Total < 1 || req.Total > 1000000000 || req.Destination != nil && !req.Destination.valid() {
		reject(w, r, fail(400, "INVALID_ORDER", "Invalid restaurant_id, total or delivery_location"))
		return
	}
	if req.Promised != nil {
		d := req.Promised.UTC()
		if d.Year() < 1970 || d.Year() > 9999 {
			reject(w, r, fail(400, "INVALID_DATE", "Invalid promised_at"))
			return
		}
		req.Promised = &d
	}
	ctx := r.Context()
	var customerPoint Point
	if err := a.DB.QueryRow(ctx, "SELECT lat,lng FROM actors WHERE id=$1 AND role='customer'", actor.ID).Scan(&customerPoint.Lat, &customerPoint.Lng); err != nil {
		reject(w, r, err)
		return
	}
	if req.Destination == nil {
		req.Destination = &orderPoint{&customerPoint.Lat, &customerPoint.Lng}
	}
	destination := *req.Destination
	canonical, _ := json.Marshal(req)
	hash := fmt.Sprintf("%x", sha256.Sum256(canonical))
	// Pre-migration requests with an omitted destination hashed a null.
	req.Destination = nil
	legacy, _ := json.Marshal(req)
	legacyHash := fmt.Sprintf("%x", sha256.Sum256(legacy))
	var o orderView
	var created bool
	err := a.transaction(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO orders(customer_id,restaurant_id,total,pickup_lat,pickup_lng,dropoff_lat,dropoff_lng,idempotency_key,request_hash,promised_at)
 SELECT c.id,s.id,$3,s.lat,s.lng,COALESCE($4,c.lat),COALESCE($5,c.lng),$6,$7,$8
 FROM actors c,actors s WHERE c.id=$1 AND c.role='customer' AND s.id=$2 AND s.role='restaurant'
 ON CONFLICT(customer_id,idempotency_key) DO NOTHING`, actor.ID, req.Restaurant, req.Total, destination.Lat, destination.Lng, key, hash, req.Promised)
		if err != nil {
			return err
		}
		created = tag.RowsAffected() == 1
		// A fresh READ COMMITTED snapshot sees any concurrently committed winner.
		var saved string
		var drop Point
		if err := tx.QueryRow(ctx, "SELECT id,request_hash,dropoff_lat,dropoff_lng FROM orders WHERE customer_id=$1 AND idempotency_key=$2", actor.ID, key).Scan(&o.ID, &saved, &drop.Lat, &drop.Lng); err != nil {
			return err
		}
		if saved != hash && !(saved == legacyHash && drop.Lat == *destination.Lat && drop.Lng == *destination.Lng) {
			return fail(409, "KEY_REUSED", "Idempotency key already used with another payload")
		}
		return o.read(tx.QueryRow(ctx, orderSelect, o.ID))
	})
	if err != nil {
		reject(w, r, err)
		return
	}
	if created {
		send(w, 201, o)
	} else {
		send(w, 200, o)
	}
}

func (o orderView) authorize(actor Actor, next string) error {
	if !o.visibleTo(actor) {
		return orderDenied()
	}
	switch next {
	case "ACCEPTED", "READY":
		if actor.Role != "restaurant" {
			return orderDenied()
		}
	case "PICKED_UP", "DELIVERED":
		if actor.Role != "rider" {
			return orderDenied()
		}
	case "CANCELLED":
		if actor.Role == "rider" || actor.Role == "customer" && o.Status != "PLACED" && o.Status != "CANCELLED" {
			return orderDenied()
		}
		if o.Status == "PICKED_UP" || o.Status == "DELIVERED" {
			return fail(409, "TOO_LATE", "Cancellation closes at pickup")
		}
		return nil
	default:
		return fail(400, "INVALID_STATUS", "Unknown transition target")
	}
	if next == o.Status {
		return nil
	}
	if map[string]string{"PLACED": "ACCEPTED", "ACCEPTED": "READY", "READY": "PICKED_UP", "PICKED_UP": "DELIVERED"}[o.Status] != next {
		return fail(409, "INVALID_TRANSITION", "Illegal order transition")
	}
	if o.Payment != "PAID" {
		return fail(409, "PAYMENT_REQUIRED", "Payment has not succeeded")
	}
	return nil
}

func (a *App) transition(w http.ResponseWriter, r *http.Request) {
	var req struct{ Status string }
	if err := decode(r, &req); err != nil {
		reject(w, r, err)
		return
	}
	id := param(r, "id")
	if id == "" {
		reject(w, r, fail(400, "INVALID_ID", "Invalid order ID"))
		return
	}
	ctx := r.Context()
	actor := current(r)
	var o orderView
	err := a.transaction(ctx, func(tx pgx.Tx) error {
		// Lock first, then read assignment ownership in a fresh snapshot.
		if err := tx.QueryRow(ctx, "SELECT id FROM orders WHERE id=$1 FOR UPDATE", id).Scan(&o.ID); err != nil {
			return err
		}
		if err := o.read(tx.QueryRow(ctx, orderSelect, id)); err != nil {
			return err
		}
		if err := o.authorize(actor, req.Status); err != nil {
			return err
		}
		if o.Status == req.Status {
			return nil
		}
		if err := applyTransition(ctx, tx, id, req.Status, actor); err != nil {
			return err
		}
		return o.read(tx.QueryRow(ctx, orderSelect, id))
	})
	if err != nil {
		reject(w, r, err)
		return
	}
	send(w, 200, o)
}

func applyTransition(ctx context.Context, tx pgx.Tx, id, next string, actor Actor) error {
	switch next {
	case "READY":
		if err := enqueue(ctx, tx, id); err != nil {
			return err
		}
	case "CANCELLED", "PICKED_UP", "DELIVERED":
		if err := finish(ctx, tx, id, next, actor); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE orders SET status=$2, updated_at=clock_timestamp(),
 ready_at=CASE WHEN $2='READY' THEN clock_timestamp() ELSE ready_at END,
 payment_status=CASE WHEN $2='CANCELLED' AND payment_status='PAID' THEN 'REFUND_PENDING' ELSE payment_status END
 WHERE id=$1`, id, next)
	return err
}

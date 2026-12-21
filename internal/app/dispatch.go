package app

import (
	"context"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"net/http"
)

func (a *App) Dispatch(r chi.Router) {
	r.Group(func(r chi.Router) {
		r.Use(a.Auth, ownRider)
		locations := locationIngest{App: a, slots: make(chan struct{}, 8)}
		r.Post("/api/riders/{id}/location", locations.handle)
		r.Get("/api/riders/{id}/offers", a.inbox)
		r.Post("/api/riders/{id}/offers/{offerId}/accept", a.acceptOffer)
	})
}
func ownRider(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if current(r).Role != "rider" || current(r).ID != param(r, "id") {
			reject(w, r, fail(403, "FORBIDDEN", "Rider identity required"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

type offerView struct {
	Offer string `json:"offer_id"`
	Order string `json:"order_id"`
}

func (a *App) inbox(w http.ResponseWriter, r *http.Request) {
	rows, err := a.DB.Query(r.Context(), `SELECT o.id,o.order_id FROM offers o JOIN riders r ON r.id=o.rider_id
 WHERE o.rider_id=$1 AND o.status='PENDING' AND o.expires_at>statement_timestamp()
 AND r.last_seen_at>statement_timestamp()-interval '60 seconds' ORDER BY o.created_at`, current(r).ID)
	if err != nil {
		reject(w, r, err)
		return
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[offerView])
	if err != nil {
		reject(w, r, err)
		return
	}
	if items == nil {
		items = []offerView{}
	}
	send(w, 200, map[string]any{"offers": items})
}

func (a *App) acceptOffer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rider, offer := current(r).ID, param(r, "offerId")
	if offer == "" {
		reject(w, r, fail(400, "INVALID_OFFER", "Invalid offer ID"))
		return
	}
	var order string
	err := a.transaction(ctx, func(tx pgx.Tx) error {
		var status, state string
		if err := tx.QueryRow(ctx, `SELECT o.id,o.status FROM orders o JOIN offers f ON o.id=f.order_id
 WHERE f.id=$1 AND f.rider_id=$2 FOR UPDATE OF o`, offer, rider).Scan(&order, &status); err != nil {
			return err
		}
		if err := lockRider(ctx, tx, rider); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "SELECT status FROM offers WHERE id=$1 FOR UPDATE", offer).Scan(&state); err != nil {
			return err
		}
		if state == "ACCEPTED" {
			var revoked bool
			if err := tx.QueryRow(ctx, "SELECT state IN ('REVOKED','CANCELLED') FROM assignments WHERE offer_id=$1", offer).Scan(&revoked); err != nil {
				return err
			}
			if !revoked {
				return nil
			}
		}
		if state == "EXPIRED" {
			return fail(409, "OFFER_EXPIRED", "The offer has expired")
		}
		if state != "PENDING" || status != "READY" {
			return fail(409, "NOT_PENDING", "Offer no longer pending")
		}
		// Check the clock after all three locks, even when expiry processing is delayed.
		tag, err := tx.Exec(ctx, `UPDATE offers SET status='ACCEPTED' WHERE id=$1 AND expires_at>clock_timestamp()`, offer)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fail(409, "OFFER_EXPIRED", "The offer has expired")
		}
		tag, err = tx.Exec(ctx, `UPDATE riders SET active_count=active_count+1,reserved_count=reserved_count-1 
 WHERE id=$1 AND reserved_count>0 AND last_seen_at>clock_timestamp()-interval '60 seconds'`, rider)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fail(409, "UNAVAILABLE", "No live reservation")
		}
		if _, err = tx.Exec(ctx, "INSERT INTO assignments(order_id,rider_id,offer_id) VALUES($1,$2,$3)", order, rider, offer); err != nil {
			return err
		}
		if err = plan(ctx, tx, rider, order); err != nil {
			return err
		}
		return clearJob(ctx, tx, order)
	})
	if err != nil {
		reject(w, r, err)
		return
	}
	send(w, 200, offerView{offer, order})
}

func lockRider(ctx context.Context, tx pgx.Tx, id string) error {
	var n int
	return tx.QueryRow(ctx, "SELECT 1 FROM riders WHERE id=$1 FOR UPDATE", id).Scan(&n)
}

// Called under the order lock. No rider state is mutated until we hold its lock too.
func finish(ctx context.Context, tx pgx.Tx, id, status string, actor Actor) error {
	var rider string
	err := tx.QueryRow(ctx, "SELECT rider_id FROM assignments WHERE order_id=$1 AND state='ACTIVE'", id).Scan(&rider)
	if errors.Is(err, pgx.ErrNoRows) && status == "CANCELLED" {
		err = tx.QueryRow(ctx, "SELECT rider_id FROM offers WHERE order_id=$1 AND status='PENDING'", id).Scan(&rider)
		if err == nil {
			if err = lockRider(ctx, tx, rider); err != nil {
				return err
			}
			if err = releaseOffer(ctx, tx, id, rider, status); err != nil {
				return err
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return clearJob(ctx, tx, id)
	}
	if err != nil {
		return err
	}
	if status != "CANCELLED" && actor.ID != rider {
		return fail(403, "NOT_ASSIGNED", "Assigned rider required")
	}
	if err = lockRider(ctx, tx, rider); err != nil {
		return err
	}
	if status != "CANCELLED" {
		live, err := online(ctx, tx, rider)
		if err != nil {
			return err
		}
		if !live {
			return fail(409, "RIDER_OFFLINE", "Send a fresh location first")
		}
	}
	if status == "PICKED_UP" {
		return removeStops(ctx, tx, rider, id, true)
	}
	return releaseAssignment(ctx, tx, id, rider, status)
}
func online(ctx context.Context, tx pgx.Tx, rider string) (bool, error) {
	var live bool
	err := tx.QueryRow(ctx, "SELECT last_seen_at>clock_timestamp()-interval '60 seconds' FROM riders WHERE id=$1", rider).Scan(&live)
	return live, err
}

func releaseAssignment(ctx context.Context, tx pgx.Tx, id, rider, status string) error {
	_, err := tx.Exec(ctx, `WITH ended AS (
 UPDATE assignments SET state=$3,ended_at=clock_timestamp() WHERE order_id=$1 AND rider_id=$2 AND state='ACTIVE' RETURNING rider_id)
 UPDATE riders SET active_count=active_count-1 FROM ended WHERE id=ended.rider_id`, id, rider, status)
	if err != nil {
		return err
	}
	if err = removeStops(ctx, tx, rider, id, false); err != nil {
		return err
	}
	return wake(ctx, tx, rider)
}
func releaseOffer(ctx context.Context, tx pgx.Tx, id, rider, status string) error {
	_, err := tx.Exec(ctx, `WITH ended AS (
 UPDATE offers SET status=$3 WHERE order_id=$1 AND rider_id=$2 AND status='PENDING' RETURNING rider_id)
 UPDATE riders SET reserved_count=reserved_count-1 FROM ended WHERE id=ended.rider_id`, id, rider, status)
	if err != nil {
		return err
	}
	return wake(ctx, tx, rider)
}

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
)

func (a *App) Realtime(r chi.Router) {
	r.With(a.Auth).Get("/api/orders/{id}/track", a.track)
	r.With(a.Auth).Post("/api/support/ask", a.ask)
	r.With(a.Auth).Get("/api/admin/orders/{id}/delay", a.delay)
}

type snapshot struct {
	ID                                        string     `json:"order_id"`
	Status                                    string     `json:"status"`
	Rider                                     *string    `json:"rider_id"`
	Location                                  *Point     `json:"location"`
	Seen                                      *time.Time `json:"last_seen"`
	Stale                                     bool       `json:"stale"`
	ETA                                       *int       `json:"eta_seconds"`
	Version                                   int64      `json:"version"`
	Heartbeat                                 int64      `json:"heartbeat_version"`
	Route                                     int64      `json:"route_version"`
	At                                        time.Time  `json:"as_of"`
	paid, overdue, waiting, timedOut, pending bool
}

// A single MVCC read binds the rider and journal cursor to the authorized order.
// Never consult the rider's later location independently of the assignment.
func (a *App) readSnapshot(ctx context.Context, actor Actor, id string) (snapshot, error) {
	var s snapshot
	if !validID(id) {
		return s, fail(400, "INVALID_ORDER", "Invalid order ID")
	}
	if actor.Role != "customer" && actor.Role != "admin" {
		return s, fail(403, "FORBIDDEN", "Access denied")
	}
	var p Point
	err := a.DB.QueryRow(ctx, `
 SELECT o.id,o.status,r.id,coalesce(r.lat,0),coalesce(r.lng,0),r.last_seen_at,
 coalesce(r.last_seen_at<=statement_timestamp()-interval '60 seconds',false),
 coalesce((select max(id) from events where order_id=o.id),0),
 coalesce(r.heartbeat_version,0),coalesce(r.route_version,0),statement_timestamp(),
 o.payment_status='PAID',coalesce(o.promised_at<statement_timestamp(),false),
 exists(select 1 from jobs where order_id=o.id and attempts>0),
 exists(select 1 from offers where order_id=o.id and status='EXPIRED'),
 exists(select 1 from offers where order_id=o.id and status='PENDING' and expires_at>statement_timestamp())
 FROM orders o LEFT JOIN assignments x ON x.order_id=o.id AND x.state='ACTIVE'
 LEFT JOIN riders r ON r.id=x.rider_id
 WHERE o.id=$1 AND (o.customer_id=$2 OR $3)`, id, actor.ID, actor.Role == "admin").Scan(&s.ID, &s.Status, &s.Rider, &p.Lat, &p.Lng, &s.Seen, &s.Stale, &s.Version, &s.Heartbeat, &s.Route, &s.At, &s.paid, &s.overdue, &s.waiting, &s.timedOut, &s.pending)
	if s.Rider != nil {
		s.Location = &p
	}
	return s, err
}

func (a *App) addETA(ctx context.Context, s *snapshot) {
	if s.Rider != nil && !s.Stale {
		if secs, err := a.ETA(ctx, *s.Rider, s.ID); err == nil && secs > 0 {
			s.ETA = &secs
		}
	}
}

var streams = make(chan struct{}, 512)

func (a *App) track(w http.ResponseWriter, r *http.Request) {
	ctx, actor, id := r.Context(), current(r), param(r, "id")
	s, err := a.readSnapshot(ctx, actor, id)
	if err != nil {
		reject(w, r, err)
		return
	}
	select {
	case streams <- struct{}{}:
		defer func() { <-streams }()
	default:
		reject(w, r, fail(503, "BUSY", "Tracking at capacity"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "private, no-store, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	defer rc.SetWriteDeadline(time.Time{})
	write := func(frame string) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(4 * time.Second))
		_, err := fmt.Fprint(w, frame)
		return err == nil && rc.Flush() == nil
	}
	emit := func(name string, version int64, data any) bool {
		b, err := json.Marshal(data)
		return err == nil && write(fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", version, name, b))
	}
	a.addETA(ctx, &s)
	if !emit("snapshot", s.Version, s) {
		return
	}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	keep := time.NewTicker(15 * time.Second)
	defer keep.Stop()
	// Reconnect always starts at the latest snapshot. Coalesce pings but catch
	// up intervening durable transitions without holding a DB connection on write.
	for s.Status != "DELIVERED" && s.Status != "CANCELLED" {
		select {
		case <-ctx.Done():
			return
		case <-keep.C:
			if !write(": heartbeat\n\n") {
				return
			}
		case <-tick.C:
			next, err := a.readSnapshot(ctx, actor, id)
			if err != nil {
				return
			}
			if next.Version == s.Version && next.Heartbeat == s.Heartbeat && next.Route == s.Route && next.Stale == s.Stale {
				continue
			}
			if next.Version > s.Version+1 {
				var history [][]byte
				rows, err := a.DB.Query(ctx, `select json_build_object('version',id,'order_id',order_id,'status',status,'kind',kind,'as_of',occurred_at) from events where order_id=$1 and id>$2 and id<$3 order by id limit 65`, id, s.Version, next.Version)
				if err != nil {
					return
				}
				for rows.Next() {
					var b []byte
					if rows.Scan(&b) != nil {
						rows.Close()
						return
					}
					history = append(history, b)
				}
				if rows.Err() != nil {
					return
				}
				if len(history) <= 64 {
					for _, entry := range history {
						if !write("event: transition\ndata: " + string(entry) + "\n\n") {
							return
						}
					}
				}
			}
			a.addETA(ctx, &next)
			if !emit("update", next.Version, next) {
				return
			}
			s = next
		}
	}
}

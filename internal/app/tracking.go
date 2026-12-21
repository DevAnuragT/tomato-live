package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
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
	latePrep, lateDelivery                    bool
	path                                      []stop
	speed                                     float64
	previous                                  int64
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
 coalesce(r.route,'[]'),coalesce(r.speed_kmh,25),
 coalesce((select id from events where order_id=o.id order by id desc offset 1 limit 1),0),
 coalesce(r.last_seen_at<=statement_timestamp()-interval '60 seconds',false),
 coalesce((select max(id) from events where order_id=o.id),0),
 coalesce(r.heartbeat_version,0),coalesce(r.route_version,0),statement_timestamp(),
 o.payment_status='PAID',coalesce(o.promised_at<statement_timestamp(),false),
 coalesce(o.promised_at>=o.created_at AND o.promised_at<least(o.ready_at,statement_timestamp()),false),
 exists(select from events e where e.order_id=o.id and e.kind='order' and e.status='PICKED_UP'
        and e.occurred_at<=o.promised_at and e.occurred_at>=x.assigned_at),
 exists(select 1 from jobs where order_id=o.id and attempts>0),
 exists(select 1 from offers where order_id=o.id and status='EXPIRED'),
 exists(select 1 from offers where order_id=o.id and status='PENDING' and expires_at>statement_timestamp())
 FROM orders o LEFT JOIN assignments x ON x.order_id=o.id AND x.state='ACTIVE'
 LEFT JOIN riders r ON r.id=x.rider_id
 WHERE o.id=$1 AND (o.customer_id=$2 OR $3)`, id, actor.ID, actor.Role == "admin").Scan(&s.ID, &s.Status, &s.Rider, &p.Lat, &p.Lng, &s.Seen, &s.path, &s.speed, &s.previous, &s.Stale, &s.Version, &s.Heartbeat, &s.Route, &s.At, &s.paid, &s.overdue, &s.latePrep, &s.lateDelivery, &s.waiting, &s.timedOut, &s.pending)
	if s.Rider != nil {
		s.Location = &p
	}
	return s, err
}

func (a *App) addETA(ctx context.Context, s *snapshot) {
	if s.Rider != nil && !s.Stale {
		if secs, err := a.etaFor(ctx, *s.Location, s.path, s.speed, s.ID); err == nil && secs > 0 {
			s.ETA = &secs
		}
	}
}

const actorStreamLimit = 8

var streams = struct {
	sync.Mutex
	total   int
	byActor map[string]int
}{byActor: make(map[string]int)}

func reserveStream(id string) error {
	streams.Lock()
	defer streams.Unlock()
	if streams.byActor[id] >= actorStreamLimit {
		return fail(429, "STREAM_LIMIT", "Close a tracking connection before opening another")
	}
	if streams.total >= 512 {
		return fail(503, "BUSY", "Tracking at capacity")
	}
	streams.byActor[id]++
	streams.total++
	return nil
}

func releaseStream(id string) {
	streams.Lock()
	defer streams.Unlock()
	streams.total--
	streams.byActor[id]--
	if streams.byActor[id] == 0 {
		delete(streams.byActor, id)
	}
}

func (a *App) track(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Hour)
	defer cancel()
	actor, id := current(r), param(r, "id")
	s, err := a.readSnapshot(ctx, actor, id)
	if err != nil {
		reject(w, r, err)
		return
	}
	if err := reserveStream(actor.ID); err != nil {
		w.Header().Set("Retry-After", "5")
		reject(w, r, err)
		return
	}
	defer releaseStream(actor.ID)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "private, no-store, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	defer rc.SetWriteDeadline(time.Time{})
	write := func(frame string) bool {
		if ctx.Err() != nil {
			return false
		}
		if _, err := a.Authenticate(r); err != nil {
			return false
		}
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
	updates, unsubscribe := a.subscribe(id)
	defer unsubscribe()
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
		case version := <-updates:
			if _, err := a.Authenticate(r); err != nil {
				return
			}
			if version == s.cursor() {
				continue
			}
			next, err := a.readSnapshot(ctx, actor, id)
			if err != nil {
				return
			}
			if next.Version == s.Version && next.Heartbeat == s.Heartbeat && next.Route == s.Route && next.Stale == s.Stale {
				continue
			}
			if next.previous > s.Version {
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

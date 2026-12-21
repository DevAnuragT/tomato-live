package app

import (
	"context"
	"sync"
	"time"
)

// One lightweight version query per process per tick, regardless of viewer
// count. Only changed orders need a full ownership-checked snapshot.
type cursor struct {
	event, heartbeat, route int64
	stale                   bool
}

func (s snapshot) cursor() cursor { return cursor{s.Version, s.Heartbeat, s.Route, s.Stale} }

type watchSet struct {
	sync.Mutex
	watchers map[string]map[chan cursor]struct{}
	running  bool
}

func (a *App) subscribe(id string) (<-chan cursor, func()) {
	w := &a.watches
	w.Lock()
	defer w.Unlock()
	if w.watchers == nil {
		w.watchers = make(map[string]map[chan cursor]struct{})
	}
	if w.watchers[id] == nil {
		w.watchers[id] = make(map[chan cursor]struct{})
	}
	ch := make(chan cursor, 1)
	w.watchers[id][ch] = struct{}{}
	if !w.running {
		w.running = true
		go a.pollVersions()
	}
	return ch, func() {
		w.Lock()
		defer w.Unlock()
		delete(w.watchers[id], ch)
		if len(w.watchers[id]) == 0 {
			delete(w.watchers, id)
		}
	}
}

func (a *App) pollVersions() {
	w := &a.watches
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for range tick.C {
		w.Lock()
		if len(w.watchers) == 0 {
			w.running = false
			w.Unlock()
			return
		}
		ids := make([]string, 0, len(w.watchers))
		for id := range w.watchers {
			ids = append(ids, id)
		}
		w.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		versions, err := a.versions(ctx, ids)
		cancel()
		w.Lock()
		for _, id := range ids {
			v, found := versions[id]
			for ch := range w.watchers[id] {
				// A missing order or failed poll forces an authenticated resync.
				if err != nil || !found {
					v.event = -1
				}
				select {
				case ch <- v:
				default:
				}
			}
		}
		w.Unlock()
	}
}

func (a *App) versions(ctx context.Context, ids []string) (map[string]cursor, error) {
	rows, err := a.DB.Query(ctx, `SELECT o.id,
 coalesce((SELECT max(id) FROM events WHERE order_id=o.id),0),
 coalesce(r.heartbeat_version,0),coalesce(r.route_version,0),
 coalesce(r.last_seen_at<=statement_timestamp()-interval '60 seconds',false)
 FROM orders o LEFT JOIN assignments x ON x.order_id=o.id AND x.state='ACTIVE'
 LEFT JOIN riders r ON r.id=x.rider_id WHERE o.id=ANY($1::uuid[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]cursor, len(ids))
	for rows.Next() {
		var id string
		var v cursor
		if err = rows.Scan(&id, &v.event, &v.heartbeat, &v.route, &v.stale); err != nil {
			return nil, err
		}
		result[id] = v
	}
	return result, rows.Err()
}

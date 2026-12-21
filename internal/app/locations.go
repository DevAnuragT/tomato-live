package app

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
	"math"
	"net/http"
	"time"
)

//go:embed heartbeat.sql
var heartbeatSQL string

func pingTime(raw json.RawMessage) (*time.Time, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var t time.Time
	if json.Unmarshal(raw, &t) == nil {
		return &t, nil
	}
	var n int64
	if json.Unmarshal(raw, &n) != nil {
		return nil, fail(400, "INVALID_TIME", "Use RFC3339, Unix seconds or milliseconds")
	}
	if n > 1e11 {
		t = time.UnixMilli(n)
	} else {
		t = time.Unix(n, 0)
	}
	if t.Year() < 1970 || t.Year() > 9999 {
		return nil, fail(400, "INVALID_TIME", "Invalid timestamp")
	}
	return &t, nil
}

type geoPoint struct {
	ID       string
	Lat, Lng float64
	Seen     time.Time
}

type locationIngest struct {
	*App
	slots chan struct{}
}

// Bound concurrent database work, never coalesce pings. Release the slot
// immediately after the authoritative write, before Redis or response I/O.
func (a *locationIngest) persist(ctx context.Context, p *geoPoint, speed *float64, client *time.Time) error {
	select {
	case a.slots <- struct{}{}:
		defer func() { <-a.slots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	return a.DB.QueryRow(ctx, heartbeatSQL, p.ID, p.Lat, p.Lng, speed, client).Scan(&p.Seen, nil)
}

func (a *locationIngest) handle(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Lat, Lng, Speed *float64
		Timestamp       json.RawMessage
	}
	if err := decode(r, &in); err != nil {
		reject(w, r, err)
		return
	}
	if in.Lat == nil || in.Lng == nil || math.Abs(*in.Lat) > 85.05 || math.Abs(*in.Lng) > 180 || in.Speed != nil && *in.Speed < 0 {
		reject(w, r, fail(400, "INVALID_POSITION", "Invalid coordinates or speed"))
		return
	}
	client, err := pingTime(in.Timestamp)
	if err != nil {
		reject(w, r, err)
		return
	}
	p := geoPoint{ID: current(r).ID, Lat: *in.Lat, Lng: *in.Lng}
	ctx := r.Context()
	var speed *float64
	if in.Speed != nil {
		kmh := min(*in.Speed, 100) * 3.6
		speed = &kmh
	}
	err = a.persist(ctx, &p, speed, client)
	if errors.Is(err, pgx.ErrNoRows) {
		err = fail(409, "STALE_LOCATION", "Use a new, current timestamp")
	}
	if err != nil {
		reject(w, r, err)
		return
	}
	a.cacheGeo(ctx, []geoPoint{p})
	send(w, 200, map[string]any{"last_seen_at": p.Seen})
}

// Fence out-of-order Redis writes by the authoritative server timestamp.
const indexPoint = `
local seen=redis.call('ZSCORE',KEYS[1],ARGV[1])
if not seen or tonumber(seen)<=tonumber(ARGV[2]) then
 redis.call('GEOADD',KEYS[2],ARGV[3],ARGV[4],ARGV[1])
 redis.call('ZADD',KEYS[1],ARGV[2],ARGV[1])
end
return 1`

var geoKeys = []string{"tomato:seen", "tomato:geo"}

func (a *App) cacheGeo(ctx context.Context, points []geoPoint) {
	ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	_, _ = a.Redis.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for _, p := range points {
			pipe.Eval(ctx, indexPoint, geoKeys, p.ID, p.Seen.UnixMicro(), p.Lng, p.Lat)
		}
		return nil
	})
}

func (a *App) reconcileGeo(ctx context.Context) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	cursor := "00000000-0000-0000-0000-000000000000"
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		rows, err := a.DB.Query(ctx, "SELECT id,lat,lng,last_seen_at FROM riders WHERE id>$1 AND last_seen_at>statement_timestamp()-interval '60 seconds' ORDER BY id LIMIT 512", cursor)
		if err != nil {
			continue
		}
		points, err := pgx.CollectRows(rows, pgx.RowToStructByPos[geoPoint])
		if err != nil {
			continue
		}
		a.cacheGeo(ctx, points)
		if len(points) < 512 {
			cursor = "00000000-0000-0000-0000-000000000000"
		} else {
			cursor = points[511].ID
		}
		a.Redis.Eval(ctx, `local cutoff=tonumber(redis.call('TIME')[1])-60
 local old=redis.call('ZRANGEBYSCORE',KEYS[1],'-inf',cutoff*1000000,'LIMIT',0,512)
 for _,id in ipairs(old) do redis.call('ZREM',KEYS[1],id) redis.call('ZREM',KEYS[2],id) end
 return #old`, geoKeys)
	}
}

package app

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
	"math"
	"net/http"
	"time"
)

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

func (a *App) location(w http.ResponseWriter, r *http.Request) {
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
	err = a.transaction(ctx, func(tx pgx.Tx) error {
		var prevLat, prevLng, speed float64
		var seen time.Time
		if err := tx.QueryRow(ctx, "SELECT lat,lng,speed_kmh,last_seen_at FROM riders WHERE id=$1 FOR UPDATE", p.ID).Scan(&prevLat, &prevLng, &speed, &seen); err != nil {
			return err
		}
		// Server receipt determines freshness. Optional timestamp fences replay.
		var elapsed float64
		if err := tx.QueryRow(ctx, "SELECT extract(epoch from clock_timestamp()-$1::timestamptz)::float8", seen).Scan(&elapsed); err != nil {
			return err
		}
		move := 111 * math.Hypot(p.Lat-prevLat, (p.Lng-prevLng)*math.Cos(p.Lat*math.Pi/180))
		observed := move * 3600 / math.Max(elapsed, .001)
		if in.Speed != nil {
			observed = *in.Speed * 3.6
		}
		if elapsed >= 60 {
			speed = 25
		} else if elapsed >= 1 && observed <= 100 {
			speed = .8*speed + .2*max(5, observed)
		}
		err := tx.QueryRow(ctx, `UPDATE riders SET lat=$2,lng=$3,speed_kmh=$4,client_at=coalesce($5::timestamptz,client_at),
 heartbeat_version=heartbeat_version+1,last_seen_at=clock_timestamp() WHERE id=$1
 AND ($5::timestamptz IS NULL OR (($5>client_at OR client_at IS NULL) AND $5>clock_timestamp()-interval '60 seconds'
 AND $5<=clock_timestamp()+interval '5 seconds')) RETURNING last_seen_at`, p.ID, p.Lat, p.Lng, speed, client).Scan(&p.Seen)
		if errors.Is(err, pgx.ErrNoRows) {
			return fail(409, "STALE_LOCATION", "Use a new, current timestamp")
		}
		if err != nil {
			return err
		}
		if elapsed >= 60 || move >= .1 {
			return wake(ctx, tx, p.ID)
		}
		return nil
	})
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

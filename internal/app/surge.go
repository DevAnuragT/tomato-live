package app

import (
	"context"
	"github.com/jackc/pgx/v5"
	"github.com/ziprecruiter/h3-go/pkg/h3"
	"log/slog"
	"time"
)

func zone(lat, lng float64) string {
	cell, err := h3.NewCellFromLatLng(h3.NewLatLng(lat, lng), 8)
	if err != nil {
		return "unknown"
	}
	return cell.String()
}
func enqueue(ctx context.Context, tx pgx.Tx, id string) error {
	var lat, lng float64
	if err := tx.QueryRow(ctx, "SELECT pickup_lat,pickup_lng FROM orders WHERE id=$1", id).Scan(&lat, &lng); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO jobs(order_id,priority,initial_km)
 SELECT $1,.1*least(2,coalesce(ratio,0))+
 CASE WHEN promised_at IS NULL THEN 0 ELSE
 .3*greatest(0,least(1,extract(epoch FROM now()+interval '15 minutes'-promised_at)/900)) END,
 coalesce(initial_km,.5)
 FROM orders o LEFT JOIN zones z ON z.cell=$2 AND z.updated_at>now()-interval '30 seconds' WHERE o.id=$1`, id, zone(lat, lng))
	return err
}
func (a *App) Forecast(ctx context.Context) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		work, cancel := context.WithTimeout(ctx, 3*time.Second)
		if err := a.forecast(work); err != nil && ctx.Err() == nil {
			slog.Warn("surge snapshot", "error", err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

type signalRow struct {
	Lat, Lng       float64
	Demand, Supply int
	ID             string
}

// Five-minute lookback extrapolated by one equal window. The snapshot never
// participates in deciding which rider wins, only in queue order and coverage.
func (a *App) forecast(ctx context.Context) error {
	// Aggregate repeated coordinates before sending them to the H3 mapper.
	// Count every signal, but refresh job scores in rotating bounded pages.
	rows, err := a.DB.Query(ctx, `WITH waiting AS (
      SELECT o.pickup_lat AS lat,o.pickup_lng AS lng,j.order_id,j.refreshed_at
      FROM jobs j JOIN orders o ON o.id=j.order_id
      WHERE NOT EXISTS(SELECT FROM offers f WHERE f.order_id=o.id AND status='PENDING')
    ), signals AS (
      SELECT lat,lng,1 AS d,0 AS s FROM waiting
      UNION ALL SELECT pickup_lat,pickup_lng,1,0 FROM orders WHERE ready_at>now()-interval '5 min'
      UNION ALL SELECT lat,lng,0,capacity-active_count-reserved_count FROM riders WHERE last_seen_at>now()-interval '60 seconds'
      UNION ALL SELECT r.lat,r.lng,0,1 FROM assignments a JOIN riders r ON a.rider_id=r.id WHERE a.state='DELIVERED' AND ended_at>now()-interval '5 min'
    )
    SELECT lat,lng,sum(d),sum(s),'' FROM signals GROUP BY lat,lng
    UNION ALL (SELECT lat,lng,0,0,order_id::text FROM waiting ORDER BY refreshed_at NULLS FIRST,order_id LIMIT 4096)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type totals struct{ d, s int }
	cells := map[string]totals{}
	var ids, keys []string
	for rows.Next() {
		var row signalRow
		if err := rows.Scan(&row.Lat, &row.Lng, &row.Demand, &row.Supply, &row.ID); err != nil {
			return err
		}
		k := zone(row.Lat, row.Lng)
		v := cells[k]
		v.d += row.Demand
		v.s += row.Supply
		cells[k] = v
		if row.ID != "" {
			ids = append(ids, row.ID)
			keys = append(keys, k)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var names []string
	var ratios []float64
	for k, v := range cells {
		names = append(names, k)
		ratios = append(ratios, float64(v.d)/float64(max(1, v.s)))
	}
	_, err = a.DB.Exec(ctx, `INSERT INTO zones(cell,ratio)
 SELECT k,s FROM unnest($1::text[],$2::float8[]) AS x(k,s) ORDER BY k
 ON CONFLICT(cell) DO UPDATE SET ratio=CASE WHEN zones.updated_at<now()-interval '30s' THEN excluded.ratio ELSE .4*zones.ratio+.6*excluded.ratio END,
 updated_at=now()`, names, ratios)
	if err != nil {
		return err
	}
	_, err = a.DB.Exec(ctx, `WITH candidates AS (
 SELECT j.order_id,z.initial_km, .5*least(1,extract(epoch FROM now()-o.ready_at)/900)+
 .3*coalesce(greatest(0,least(1,extract(epoch FROM now()+interval '15 minutes'-o.promised_at)/900)),0)*(o.promised_at IS NOT NULL)::int+
 .1*least(2,z.ratio) AS score
 FROM unnest($1::text[],$2::text[]) x(id,k) JOIN jobs j ON j.order_id=x.id::uuid JOIN orders o ON o.id=j.order_id JOIN zones z ON z.cell=k
 WHERE j.lease_token IS NULL FOR UPDATE OF j SKIP LOCKED)
 UPDATE jobs SET refreshed_at=now(),priority=score,initial_km=c.initial_km FROM candidates c WHERE jobs.order_id=c.order_id`, ids, keys)
	return err
}

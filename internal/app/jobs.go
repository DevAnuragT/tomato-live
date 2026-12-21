package app

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"log/slog"
	"sync"
	"time"
)

func (a *App) Workers(ctx context.Context) {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Go(func() {
			for ctx.Err() == nil {
				attempt, cancel := context.WithTimeout(ctx, 3*time.Second)
				err := a.processOne(attempt)
				cancel()
				if err != nil {
					if !errors.Is(err, pgx.ErrNoRows) && ctx.Err() == nil {
						slog.Error("dispatch", "error", err)
					}
					select {
					case <-ctx.Done():
						return
					case <-time.After(100 * time.Millisecond):
					}
				}
			}
		})
	}
	wg.Go(func() { a.recoverOffline(ctx) })
	wg.Go(func() { a.reconcileGeo(ctx) })
	wg.Wait()
}

func clearJob(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, "DELETE FROM jobs WHERE order_id=$1", id)
	return err
}

// Wake a bounded group of parked orders. attempts=0 identifies new or expiry jobs.
// Skip locked jobs to avoid mutual waits with workers or other releases.
func wake(ctx context.Context, tx pgx.Tx, rider string) error {
	_, err := tx.Exec(ctx, `UPDATE jobs SET run_at=statement_timestamp() WHERE order_id IN (
 SELECT j.order_id FROM jobs j JOIN orders o ON o.id=j.order_id JOIN riders r ON r.id=$1
 WHERE j.attempts>0 AND lease_token IS NULL AND run_at>statement_timestamp()
 AND abs(o.pickup_lat-r.lat)<.03 AND (abs(o.pickup_lng-r.lng)<.35 OR abs(o.pickup_lng-r.lng)>359.65)
 ORDER BY o.ready_at LIMIT 16 FOR UPDATE OF j SKIP LOCKED)`, rider)
	return err
}

type job struct {
	id, token string
	initialKM float64
}

func (a *App) processOne(ctx context.Context) error {
	var j job
	err := a.DB.QueryRow(ctx, `WITH candidate AS (
 SELECT j.order_id FROM jobs j JOIN orders o ON o.id=j.order_id
 WHERE run_at<=statement_timestamp() AND (lease_until IS NULL OR lease_until<=statement_timestamp())
 ORDER BY CASE WHEN ready_at<=statement_timestamp()-interval '15 minutes' THEN ready_at END ASC NULLS LAST,
 priority DESC,ready_at,j.order_id LIMIT 1 FOR UPDATE OF j SKIP LOCKED)
 UPDATE jobs j SET lease_until=clock_timestamp()+interval '5 seconds',lease_token=gen_random_uuid()
 FROM candidate c WHERE c.order_id=j.order_id RETURNING j.order_id,j.lease_token`).Scan(&j.id, &j.token)
	if err != nil {
		return err
	}
	return a.transaction(ctx, func(tx pgx.Tx) error {
		var status string
		var lat, lng float64
		if err := tx.QueryRow(ctx, "SELECT status,pickup_lat,pickup_lng FROM orders WHERE id=$1 FOR UPDATE", j.id).Scan(&status, &lat, &lng); err != nil {
			return err
		}
		var round int
		// Claiming doesn't lock orders. Hold the matching lease until the business commit.
		if err := tx.QueryRow(ctx, "SELECT attempt_round,initial_km FROM jobs WHERE order_id=$1 AND lease_token=$2 AND lease_until>clock_timestamp() FOR UPDATE", j.id, j.token).Scan(&round, &j.initialKM); err != nil {
			return err
		}
		var assigned bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM assignments WHERE order_id=$1 AND state='ACTIVE')", j.id).Scan(&assigned); err != nil {
			return err
		}
		if status != "READY" || assigned {
			return clearJob(ctx, tx, j.id)
		}
		var rider string
		err := tx.QueryRow(ctx, "SELECT rider_id FROM offers WHERE order_id=$1 AND status='PENDING'", j.id).Scan(&rider)
		if err == nil {
			if err = lockRider(ctx, tx, rider); err != nil {
				return err
			}
			var due time.Time
			var expired bool
			if err = tx.QueryRow(ctx, "SELECT expires_at,expires_at<=clock_timestamp() FROM offers WHERE order_id=$1 AND status='PENDING'", j.id).Scan(&due, &expired); err != nil {
				return err
			}
			if !expired {
				return j.reschedule(ctx, tx, due)
			}
			if err = releaseOffer(ctx, tx, j.id, rider, "EXPIRED"); err != nil {
				return err
			}
			// Commit release before trying another rider to avoid acquiring two rider locks.
			return j.reschedule(ctx, tx, nil)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return a.reserve(ctx, tx, j, lat, lng, round)
	})
}
func (j job) reschedule(ctx context.Context, tx pgx.Tx, due any) error {
	_, err := tx.Exec(ctx, `UPDATE jobs SET run_at=coalesce($2::timestamptz,clock_timestamp()),attempts=0,
 lease_token=NULL,lease_until=NULL WHERE order_id=$1`, j.id, due)
	return err
}

// Exact spherical ranking on the authoritative snapshot. Do not SKIP LOCKED
// here: the nearest rider may just be posting a heartbeat.
func (a *App) reserve(ctx context.Context, tx pgx.Tx, j job, lat, lng float64, round int) error {
	var rider string
	var heartbeat int64
	err := tx.QueryRow(ctx, `WITH RECURSIVE search(radius,id,heartbeat_version) AS (
 -- Seed the first pass without a candidate. Each iteration expands only after
 -- exhausting all eligible candidates in the previous radius, in one snapshot.
 SELECT 0::float8,NULL::uuid,NULL::bigint
 UNION ALL
 SELECT bound.radius,c.id,c.heartbeat_version FROM search s
 CROSS JOIN LATERAL (SELECT least($3::float8,CASE WHEN s.radius=0 THEN greatest(.5,$6::float8) ELSE 2*s.radius END) AS radius) bound
 LEFT JOIN LATERAL (
 SELECT nearby.id,nearby.heartbeat_version FROM (
 SELECT r.id,r.heartbeat_version,12742*asin(sqrt(least(1,
 power(sin(radians(lat-$1)/2),2)+cos(radians(lat))*cos(radians($1))*power(sin(radians(lng-$2)/2),2)
 ))) AS distance FROM riders r
 WHERE lat BETWEEN $1::float8-bound.radius/110 AND $1+bound.radius/110
 AND active_count+reserved_count<capacity AND last_seen_at>statement_timestamp()-interval '60 seconds'
 AND NOT EXISTS(SELECT 1 FROM offers WHERE order_id=$4 AND rider_id=r.id AND attempt_round=$5)
 ) nearby WHERE distance<=bound.radius ORDER BY distance,id LIMIT 1
 ) c ON true WHERE s.id IS NULL AND s.radius<$3
 ) SELECT id,heartbeat_version FROM search WHERE id IS NOT NULL`, lat, lng, a.RadiusKM, j.id, round, j.initialKM).Scan(&rider, &heartbeat)
	if errors.Is(err, pgx.ErrNoRows) {
		// After exhausting this round, cool down before allowing another attempt.
		_, err = tx.Exec(ctx, `UPDATE jobs SET attempts=attempts+1,lease_until=NULL,lease_token=NULL,
 attempt_round=attempt_round+CASE WHEN EXISTS(SELECT 1 FROM offers WHERE order_id=$1 AND attempt_round=$2) THEN 1 ELSE 0 END,
 run_at=clock_timestamp()+interval '1 second'*least(30,power(2,least(5,attempts+1))+random()*.4)
 WHERE order_id=$1`, j.id, round)
		return err
	}
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE riders SET reserved_count=reserved_count+1 WHERE id=$1 AND heartbeat_version=$2 
 AND active_count+reserved_count<capacity AND last_seen_at>clock_timestamp()-interval '60 seconds'`, rider, heartbeat)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return j.reschedule(ctx, tx, nil)
	}
	var due time.Time
	err = tx.QueryRow(ctx, `WITH stamp AS (SELECT clock_timestamp() AS t)
 INSERT INTO offers(order_id,rider_id,created_at,expires_at,attempt_round)
 SELECT $1,$2,t,t+interval '30 seconds',$3 FROM stamp RETURNING expires_at`, j.id, rider, round).Scan(&due)
	if err != nil {
		return err
	}
	return j.reschedule(ctx, tx, due)
}

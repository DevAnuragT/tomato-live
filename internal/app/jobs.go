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
	_, err := tx.Exec(ctx, "SELECT wake_supply(lat,lng) FROM riders WHERE id=$1", rider)
	return err
}

type job struct {
	id, token string
	initialKM float64
}

func (a *App) processOne(ctx context.Context) error {
	var j job
	err := a.DB.QueryRow(ctx, `WITH urgent AS MATERIALIZED (
 SELECT order_id FROM jobs WHERE ready_since<=statement_timestamp()-interval '15 minutes'
 AND run_at<=statement_timestamp() AND (lease_until IS NULL OR lease_until<=statement_timestamp())
 ORDER BY ready_since,order_id LIMIT 1 FOR UPDATE SKIP LOCKED
 ), scored AS (
 SELECT order_id FROM jobs WHERE NOT EXISTS(SELECT FROM urgent)
 AND run_at<=statement_timestamp() AND (lease_until IS NULL OR lease_until<=statement_timestamp())
 ORDER BY priority DESC,ready_since,order_id LIMIT 1 FOR UPDATE SKIP LOCKED
 ), candidate AS (SELECT * FROM urgent UNION ALL SELECT * FROM scored)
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
 -- Conservative longitude bound at the largest absolute latitude. The
 -- second box accounts for date-line crossings, including +/-180 ties.
 CROSS JOIN LATERAL (SELECT bound.radius/110 AS dy,
    bound.radius/(110*cos(radians(abs($1::float8)+bound.radius/110))) AS dx,
    CASE WHEN $2::float8<0 THEN $2+360 ELSE $2-360 END AS wrap) b
 LEFT JOIN LATERAL (
 SELECT nearby.id,nearby.heartbeat_version FROM (
 SELECT r.id,r.heartbeat_version,12742*asin(sqrt(least(1,
 power(sin(radians(lat-$1)/2),2)+cos(radians(lat))*cos(radians($1))*power(sin(radians(lng-$2)/2),2)
 ))) AS distance FROM riders r
 WHERE (point(lng,lat) <@ box(point($2-b.dx,$1-b.dy),point($2+b.dx,$1+b.dy))
 OR point(lng,lat) <@ box(point(b.wrap-b.dx,$1-b.dy),point(b.wrap+b.dx,$1+b.dy)))
 AND active_count+reserved_count<capacity AND last_seen_at>statement_timestamp()-interval '60 seconds'
 AND NOT EXISTS(SELECT 1 FROM offers WHERE order_id=$4 AND rider_id=r.id AND attempt_round=$5)
 ) nearby WHERE distance<=bound.radius ORDER BY distance,id LIMIT 1
 ) c ON true WHERE s.id IS NULL AND s.radius<$3
 ) SELECT id,heartbeat_version FROM search WHERE id IS NOT NULL`, lat, lng, a.RadiusKM, j.id, round, j.initialKM).Scan(&rider, &heartbeat)
	if errors.Is(err, pgx.ErrNoRows) {
		// Only an empty search backs off. Keep a short upper bound even if
		// wake_supply skipped this job while its lease was held. A reservation
		// resets attempts and schedules its own exact expiry via reschedule.
		_, err = tx.Exec(ctx, `UPDATE jobs SET search_km=$3,attempts=attempts+1,lease_until=NULL,lease_token=NULL,
 attempt_round=attempt_round+CASE WHEN EXISTS(SELECT 1 FROM offers WHERE order_id=$1 AND attempt_round=$2) THEN 1 ELSE 0 END,
 run_at=clock_timestamp()+interval '1 second'*
   (CASE attempts WHEN 0 THEN 2+random()*.4 WHEN 1 THEN 4+random()*.8 ELSE 7+random() END)
 WHERE order_id=$1`, j.id, round, a.RadiusKM)
		return err
	}
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `SELECT 1 FROM riders WHERE id=$1 AND heartbeat_version=$2
 AND active_count+reserved_count<capacity AND last_seen_at>clock_timestamp()-interval '60 seconds' FOR UPDATE`, rider, heartbeat)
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

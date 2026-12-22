package app

import (
	"context"
	"github.com/jackc/pgx/v5"
	"math"
)

type travel struct{ distance, seconds float64 }

func measure(from Point, speed float64, path []stop) map[string]travel {
	out := make(map[string]travel)
	var t travel
	for _, s := range path {
		d := km(from, s.Point)
		t.distance += d
		t.seconds += 30 + d*4680/max(5, min(60, speed))
		if s.Kind == "dropoff" {
			out[s.Order] = t
		}
		from = s.Point
	}
	return out
}

// Interleave two precedence-ordered lists without generating invalid permutations.
func interleave(a, b, path []stop, visit func([]stop)) {
	if len(a)+len(b) == 0 {
		visit(path)
		return
	}
	if len(a) > 0 {
		interleave(a[1:], b, append(path, a[0]), visit)
	}
	if len(b) > 0 {
		interleave(a, b[1:], append(path, b[0]), visit)
	}
}

type protection struct {
	solo      travel
	remaining float64
}

func choose(from Point, speed float64, old, extra []stop, limits map[string]protection) ([]stop, float64, float64) {
	var base float64
	for _, p := range limits {
		base += p.solo.distance
	}
	best, bestDelay := math.Inf(1), math.Inf(1)
	var selected []stop
	interleave(old, extra, nil, func(path []stop) {
		// A shared trip must put both orders in custody before either
		// dropoff. The existing order may already have been picked up.
		if path[len(path)-2].Kind != "dropoff" {
			return
		}
		t := measure(from, speed, path)
		dist := t[path[len(path)-1].Order].distance
		if base <= 0 || dist > .85*base || dist > best {
			return
		}
		var worstDelay float64
		for id, p := range limits {
			added := t[id].seconds - p.solo.seconds
			worstDelay = max(worstDelay, added)
			if t[id].distance > 1.2*p.solo.distance || added > min(.25*p.solo.seconds, p.remaining) {
				return
			}
		}
		// Among equally short feasible paths, minimize the worst added wait.
		if dist == best && worstDelay >= bestDelay {
			return
		}
		best, bestDelay = dist, worstDelay
		selected = append([]stop{}, path...)
	})
	return selected, base, best
}

// All route reads and bounded CPU planning happen under the same rider lock.
// No stale plan is installed and no network router is involved in acceptance.
func insertRoute(ctx context.Context, tx pgx.Tx, id string, from Point, speed float64, path, extra []stop) error {
	newID := extra[0].Order
	solo := measure(from, speed, extra)[newID]
	if _, err := tx.Exec(ctx, "INSERT INTO budgets(order_id,original_seconds) VALUES($1,$2) ON CONFLICT(order_id) DO UPDATE SET late_risk=false", newID, solo.seconds); err != nil {
		return err
	}
	fallback := func() error {
		remaining := append(path, extra...)
		predicted := measure(from, speed, remaining)[newID]
		if _, err := tx.Exec(ctx, `UPDATE budgets b SET late_risk=
        ($2::float8-$3::float8>least(.25*$3,greatest(0,least(480,b.original_seconds*.25)-b.used_seconds))
        OR $4::boolean
        OR coalesce(o.promised_at<clock_timestamp()+$2::float8*interval '1 second',false))
        FROM orders o WHERE o.id=b.order_id AND b.order_id=$1`, newID, predicted.seconds, solo.seconds, predicted.distance > 1.2*solo.distance); err != nil {
			return err
		}
		return saveRoute(ctx, tx, id, remaining)
	}
	if len(path) == 0 || len(path) > 2 || path[0].Order != path[len(path)-1].Order {
		return fallback()
	}
	oldID := path[0].Order
	limits := map[string]protection{}
	for key, t := range map[string]travel{oldID: measure(from, speed, path)[oldID], newID: solo} {
		var slack float64
		var deadline *float64
		err := tx.QueryRow(ctx, `SELECT greatest(0,least(480,b.original_seconds*.25)-b.used_seconds) as budget,
 extract(epoch FROM (o.promised_at-clock_timestamp()))::float8 FROM budgets b JOIN orders o ON o.id=b.order_id WHERE b.order_id=$1`, key).Scan(&slack, &deadline)
		if err != nil {
			return err
		}
		if deadline != nil {
			slack = min(slack, max(0, *deadline-t.seconds))
		}
		limits[key] = protection{t, slack}
	}
	chosen, base, distance := choose(from, speed, path, extra, limits)
	if chosen == nil {
		return fallback()
	}
	for key, t := range measure(from, speed, chosen) {
		added := max(0, t.seconds-limits[key].solo.seconds)
		if _, err := tx.Exec(ctx, `UPDATE budgets b SET
 used_seconds=least(used_seconds+$2,480,original_seconds*.25),
 late_risk=b.late_risk OR coalesce(o.promised_at<clock_timestamp()+$3::float8*interval '1 second',false)
 FROM orders o WHERE b.order_id=$1 AND o.id=b.order_id`, key, added, t.seconds); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, "INSERT INTO batches(rider_id,order_id,path,baseline_km,planned_km) VALUES($1,$2,$3,$4,$5)", id, newID, chosen, base, distance); err != nil {
		return err
	}
	return saveRoute(ctx, tx, id, chosen)
}

package app

import (
	"context"
	"github.com/jackc/pgx/v5"
	"math"
)

type stop struct {
	Order string `json:"order_id"`
	Kind  string `json:"kind"`
	Point
}

func km(a, b Point) float64 {
	const rad = math.Pi / 180
	x, y := math.Sin((b.Lat-a.Lat)*rad/2), math.Sin((b.Lng-a.Lng)*rad/2)
	return 12742 * math.Asin(math.Sqrt(min(1, x*x+math.Cos(a.Lat*rad)*math.Cos(b.Lat*rad)*y*y)))
}
func saveRoute(ctx context.Context, tx pgx.Tx, id string, path []stop) error {
	_, err := tx.Exec(ctx, "UPDATE riders SET route=$2,route_version=route_version+1 WHERE id=$1", id, path)
	return err
}
func removeStops(ctx context.Context, tx pgx.Tx, id, order string, pickupOnly bool) error {
	var path []stop
	if err := tx.QueryRow(ctx, "SELECT route FROM riders WHERE id=$1", id).Scan(&path); err != nil {
		return err
	}
	left := path[:0]
	for _, s := range path {
		if s.Order != order || pickupOnly && s.Kind != "pickup" {
			left = append(left, s)
		}
	}
	return saveRoute(ctx, tx, id, left)
}
func plan(ctx context.Context, tx pgx.Tx, id, order string) error {
	var path []stop
	var from, p, d Point
	var speed float64
	err := tx.QueryRow(ctx, "SELECT route,lat,lng,speed_kmh,pickup_lat,pickup_lng,dropoff_lat,dropoff_lng FROM riders,orders WHERE riders.id=$1 AND orders.id=$2", id, order).Scan(&path, &from.Lat, &from.Lng, &speed, &p.Lat, &p.Lng, &d.Lat, &d.Lng)
	if err != nil {
		return err
	}
	extra := []stop{{order, "pickup", p}, {order, "dropoff", d}}
	return insertRoute(ctx, tx, id, from, speed, path, extra)
}

func (a *App) ETA(ctx context.Context, id, order string) (int, error) {
	var path []stop
	var from Point
	var speed float64
	if err := a.DB.QueryRow(ctx, "SELECT route,lat,lng,speed_kmh FROM riders WHERE id=$1", id).Scan(&path, &from.Lat, &from.Lng, &speed); err != nil {
		return 0, err
	}
	return a.etaFor(ctx, from, path, speed, order)
}
func (a *App) etaFor(ctx context.Context, from Point, path []stop, speed float64, order string) (int, error) {
	for i, s := range path {
		if s.Order == order && s.Kind == "dropoff" {
			return a.estimate(ctx, from, path[:i+1], speed), nil
		}
	}
	return 0, pgx.ErrNoRows
}

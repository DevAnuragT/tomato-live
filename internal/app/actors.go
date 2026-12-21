package app

import (
	"math"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type orderPoint struct {
	Lat *float64 `json:"lat"`
	Lng *float64 `json:"lng"`
}

func (p orderPoint) valid() bool {
	return p.Lat != nil && p.Lng != nil && math.Abs(*p.Lat) <= 85.05 && math.Abs(*p.Lng) <= 180
}

type seedActor struct {
	ID       string `json:"id"`
	Token    string `json:"token"`
	Capacity int    `json:"capacity,omitempty"`
}

func (a *App) seed(w http.ResponseWriter, r *http.Request) {
	if !a.Eval {
		reject(w, r, pgx.ErrNoRows)
		return
	}
	var req struct {
		Riders, Restaurants, Customers *int
		Near                           orderPoint
		Capacity                       int `json:"rider_capacity"`
	}
	if err := decode(r, &req); err != nil {
		reject(w, r, err)
		return
	}
	if !req.Near.valid() || req.Capacity < 1 || req.Capacity > 100 {
		reject(w, r, fail(400, "INVALID_ACTORS", "Invalid near coordinates or rider_capacity"))
		return
	}
	counts := map[string]*int{"customer": req.Customers, "restaurant": req.Restaurants, "rider": req.Riders}
	for _, n := range counts {
		if n == nil || *n < 0 || *n > 5000 {
			reject(w, r, fail(400, "INVALID_COUNT", "Counts must be between 0 and 5000"))
			return
		}
	}
	if !a.charge(w, r, a.peer(r), "seed-actors", 15000, max(1, *req.Riders+*req.Restaurants+*req.Customers)) {
		return
	}
	result := map[string][]seedActor{}
	var actors, riders [][]any
	for role, n := range counts {
		group := make([]seedActor, *n)
		for i := range group {
			id := uuid.NewString()
			tok, err := a.Token(Actor{ID: id, Role: role})
			if err != nil {
				reject(w, r, err)
				return
			}
			group[i] = seedActor{ID: id, Token: tok}
			actors = append(actors, []any{uuid.MustParse(id), role, *req.Near.Lat, *req.Near.Lng})
			if role == "rider" {
				group[i].Capacity = req.Capacity
				riders = append(riders, []any{uuid.MustParse(id), req.Capacity, *req.Near.Lat, *req.Near.Lng})
			}
		}
		result[role+"s"] = group
	}
	err := a.transaction(r.Context(), func(tx pgx.Tx) error {
		if _, err := tx.CopyFrom(r.Context(), pgx.Identifier{"actors"}, []string{"id", "role", "lat", "lng"}, pgx.CopyFromRows(actors)); err != nil {
			return err
		}
		_, err := tx.CopyFrom(r.Context(), pgx.Identifier{"riders"}, []string{"id", "capacity", "lat", "lng"}, pgx.CopyFromRows(riders))
		if err == nil && len(riders) > 0 {
			_, err = tx.Exec(r.Context(), "SELECT wake_supply($1,$2)", *req.Near.Lat, *req.Near.Lng)
		}
		return err
	})
	if err != nil {
		reject(w, r, err)
		return
	}
	send(w, 200, result)
}

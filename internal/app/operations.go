package app

import (
	"github.com/go-chi/chi/v5"
	"net/http"
)

func (a *App) operations(r chi.Router) {
	r.With(a.Auth).Get("/api/admin/metrics", func(w http.ResponseWriter, r *http.Request) {
		if current(r).Role != "admin" {
			reject(w, r, fail(403, "FORBIDDEN", "Admin required"))
			return
		}
		var v map[string]any
		err := a.DB.QueryRow(r.Context(), `SELECT json_build_object('jobs',(SELECT count(*) FROM jobs),'free',sum(capacity-active_count-reserved_count),'active',sum(active_count),'reserved',sum(reserved_count)) FROM riders WHERE last_seen_at>now()-interval '60s'`).Scan(&v)
		if err != nil {
			reject(w, r, err)
			return
		}
		send(w, 200, v)
	})
}

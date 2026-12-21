package app

import (
	_ "embed"
	"github.com/go-chi/chi/v5"
	"net/http"
)

//go:embed openapi.json
var spec []byte

func (a *App) operations(r chi.Router) {
	r.Get("/openapi.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(spec)
	})
	r.Get("/docs", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Tomato Live · API reference</title><link rel="stylesheet" href="https://cdn.jsdelivr.net/npm/swagger-ui-dist@5.29.0/swagger-ui.css"><main id="swagger"><a href="/openapi.json">Tomato Live · OpenAPI JSON</a><pre id="offline"></pre></main><script>fetch('/openapi.json').then(r=>r.text()).then(x=>{let p=document.querySelector('#offline');if(p)p.textContent=x})</script><script src="https://cdn.jsdelivr.net/npm/swagger-ui-dist@5.29.0/swagger-ui-bundle.js"></script><script>SwaggerUIBundle({dom_id:'#swagger',url:'/openapi.json',validatorUrl:null})</script></html>`))
	})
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

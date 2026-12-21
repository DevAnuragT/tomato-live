package app

import (
	_ "embed"
	"github.com/go-chi/chi/v5"
	"net/http"
)

//go:embed openapi.json
var spec []byte

//go:embed dashboard.html
var dashboard []byte

//go:embed metrics.sql
var metricsQuery string

func (a *App) operations(r chi.Router) {
	r.Get("/ops", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		w.Write(dashboard)
	})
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
		err := a.DB.QueryRow(r.Context(), metricsQuery).Scan(&v)
		if err != nil {
			reject(w, r, err)
			return
		}
		a.routing.Lock()
		v["routing"] = map[string]int{"requests": a.routing.calls, "cache_hits": a.routing.hits, "fallbacks": a.routing.fallbacks}
		a.routing.Unlock()
		v["evaluation"] = a.Eval
		send(w, 200, v)
	})
}

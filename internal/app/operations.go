package app

import (
	"bytes"
	"compress/gzip"
	"embed"
	"github.com/go-chi/chi/v5"
	"io"
	"net/http"
)

//go:embed openapi.json
var spec []byte

//go:embed home.html
var home []byte

//go:embed dashboard.html
var dashboard []byte

//go:embed metrics.sql
var metricsQuery string

// swagger-ui-dist 5.29.0, vendored with its notices for offline evaluation.
//
//go:embed swagger/*.gz
var swagger embed.FS

func swaggerAsset(name, mime string) http.HandlerFunc {
	data, err := swagger.ReadFile("swagger/" + name + ".gz")
	if err != nil {
		panic(err)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", mime)
		reader, e := gzip.NewReader(bytes.NewReader(data))
		if e != nil {
			http.Error(w, "asset unavailable", 500)
			return
		}
		defer reader.Close()
		_, _ = io.Copy(w, reader)
	}
}

func (a *App) operations(r chi.Router) {
	serveHome := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
		w.Write(home)
	}
	serveOps := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		w.Write(dashboard)
	}
	r.Get("/", serveHome)
	r.Head("/", serveHome)
	r.Get("/ops", serveOps)
	r.Head("/ops", serveOps)
	r.Get("/openapi.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(spec)
	})
	r.Get("/docs/swagger-ui.css", swaggerAsset("swagger-ui.css", "text/css"))
	r.Get("/docs/swagger-ui-bundle.js", swaggerAsset("swagger-ui-bundle.js", "text/javascript"))
	r.Get("/docs/init.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		w.Write([]byte(`SwaggerUIBundle({dom_id:'#swagger',url:'/openapi.json',validatorUrl:null})`))
	})
	r.Get("/docs", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'")
		w.Write([]byte(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Tomato Live · API reference</title><link rel="stylesheet" href="/docs/swagger-ui.css"><main id="swagger"><a href="/openapi.json">Tomato Live · OpenAPI JSON</a></main><script src="/docs/swagger-ui-bundle.js"></script><script src="/docs/init.js"></script></html>`))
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

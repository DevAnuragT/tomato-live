package app

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"
)

type App struct {
	DB                       *pgxpool.Pool
	Redis                    *redis.Client
	JWTSecret, WebhookSecret string
	Eval                     bool
	BehindEdge               bool
	RadiusKM                 float64
	limits                   limiter
	routing                  routerCache
	watches                  watchSet
}
type Actor struct{ ID, Role string }
type Point struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}
type identity struct{}

func (a *App) Auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, err := a.Authenticate(r)
		if err != nil {
			if !a.charge(w, r, a.peer(r), "failed-auth", 120, 1) {
				return
			}
			reject(w, r, err)
			return
		}
		if !a.allow(w, r, actor.ID) {
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), identity{}, actor)))
	})
}
func current(r *http.Request) Actor { return r.Context().Value(identity{}).(Actor) }
func send(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func decode(r *http.Request, v any) error {
	d := json.NewDecoder(r.Body)
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		return fail(400, "INVALID_JSON", "Expected a single valid JSON body")
	}
	return nil
}

type problem struct {
	status        int
	code, message string
}

func (p problem) Error() string                   { return p.message }
func fail(status int, code, message string) error { return problem{status, code, message} }
func reject(w http.ResponseWriter, r *http.Request, err error) {
	var p problem
	if !errors.As(err, &p) {
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			p = problem{404, "NOT_FOUND", "Resource not found"}
		case errors.Is(err, context.DeadlineExceeded):
			p = problem{503, "TIMEOUT", "Request timed out"}
		default:
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) {
				slog.Error("database error", "code", pgErr.Code, "message", pgErr.Message)
			}
			p = problem{503, "UNAVAILABLE", "Service temporarily unavailable"}
		}
	}
	send(w, p.status, map[string]any{"error": map[string]string{"code": p.code, "message": p.message, "request_id": middleware.GetReqID(r.Context())}})
}
func validID(id string) bool {
	u, e := uuid.Parse(id)
	return e == nil && len(id) == 36 && u != uuid.Nil
}
func param(r *http.Request, key string) string {
	id := chi.URLParam(r, key)
	if validID(id) {
		return strings.ToLower(id)
	}
	return ""
}
func (a *App) transaction(ctx context.Context, fn func(pgx.Tx) error) error {
	for i := 0; ; i++ {
		err := pgx.BeginFunc(ctx, a.DB, fn)
		var pe *pgconn.PgError
		if i >= 3 || !errors.As(err, &pe) || (pe.Code != "40P01" && pe.Code != "40001") {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(5+rand.IntN(30)) * time.Millisecond):
		}
	}
}
func (a *App) Handler() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Request-ID", middleware.GetReqID(r.Context()))
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Cache-Control", "no-store")
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			if !strings.HasSuffix(r.URL.Path, "/track") {
				ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
				defer cancel()
				r = r.WithContext(ctx)
			}
			if (r.URL.Path == "/api/eval/actors" || r.URL.Path == "/api/payments/webhook") && !a.allow(w, r, "") {
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	r.NotFound(func(w http.ResponseWriter, r *http.Request) { reject(w, r, pgx.ErrNoRows) })
	r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) { reject(w, r, fail(405, "METHOD", "Method not allowed")) })
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) { send(w, 200, map[string]bool{"alive": true}) })
	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := a.DB.Ping(r.Context()); err != nil {
			reject(w, r, err)
			return
		}
		send(w, 200, map[string]bool{"ready": true, "redis": a.Redis.Ping(r.Context()).Err() == nil})
	})
	a.Orders(r)
	a.Dispatch(r)
	a.Realtime(r)
	a.operations(r)
	return r
}

// Pin a database to one trust domain, including simultaneous first startup.
func (a *App) CheckEnvironment(ctx context.Context) error {
	var mode bool
	err := a.DB.QueryRow(ctx, `INSERT INTO service_environment VALUES(true,$1)
 ON CONFLICT(singleton) DO UPDATE SET evaluation=service_environment.evaluation RETURNING evaluation`, a.Eval).Scan(&mode)
	if err != nil {
		return err
	}
	if mode != a.Eval {
		return errors.New("evaluation and normal operation require separate databases")
	}
	return nil
}

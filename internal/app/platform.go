package app
import("net/http"; "context"; "github.com/jackc/pgx/v5/pgxpool"; "github.com/jackc/pgx/v5"; "github.com/redis/go-redis/v9")
type App struct{
 DB *pgxpool.Pool
 Redis *redis.Client
 JWTSecret, WebhookSecret string
 Eval bool
 RadiusKM float64
}
type Actor struct{ID,Role string} // lowercase roles
type Point struct{Lat float64 `json:"lat"`; Lng float64 `json:"lng"`}
// Lead implements:
// func (a *App) Auth(next http.Handler) http.Handler
// func current(r *http.Request) Actor
// func send(w http.ResponseWriter,status int,v any)
// func decode(r *http.Request,v any) error
// func fail(status int,code,message string) error
// func reject(w http.ResponseWriter,r *http.Request,err error) // maps pgx.ErrNoRows to 404
// func param(r *http.Request,key string) string // invalid UUID => "" (reject explicitly)
// func validID(id string) bool
// func (a *App) transaction(ctx context.Context,fn func(pgx.Tx)error) error

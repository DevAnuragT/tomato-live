package main

import (
	"context"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
	"tomato/internal/app"
	"tomato/migrations"
)

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a := &app.App{JWTSecret: os.Getenv("JWT_SECRET"), WebhookSecret: os.Getenv("PAYMENT_WEBHOOK_SECRET"), Eval: os.Getenv("EVAL_ACTORS_ENABLED") == "true", RadiusKM: 3}
	a.BehindEdge = os.Getenv("PRIVATE_CADDY_EDGE") == "true"
	if !a.Eval && a.WebhookSecret == "whsec_aiopen_r2_test" {
		log.Fatal("the public payment fixture requires an isolated evaluation environment")
	}
	if len(a.JWTSecret) < 32 || a.WebhookSecret == "" || os.Getenv("DATABASE_URL") == "" {
		log.Fatal("set JWT_SECRET (32+ bytes), PAYMENT_WEBHOOK_SECRET and DATABASE_URL")
	}
	if s := os.Getenv("MAX_DISPATCH_RADIUS_KM"); s != "" {
		var e error
		a.RadiusKM, e = strconv.ParseFloat(s, 64)
		check(e)
		if !(a.RadiusKM > 0 && a.RadiusKM <= 100) {
			log.Fatal("radius must be in (0,100]")
		}
	}
	startup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cfg, err := pgxpool.ParseConfig(os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal("invalid database settings")
	}
	cfg.MaxConns = 32
	// Keep enough connections for a GPS burst alongside the dispatch workers.
	// One-shot admin and migration commands need only their own session.
	if len(os.Args) == 1 {
		cfg.MinConns = max(cfg.MinConns, 12)
	}
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "10000"
	a.DB, err = pgxpool.NewWithConfig(startup, cfg)
	check(err)
	defer a.DB.Close()
	check(migrations.Apply(startup, a.DB))
	check(a.CheckEnvironment(startup))
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "migrate":
			return
		case "admin":
			actor := app.Actor{ID: uuid.NewString(), Role: "admin"}
			_, err = a.DB.Exec(startup, "INSERT INTO actors(id,role,lat,lng) VALUES($1,'admin',0,0)", actor.ID)
			check(err)
			token, e := a.Token(actor)
			check(e)
			printlnToken(token)
			return
		default:
			log.Fatal("use migrate, admin, or no arguments")
		}
	}
	opt, err := redis.ParseURL(os.Getenv("REDIS_URL"))
	if err != nil {
		log.Fatal("invalid Redis settings")
	}
	// A shared, bounded pool avoids two independent dial bursts for quota
	// checks and GEO pipelines. Each operation releases its socket before
	// the next one, including when a heartbeat is queued.
	opt.PoolSize = redisPoolSize
	opt.MaxActiveConns = redisPoolSize
	opt.PipelinePoolSize = -1
	opt.MaxRetries = -1
	opt.ContextTimeoutEnabled = true
	opt.DialTimeout = 100 * time.Millisecond
	opt.ReadTimeout = 150 * time.Millisecond
	opt.WriteTimeout = 150 * time.Millisecond
	a.Redis = redis.NewClient(opt)
	defer a.Redis.Close()
	if err := warmRedis(startup, a.Redis); err != nil {
		log.Print("Redis warmup incomplete, continuing with on-demand connections")
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	server := &http.Server{Addr: ":" + port, Handler: a.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, IdleTimeout: 65 * time.Second, MaxHeaderBytes: 32768, BaseContext: func(net.Listener) context.Context { return ctx }}
	listener, err := net.Listen("tcp", server.Addr)
	check(err)
	log.Print("listening on ", listener.Addr())
	go a.Forecast(ctx)
	done := make(chan struct{})
	go func() { defer close(done); a.Workers(ctx) }()
	go func() {
		if err := server.Serve(listener); err != http.ErrServerClosed {
			log.Print(err)
			stop()
		}
	}()
	<-ctx.Done()
	shutdown, end := context.WithTimeout(context.Background(), 10*time.Second)
	defer end()
	if err := server.Shutdown(shutdown); err != nil {
		log.Print(err)
	}
	<-done
}
func printlnToken(s string) { _, _ = os.Stdout.WriteString(s + "\n") }

const redisPoolSize = 12

// Hold separate sockets until all handshakes complete. MinIdleConns alone
// opens sockets lazily initialized on first command. Redis remains optional.
func warmRedis(parent context.Context, client *redis.Client) error {
	ctx, cancel := context.WithTimeout(parent, 300*time.Millisecond)
	defer cancel()
	for range redisPoolSize {
		conn := client.Conn()
		defer conn.Close()
		if err := conn.Ping(ctx).Err(); err != nil {
			return err
		}
	}
	return nil
}

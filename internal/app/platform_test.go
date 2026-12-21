package app

import (
	"context"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"os"
	"strings"
	"testing"
	"time"
	"tomato/migrations"
)

func testApp(t *testing.T) *App {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set TEST_DATABASE_URL and TEST_REDIS_URL to run integration tests")
	}
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgxpool.NewWithConfig(ctx, cfg.Copy())
	if err != nil {
		t.Fatal(err)
	}
	name := "test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer admin.Close()
		if _, e := admin.Exec(ctx, "DROP SCHEMA "+name+" CASCADE"); e != nil {
			t.Error(e)
		}
	})
	cfg.ConnConfig.RuntimeParams["search_path"] = name
	cfg.MaxConns = 20
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err = migrations.Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
	opt, err := redis.ParseURL(os.Getenv("TEST_REDIS_URL"))
	if err != nil {
		t.Fatal(err)
	}
	opt.DialTimeout = 100 * time.Millisecond
	rc := redis.NewClient(opt)
	t.Cleanup(func() { rc.Close() })
	if err = rc.Ping(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	return &App{DB: db, Redis: rc, JWTSecret: strings.Repeat("a", 48), WebhookSecret: "whsec_aiopen_r2_test", RadiusKM: 3, Eval: true}
}

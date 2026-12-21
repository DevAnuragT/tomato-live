package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestWarmRedisReleasesConnections(t *testing.T) {
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		t.Skip("set TEST_REDIS_URL for integration tests")
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	opts.PoolSize, opts.MaxActiveConns = redisPoolSize, redisPoolSize
	opts.PipelinePoolSize = -1
	opts.MaxRetries = -1
	opts.ContextTimeoutEnabled = true
	client := redis.NewClient(opts)
	defer client.Close()
	if err := warmRedis(t.Context(), client); err != nil {
		t.Fatal(err)
	}
	stats := client.PoolStats()
	if stats.IdleConns != redisPoolSize || stats.TotalConns != redisPoolSize {
		t.Fatalf("expected %d idle connections, got %d of %d", redisPoolSize, stats.IdleConns, stats.TotalConns)
	}
	if err := client.Ping(t.Context()).Err(); err != nil {
		t.Fatal(err)
	}
}

func TestWarmRedisFailureIsBounded(t *testing.T) {
	offline := errors.New("unavailable")
	client := redis.NewClient(&redis.Options{
		MaxRetries: -1,
		Dialer:     func(context.Context, string, string) (net.Conn, error) { return nil, offline },
	})
	defer client.Close()
	start := time.Now()
	if err := warmRedis(t.Context(), client); err == nil {
		t.Fatal("expected failed warmup")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("warmup took %s", elapsed)
	}
}

// Re-enter main in a subprocess so a normal exit cannot hide a bind failure.
func TestBindFailure(t *testing.T) {
	if os.Getenv("TOMATO_TEST_BIND") == "1" {
		os.Args = os.Args[:1]
		main()
		return
	}
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("requires local database")
	}
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestBindFailure$")
	// Use a separate schema. Never initialize service state in the caller's database.
	db, err := pgx.Connect(t.Context(), os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	schema := fmt.Sprintf("test_bind_%d", time.Now().UnixNano())
	if _, err = db.Exec(t.Context(), "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer db.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
	cmd.Env = append(os.Environ(), "TOMATO_TEST_BIND=1", "PGOPTIONS=-c search_path="+schema,
		"DATABASE_URL="+os.Getenv("TEST_DATABASE_URL"), "REDIS_URL="+os.Getenv("TEST_REDIS_URL"),
		"JWT_SECRET="+strings.Repeat("a", 40), "PAYMENT_WEBHOOK_SECRET=fixture", "PORT="+strconv.Itoa(ln.Addr().(*net.TCPAddr).Port))
	output, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "address already in use") {
		t.Fatalf("%v: %s", err, output)
	}
}

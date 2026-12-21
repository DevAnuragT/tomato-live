package main

import (
	"context"
	"errors"
	"net"
	"os"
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

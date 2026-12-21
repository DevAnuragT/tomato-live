package app

import (
	"context"
	"github.com/go-chi/chi/v5"
	"github.com/redis/go-redis/v9"
	"net"
	"net/http"
	"sync"
	"time"
)

type bucket struct {
	tokens float64
	at     time.Time
}
type limiter struct {
	sync.Mutex
	local map[string]bucket
}

func (l *limiter) take(key string, n, cost int) bool {
	l.Lock()
	defer l.Unlock()
	if l.local == nil {
		l.local = make(map[string]bucket)
	}
	now := time.Now()
	b, ok := l.local[key]
	if !ok && len(l.local) >= 10000 {
		for k, v := range l.local {
			if now.Sub(v.at) > time.Minute {
				delete(l.local, k)
			}
		}
		if len(l.local) >= 10000 {
			return false
		}
	}
	b.tokens = min(float64(n), b.tokens+now.Sub(b.at).Minutes()*float64(n))
	b.at = now
	allowed := b.tokens >= float64(cost)
	if allowed {
		b.tokens -= float64(cost)
	}
	l.local[key] = b
	return allowed
}

var take = redis.NewScript(`
local t=redis.call('TIME')
local now=t[1]*1000000+t[2]
local n=tonumber(ARGV[1])
local data=redis.call('HMGET',KEYS[1],'tokens','at')
local tokens=math.min(n,(tonumber(data[1]) or n)+math.max(0,now-(tonumber(data[2]) or now))*n/60000000)
local cost=tonumber(ARGV[2])
if tokens<cost then return 0 end
redis.call('HSET',KEYS[1],'tokens',tokens-cost,'at',now)
redis.call('EXPIRE',KEYS[1],120)
return 1`)

func (a *App) allow(w http.ResponseWriter, r *http.Request, id string) bool {
	path := chiPath(r)
	n := map[string]int{"/api/support/ask": 12, "/api/orders": 150, "/api/eval/actors": 60, "/api/payments/webhook": 2000, "/api/riders/{id}/location": 120}[path]
	if n == 0 {
		n = 600
	}
	if id == "" {
		id = a.peer(r)
	}
	return a.charge(w, r, id, path, n, 1)
}

// The cloud API is private to Caddy, which replaces the header on every request.
// Direct deployments always use the socket address.
func (a *App) peer(r *http.Request) string {
	if a.BehindEdge {
		if ip := net.ParseIP(r.Header.Get("X-Tomato-Client")); ip != nil {
			return ip.String()
		}
	}
	id, _, _ := net.SplitHostPort(r.RemoteAddr)
	return id
}

func (a *App) charge(w http.ResponseWriter, r *http.Request, id, path string, n, cost int) bool {
	key := "tomato:quota:" + id + ":" + path
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Millisecond)
	defer cancel()
	v, err := take.Run(ctx, a.Redis, []string{key}, n, cost).Int()
	if err == nil && v == 1 || err != nil && a.limits.take(key, n, cost) {
		return true
	}
	w.Header().Set("Retry-After", "5")
	reject(w, r, fail(429, "RATE_LIMITED", "Try again later"))
	return false
}
func chiPath(r *http.Request) string {
	if c := chi.RouteContext(r.Context()); c != nil && c.RoutePattern() != "" {
		return c.RoutePattern()
	}
	return r.URL.Path
}

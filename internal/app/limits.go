package app

import (
	"context"
	"github.com/redis/go-redis/v9"
	"net"
	"net/http"
	"strings"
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

func (l *limiter) take(key string, n int) bool {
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
	allowed := b.tokens >= 1
	if allowed {
		b.tokens--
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
if tokens<1 then return 0 end
redis.call('HSET',KEYS[1],'tokens',tokens-1,'at',now)
redis.call('EXPIRE',KEYS[1],120)
return 1`)

func (a *App) allow(w http.ResponseWriter, r *http.Request, id string) bool {
	path := chiPath(r)
	n := map[string]int{"/api/support/ask": 12, "/api/orders": 150, "/api/eval/actors": 60, "/api/payments/webhook": 2000, "/api/riders/{id}/location": 120}[path]
	if n == 0 {
		n = 600
	}
	if id == "" {
		id, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	key := "tomato:quota:" + id + ":" + path
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Millisecond)
	defer cancel()
	v, err := take.Run(ctx, a.Redis, []string{key}, n).Int()
	if err == nil && v == 1 || err != nil && a.limits.take(key, n) {
		return true
	}
	w.Header().Set("Retry-After", "5")
	reject(w, r, fail(429, "RATE_LIMITED", "Try again later"))
	return false
}
func chiPath(r *http.Request) string {
	parts := strings.Split(r.URL.Path, "/")
	for i, p := range parts {
		if validID(p) {
			parts[i] = "{id}"
		}
	}
	return strings.Join(parts, "/")
}

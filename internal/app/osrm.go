package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

type cachedTime struct {
	seconds float64
	expires time.Time
}
type routerCache struct {
	sync.Mutex
	entries                map[string]cachedTime
	cooldown               time.Time
	flights                int
	hits, calls, fallbacks int
}

var roadHTTP = &http.Client{Timeout: 150 * time.Millisecond, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// Each cache key preserves direction, stop order and provider. Approximate
// coordinates to ~11 m so stationary riders can reuse recent route estimates.
func (c *routerCache) road(ctx context.Context, base string, from Point, path []stop) (float64, bool) {
	var b strings.Builder
	fmt.Fprintf(&b, "%s/route/v1/driving/%.4f,%.4f", strings.TrimRight(base, "/"), from.Lng, from.Lat)
	for _, s := range path {
		fmt.Fprintf(&b, ";%.4f,%.4f", s.Lng, s.Lat)
	}
	key := b.String()
	c.Lock()
	if v, ok := c.entries[key]; ok && time.Now().Before(v.expires) {
		c.hits++
		c.Unlock()
		return v.seconds, true
	}
	if time.Now().Before(c.cooldown) || c.flights >= 8 {
		c.fallbacks++
		c.Unlock()
		return 0, false
	}
	c.flights++
	c.calls++
	c.Unlock()
	seconds, ok := fetchRoute(ctx, key)
	c.Lock()
	defer c.Unlock()
	c.flights--
	if !ok {
		c.fallbacks++
		if ctx.Err() == nil {
			c.cooldown = time.Now().Add(5 * time.Second)
		}
		return 0, false
	}
	if c.entries == nil || len(c.entries) >= 4096 {
		c.entries = make(map[string]cachedTime)
	}
	c.entries[key] = cachedTime{seconds, time.Now().Add(30 * time.Second)}
	return seconds, true
}
func fetchRoute(ctx context.Context, key string) (float64, bool) {
	req, err := http.NewRequestWithContext(ctx, "GET", key+"?overview=false&steps=false", nil)
	if err != nil {
		return 0, false
	}
	res, err := roadHTTP.Do(req)
	if err != nil {
		return 0, false
	}
	defer res.Body.Close()
	var result struct {
		Code   string
		Routes []struct{ Duration *float64 }
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 65536)).Decode(&result) != nil || result.Code != "Ok" || len(result.Routes) == 0 {
		return 0, false
	}
	d := result.Routes[0].Duration
	if d == nil || *d < 0 || *d > 86400 {
		return 0, false
	}
	return *d, true
}
func (a *App) estimate(ctx context.Context, from Point, path []stop, speed float64) int {
	speed = max(5, min(60, speed))
	if base := os.Getenv("OSRM_URL"); base != "" && len(path) <= 4 {
		if seconds, ok := a.routing.road(ctx, base, from, path); ok {
			return int(math.Ceil(30*float64(len(path)) + seconds*max(.7, min(2, 25/speed))))
		}
	}
	return int(math.Ceil(measure(from, speed, path)[path[len(path)-1].Order].seconds))
}

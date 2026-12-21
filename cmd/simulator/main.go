// Command simulator drives an isolated evaluation deployment via HTTP only.
package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

type actor struct {
	ID, Token string
	Capacity  int
}
type offer struct {
	ID    string `json:"offer_id"`
	Order string `json:"order_id"`
}
type point struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}
type data = map[string]any

type run struct {
	base, secret              string
	lat, lng                  float64
	start                     time.Time
	hold                      time.Duration
	ignore                    bool
	client                    http.Client
	mu                        sync.Mutex
	timings                   map[string][]float64
	ready, accepted, observed map[string]time.Time
	skipped                   map[string]string
	done, errors, requests    int
	trace                     *json.Encoder
}

func (s *run) record(kind, id string, start time.Time, code int, err error) {
	end := time.Now()
	ms := float64(end.Sub(start)) / 1e6
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests++
	s.timings[kind] = append(s.timings[kind], ms)
	if s.trace != nil {
		if e := s.trace.Encode(data{"at": end.UTC(), "kind": kind, "id": id, "status": code, "ms": ms}); e != nil {
			log.Fatal(e)
		}
	}
	if err != nil {
		s.errors++
		log.Printf("%s %s: %v", kind, id, err)
		return
	}
	switch kind {
	case "READY":
		s.ready[id] = end
	case "accept":
		if _, ok := s.accepted[id]; ok {
			s.errors++
			log.Printf("duplicate acceptance: %s", id)
		}
		s.accepted[id] = end
	case "DELIVERED":
		s.done++
	}
}

func (s *run) call(kind, path string, user actor, id string, body, out any) bool {
	raw, err := json.Marshal(body)
	if err != nil {
		log.Fatal(err)
	}
	method := "POST"
	if body == nil {
		raw = nil
		method = "GET"
	}
	req, err := http.NewRequest(method, s.base+"/api/"+path, bytes.NewReader(raw))
	if err != nil {
		log.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if user.Token != "" {
		req.Header.Set("Authorization", "Bearer "+user.Token)
	}
	if kind == "create" {
		req.Header.Set("Idempotency-Key", id)
	}
	if kind == "payment" {
		t := time.Now().Unix()
		mac := hmac.New(sha256.New, []byte(s.secret))
		fmt.Fprintf(mac, "%d.", t)
		mac.Write(raw)
		req.Header.Set("X-Signature", fmt.Sprintf("t=%d,v1=%x", t, mac.Sum(nil)))
	}
	start := time.Now()
	resp, err := s.client.Do(req)
	code := 0
	if err == nil {
		defer resp.Body.Close()
		code = resp.StatusCode
		b, e := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		switch {
		case e != nil:
			err = e
		case code < 200 || code >= 300:
			err = fmt.Errorf("HTTP %d %.300s", code, b)
		case out != nil:
			err = json.Unmarshal(b, out)
		}
	}
	s.record(kind, id, start, code, err)
	return err == nil
}

func (s *run) status(a actor, id, state string) bool {
	return s.call(state, "orders/"+id+"/status", a, id, data{"status": state}, nil)
}

func (s *run) create(customer, restaurant actor, p point) {
	var o struct {
		ID, Status string
		Total      int64
	}
	if !s.call("create", "orders", customer, customer.ID, data{"restaurant_id": restaurant.ID, "total": 49900, "delivery_location": p}, &o) {
		return
	}
	if o.ID == "" || o.Total != 49900 || o.Status != "PLACED" {
		log.Fatal("invalid created order")
	}
	if !s.call("payment", "payments/webhook", actor{}, o.ID, data{"id": "sim-" + o.ID, "type": "payment.succeeded", "data": data{"order_id": o.ID, "amount": o.Total}}, nil) {
		return
	}
	if s.status(restaurant, o.ID, "ACCEPTED") {
		s.status(restaurant, o.ID, "READY")
	}
}

func (s *run) observe(o offer) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.observed[o.Order]; !ok {
		now := time.Now()
		s.observed[o.Order] = now
		if s.trace != nil {
			if err := s.trace.Encode(data{"at": now.UTC(), "kind": "offer_seen", "id": o.Order, "offer_id": o.ID}); err != nil {
				log.Fatal(err)
			}
		}
		if s.ignore {
			s.skipped[o.Order] = o.ID
		}
	}
	return s.skipped[o.Order] != o.ID
}

func (s *run) ping(a actor, p point) {
	s.call("location", "riders/"+a.ID+"/location", a, a.ID, p, nil)
}

func (s *run) ride(a actor, p point, phase float64, stop <-chan struct{}) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	active := map[string]time.Time{}
	picked := map[string]bool{}
	for tick := 1; ; tick++ {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		if tick%5 == 0 {
			angle := float64(tick) * .05
			s.ping(a, point{p.Lat + .001*(math.Sin(phase+angle)-math.Sin(phase)), p.Lng + .001*(math.Cos(phase+angle)-math.Cos(phase))})
		}
		for id, t := range active {
			if !picked[id] && time.Since(t) >= time.Second {
				picked[id] = s.status(a, id, "PICKED_UP")
			}
			if picked[id] && time.Since(t) >= 4*time.Second && time.Since(s.start) >= s.hold && s.status(a, id, "DELIVERED") {
				delete(active, id)
				delete(picked, id)
			}
		}
		var inbox struct{ Offers []offer }
		path := "riders/" + a.ID + "/offers"
		if !s.call("offers", path, a, a.ID, nil, &inbox) {
			continue
		}
		for _, o := range inbox.Offers {
			if s.observe(o) && s.call("accept", path+"/"+o.ID+"/accept", a, o.Order, data{}, nil) {
				active[o.Order] = time.Now()
				if len(active) > a.Capacity {
					log.Fatal("rider over capacity")
				}
			}
		}
	}
}

func summary(ms []float64) data {
	slices.Sort(ms)
	q := func(p float64) float64 { return math.Round(ms[int(math.Ceil(p*float64(len(ms))))-1]*1000) / 1000 }
	return data{"n": len(ms), "p50": q(.5), "p95": q(.95), "p99": q(.99), "max": q(1)}
}

func main() {
	s := &run{secret: os.Getenv("PAYMENT_WEBHOOK_SECRET"), timings: map[string][]float64{}, ready: map[string]time.Time{}, accepted: map[string]time.Time{}, observed: map[string]time.Time{}, skipped: map[string]string{}}
	n := flag.Int("orders", 200, "order count")
	r := flag.Int("riders", 100, "moving riders")
	seed := flag.Int64("seed", 42, "random seed")
	duration := flag.Duration("duration", 40*time.Second, "order release window")
	trace := flag.String("trace", "", "optional JSONL request trace")
	flag.StringVar(&s.base, "base-url", "http://localhost:8080", "isolated evaluation URL")
	flag.Float64Var(&s.lat, "lat", 19.076, "center latitude")
	flag.Float64Var(&s.lng, "lng", 72.8777, "center longitude")
	flag.DurationVar(&s.hold, "hold", 0, "withhold deliveries until this time after start")
	flag.BoolVar(&s.ignore, "ignore-first", false, "ignore each order's first offer")
	flag.Parse()
	if s.secret == "" || *r < 1 || *n < 1 || *r > 1000 || *n > 5000 || *duration < 0 {
		log.Fatal("set PAYMENT_WEBHOOK_SECRET and supply valid workload sizes")
	}
	if *trace != "" {
		f, err := os.Create(*trace)
		if err != nil {
			log.Fatal(err)
		}
		defer f.Close()
		s.trace = json.NewEncoder(f)
	}
	s.base = strings.TrimRight(s.base, "/")
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 128
	transport.MaxIdleConns = 128
	transport.MaxConnsPerHost = 128
	s.client = http.Client{Transport: transport, Timeout: 10 * time.Second}
	var pool struct{ Riders, Restaurants, Customers []actor }
	if !s.call("actors", "eval/actors", actor{}, "", data{"riders": *r, "restaurants": 10, "customers": *n, "near": point{s.lat, s.lng}, "rider_capacity": 2}, &pool) || len(pool.Riders) != *r || len(pool.Customers) != *n || len(pool.Restaurants) != 10 {
		log.Fatal("cannot initialize actors")
	}
	rng := rand.New(rand.NewSource(*seed))
	random := func(d float64) point { return point{s.lat + d*(2*rng.Float64()-1), s.lng + d*(2*rng.Float64()-1)} }
	stop := make(chan struct{})
	positions := make([]point, *r)
	var init, rides, orders sync.WaitGroup
	for i, a := range pool.Riders {
		positions[i] = random(.006)
		init.Go(func() { s.ping(a, positions[i]) })
	}
	init.Wait()
	// Capture the whole synchronized first wave before later pings can be
	// appended. Percentiles sort in place, so keep the aggregate independent.
	initial := slices.Clone(s.timings["location"])
	s.start = time.Now()
	for i, a := range pool.Riders {
		phase := rng.Float64() * 2 * math.Pi
		rides.Go(func() { s.ride(a, positions[i], phase, stop) })
	}
	slots := make(chan struct{}, 32)
	for i, c := range pool.Customers {
		time.Sleep(time.Until(s.start.Add(*duration * time.Duration(i) / time.Duration(*n))))
		slots <- struct{}{}
		p := random(.009)
		orders.Go(func() { defer func() { <-slots }(); s.create(c, pool.Restaurants[i%10], p) })
	}
	orders.Wait()
	deadline := s.start.Add(max(*duration, s.hold) + 90*time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		done := s.done == *n
		s.mu.Unlock()
		if done {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	close(stop)
	rides.Wait()
	elapsed := time.Since(s.start).Seconds()
	for kind, events := range map[string]map[string]time.Time{"ready_to_observed": s.observed, "ready_to_accept": s.accepted} {
		for id, t := range events {
			if start, ok := s.ready[id]; ok {
				s.timings[kind] = append(s.timings[kind], float64(t.Sub(start))/1e6)
			}
		}
	}
	stats := data{"location_initial": summary(initial)}
	if later := s.timings["location"][len(initial):]; len(later) > 0 {
		stats["location_later"] = summary(slices.Clone(later))
	}
	for k, ms := range s.timings {
		stats[k] = summary(ms)
	}
	out := data{"started": s.start.UTC(), "orders": *n, "riders": *r, "seed": *seed, "window_s": duration.Seconds(), "hold_s": s.hold.Seconds(), "ignore_first": s.ignore, "elapsed_s": elapsed, "requests": s.requests, "errors": s.errors, "ready": len(s.ready), "accepted": len(s.accepted), "delivered": s.done, "completed_per_s": float64(s.done) / elapsed, "latency_ms": stats}
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		log.Fatal(err)
	}
	if s.errors != 0 || s.done != *n || len(s.accepted) != *n {
		os.Exit(1)
	}
}

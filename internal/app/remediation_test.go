package app

import (
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWakeNewSupplyAndSmallCrossing(t *testing.T) {
	f := newFleet(t, 2)
	f.exec("UPDATE jobs SET attempts=5,search_km=5,run_at=now()+interval '30 seconds'")
	f.exec("UPDATE orders SET pickup_lat=.09 WHERE id=(SELECT id FROM orders LIMIT 1)")
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, httptest.NewRequest("POST", "/api/eval/actors", strings.NewReader(`{"customers":0,"restaurants":0,"riders":1,"rider_capacity":1,"near":{"lat":0.0449,"lng":0}}`)))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	f.assert("count(*)=1 FROM jobs WHERE run_at<=clock_timestamp()")
	f.call(f.value("SELECT id FROM riders"), "/location", `{"lat":0.0451,"lng":0}`, 200)
	f.assert("count(*)=2 FROM jobs WHERE run_at<=clock_timestamp()")
}

func TestCapacityDerivedAndOfferBound(t *testing.T) {
	f := newFleet(t, 2)
	r := f.add(0, 1)
	f.must(f.processOne(f.ctx))
	f.assert("reserved_count=1 FROM riders")
	for _, q := range []string{
		"UPDATE riders SET reserved_count=0",
		"INSERT INTO offers(order_id,rider_id,expires_at) SELECT id,'" + r + "',now() FROM orders WHERE id NOT IN (SELECT order_id FROM offers)",
		"INSERT INTO assignments(order_id,rider_id,offer_id) SELECT o.id,rider_id,f.id FROM orders o JOIN offers f ON o.id<>f.order_id",
	} {
		if _, err := f.DB.Exec(f.ctx, q); err == nil {
			t.Fatal(q)
		}
	}
	f.assert("reserved_count=1 AND active_count=0 FROM riders")
}

func TestDelayTimeline(t *testing.T) {
	f := newFleet(t, 1)
	r := f.add(0, 1)
	f.must(f.processOne(f.ctx))
	f.call(r, "/offers/"+f.value("SELECT id FROM offers")+"/accept", "", 200)
	id := f.value("SELECT id FROM orders")
	actor := Actor{f.value("SELECT customer_id FROM orders"), "customer"}
	check := func(want string) {
		s, e := f.readSnapshot(f.ctx, actor, id)
		f.must(e)
		if s.reason() != want {
			t.Fatalf("want %s got %s", want, s.reason())
		}
	}
	f.exec("UPDATE orders SET promised_at=created_at-interval '1 hour'")
	check("UNKNOWN")
	f.exec("UPDATE orders SET created_at=now()-interval '1 hour',promised_at=ready_at-interval '1 minute'")
	check("RESTAURANT_DELAY")
	f.exec("UPDATE orders SET promised_at=clock_timestamp()")
	check("UNKNOWN")
	f.call(r, "/api/orders/"+id+"/status", `{"status":"PICKED_UP"}`, 200)
	check("UNKNOWN")
	f.exec("UPDATE orders SET promised_at=clock_timestamp()")
	check("DELIVERY_DELAY")
}

func TestMixedTimeFence(t *testing.T) {
	f := newFleet(t, 0)
	r := f.add(0, 1)
	now := time.Now().UnixMilli()
	f.call(r, "/location", fmt.Sprintf(`{"lat":1,"lng":1,"timestamp":%d}`, now-20000), 200)
	f.call(r, "/location", `{"lat":2,"lng":1}`, 200)
	f.call(r, "/location", fmt.Sprintf(`{"lat":3,"lng":1,"timestamp":%d}`, now-10000), 409)
	f.assert("lat=2 AND heartbeat_version=3 AND last_seen_at=client_at FROM riders")
}

func TestZoneDefaultsAndReset(t *testing.T) {
	f := newFleet(t, 1)
	id := f.value("SELECT id FROM orders")
	f.exec("DELETE FROM jobs")
	f.must(f.transaction(f.ctx, func(tx pgx.Tx) error { return enqueue(f.ctx, tx, id) }))
	f.assert("priority=0 AND initial_km=.5 FROM jobs")
	f.exec("DELETE FROM jobs;UPDATE orders SET promised_at=now()")
	f.must(f.transaction(f.ctx, func(tx pgx.Tx) error { return enqueue(f.ctx, tx, id) }))
	f.assert("priority=.3 FROM jobs")
	f.exec("INSERT INTO zones(cell,ratio,updated_at) VALUES($1,10,now()-interval '1 hour')", zone(0, 0))
	f.add(0, 10)
	f.must(f.forecast(f.ctx))
	f.assert("ratio=.2 AND initial_km=.5 FROM zones")
}

func TestRiderRoutePrivacyAndFallback(t *testing.T) {
	f := newFleet(t, 2)
	r := f.add(0, 2)
	f.exec("UPDATE orders SET promised_at=now()-interval '1 minute',dropoff_lat=CASE WHEN idempotency_key='1' THEN -.015 ELSE .015 END")
	for range 2 {
		f.must(f.processOne(f.ctx))
		f.call(r, "/offers/"+f.value("select id from offers where status='PENDING'")+"/accept", "", 200)
	}
	id := f.value("select order_id from budgets where late_risk limit 1")
	get := func(actor Actor) orderView {
		token, err := f.Token(actor)
		f.must(err)
		req := httptest.NewRequest("GET", "/api/orders/"+id, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatal(w.Body)
		}
		var o orderView
		f.must(json.Unmarshal(w.Body.Bytes(), &o))
		return o
	}
	if o := get(Actor{r, "rider"}); len(o.Route) != 4 || o.Version != 2 || !o.Risk {
		t.Fatal(o)
	}
	if o := get(Actor{f.value("select customer_id from orders limit 1"), "customer"}); o.Route != nil || o.Version != 0 || o.Risk {
		t.Fatal(o)
	}
	f.call(r, "/api/orders/"+id+"/status", `{"status":"PICKED_UP"}`, 200)
	if o := get(Actor{r, "rider"}); len(o.Route) != 3 || o.Version != 3 {
		t.Fatal(o)
	}
}

func TestOrderHistoryAccessPath(t *testing.T) {
	f := newFleet(t, 1)
	tx, e := f.DB.Begin(f.ctx)
	f.must(e)
	defer tx.Rollback(f.ctx)
	_, e = tx.Exec(f.ctx, "SET LOCAL enable_seqscan=off")
	f.must(e)
	var plan string
	f.must(tx.QueryRow(f.ctx, `EXPLAIN (FORMAT JSON) SELECT rider_id FROM assignments WHERE order_id=$1 AND state IN ('ACTIVE','DELIVERED') LIMIT 1`, f.value("SELECT id FROM orders")).Scan(&plan))
	if !strings.Contains(plan, "order_rider_history") {
		t.Fatal(plan)
	}
}

func TestSharedVersionPollAndRelease(t *testing.T) {
	f := newFleet(t, 1)
	id := f.value("select id from orders")
	a, stop := f.subscribe(id)
	b, closeB := f.subscribe(id)
	f.watches.Lock()
	n := len(f.watches.watchers)
	f.watches.Unlock()
	if n != 1 {
		t.Fatal(n)
	}
	for _, ch := range []<-chan cursor{a, b} {
		select {
		case c := <-ch:
			if c.event <= 0 {
				t.Fatal(c)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no version")
		}
	}
	stop()
	closeB()
	deadline := time.Now().Add(time.Second)
	for {
		f.watches.Lock()
		done := !f.watches.running && len(f.watches.watchers) == 0
		f.watches.Unlock()
		if done {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("poller still running")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSpatialWrapAndForecastCoverage(t *testing.T) {
	f := newFleet(t, 1)
	f.exec("UPDATE orders SET pickup_lng=179.999")
	r := f.add(0, 1)
	f.exec("UPDATE riders SET lng=-179.999")
	f.must(f.processOne(f.ctx))
	f.assert("rider_id=$1 FROM offers", r)
	f.exec(`INSERT INTO orders(customer_id,restaurant_id,pickup_lat,pickup_lng,dropoff_lat,dropoff_lng,total,idempotency_key,request_hash,ready_at)
 SELECT customer_id,restaurant_id,0,0,0,0,1,'more-'||n,'x',now() FROM orders,generate_series(1,8200) n`)
	f.must(f.forecast(f.ctx))
	f.assert("ratio=8200 FROM zones WHERE cell=$1", zone(0, 0))
}

func TestEvaluationBoundaryAndCost(t *testing.T) {
	f := newFleet(t, 0)
	f.must(f.CheckEnvironment(f.ctx))
	f.Eval = false
	if f.CheckEnvironment(f.ctx) == nil {
		t.Fatal("environment reused")
	}
	req := httptest.NewRequest("POST", "/api/eval/actors", nil)
	req.Header.Set("X-Tomato-Client", "192.0.2.33")
	if f.peer(req) == "192.0.2.33" {
		t.Fatal("untrusted header")
	}
	f.BehindEdge = true
	if f.peer(req) != "192.0.2.33" {
		t.Fatal("missing trusted peer")
	}
	f.Eval = true
	if !f.charge(httptest.NewRecorder(), req, f.peer(req), "seed-actors", 15000, 15000) {
		t.Fatal("fresh quota")
	}
	w := httptest.NewRecorder()
	req.Body = io.NopCloser(strings.NewReader(`{"customers":5000,"riders":0,"restaurants":0,"near":{"lat":0,"lng":0},"rider_capacity":1}`))
	f.h.ServeHTTP(w, req)
	if w.Code != 429 {
		t.Fatal(w.Code)
	}
	f.assert("count(*)=2 FROM actors")
}

func TestIntentPrivacy(t *testing.T) {
	for _, q := range []string{"Meet Alex at Orchard Lane", "मेरा पता राज मार्ग", "Asha@example.org +123456"} {
		if modelQuestion(q) != "order status" {
			t.Fatal(modelQuestion(q))
		}
	}
	if got := modelQuestion("Where is my order? Alex at Orchard Lane"); got != "where is my order?" {
		t.Fatal(got)
	}
}

func TestDocsOffline(t *testing.T) {
	router := new(App).Handler()
	for _, path := range []string{"/docs", "/docs/swagger-ui.css", "/docs/swagger-ui-bundle.js", "/docs/init.js", "/openapi.json"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || w.Body.Len() < 40 {
			t.Fatal(path, w.Code)
		}
		if path == "/docs" && (strings.Contains(w.Body.String(), "https:") || !strings.Contains(w.Body.String(), "/docs/swagger-ui-bundle.js") || w.Header().Get("Content-Security-Policy") == "") {
			t.Fatal(w.Body)
		}
	}
}

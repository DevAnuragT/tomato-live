package app

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBatchAndSurge(t *testing.T) {
	f := newFleet(t, 5)
	f.exec("UPDATE orders SET dropoff_lat=.012")
	r := f.add(.001, 2)
	f.add(.002, 1)
	f.must(f.forecast(f.ctx))
	f.assert("min(initial_km)=2 AND min(priority)>=.2 FROM jobs")
	f.exec("UPDATE orders SET ready_at=now()-interval '16 min' WHERE idempotency_key='5'")
	f.exec("UPDATE jobs SET priority=0 WHERE order_id=(SELECT id FROM orders WHERE idempotency_key='5')")
	for i := 0; i < 2; i++ {
		f.must(f.processOne(f.ctx))
		if i == 0 {
			f.assert("idempotency_key='5' FROM orders JOIN offers ON offers.order_id=orders.id")
		}
		offer := f.value("SELECT id FROM offers WHERE status='PENDING' AND rider_id=$1", r)
		f.call(r, "/offers/"+offer+"/accept", "", 200)
	}
	f.assert("count(*)=1 AND bool_and(planned_km<=.85*baseline_km) FROM batches")
	f.assert("route_version=2 AND jsonb_array_length(route)=4 FROM riders WHERE id=$1", r)
	f.assert("max(used_seconds)>0 AND bool_and(used_seconds<=original_seconds*.25) FROM budgets")
	var path []stop
	f.must(f.DB.QueryRow(f.ctx, "SELECT route FROM riders WHERE id=$1", r).Scan(&path))
	first, e := f.ETA(f.ctx, r, path[2].Order)
	f.must(e)
	second, e := f.ETA(f.ctx, r, path[3].Order)
	f.must(e)
	if second-first != 30 {
		t.Fatal(first, second)
	}
}
func TestBatchConstraints(t *testing.T) {
	start := Point{}
	one := []stop{{"a", "pickup", start}, {"a", "dropoff", Point{.01, 0}}}
	for _, lat := range []float64{-.01, .01} {
		two := []stop{{"b", "pickup", start}, {"b", "dropoff", Point{lat, 0}}}
		limits := map[string]protection{"a": {measure(start, 25, one)["a"], 0}, "b": {measure(start, 25, two)["b"], 480}}
		path, _, _ := choose(start, 25, one, two, limits)
		if path != nil {
			t.Fatalf("overdue/exhausted budget or opposite route accepted: %v", path)
		}
	}
	n := 0
	interleave(one, one, nil, func([]stop) { n++ })
	if n != 6 {
		t.Fatal(n)
	}
}
func TestDistributedQuota(t *testing.T) {
	f := newFleet(t, 0)
	r := f.add(.001, 2)
	token, err := f.Token(Actor{r, "rider"})
	f.must(err)
	second := f.Handler()
	for i := 0; i < 121; i++ {
		req := httptest.NewRequest("POST", "/api/riders/"+r+"/location", strings.NewReader(`{"lat":0,"lng":0}`))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		if i%2 == 0 {
			f.h.ServeHTTP(w, req)
		} else {
			second.ServeHTTP(w, req)
		}
		if i < 120 && w.Code != 200 || i == 120 && (w.Code != 429 || w.Header().Get("Retry-After") == "") {
			t.Fatal(i, w.Code)
		}
	}
	time.Sleep(550 * time.Millisecond)
	f.call(r, "/location", `{"lat":0,"lng":0}`, 200)
}

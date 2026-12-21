package app

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fleet struct {
	*App
	t   *testing.T
	ctx context.Context
	h   http.Handler
}

func newFleet(t *testing.T, n int) *fleet {
	a := testApp(t)
	f := &fleet{a, t, t.Context(), a.Handler()}
	f.exec(`INSERT INTO actors(role,lat,lng) VALUES('restaurant',0,0),('customer',0,0)`)
	f.exec(`WITH ready AS (INSERT INTO orders(customer_id,restaurant_id,pickup_lat,pickup_lng,dropoff_lat,dropoff_lng,status,payment_status,total,idempotency_key,request_hash,ready_at)
 SELECT c.id,r.id,0,0,.005,.005,'READY','PAID',1,i::text,'hash',clock_timestamp()
 FROM actors c,actors r,generate_series(1,$1::int) i WHERE c.role='customer' AND r.role='restaurant' RETURNING id)
 INSERT INTO jobs(order_id) SELECT id FROM ready`, n)
	return f
}
func (f *fleet) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.DB.Exec(f.ctx, q, args...); err != nil {
		f.t.Fatal(err)
	}
}
func (f *fleet) value(q string, args ...any) string {
	f.t.Helper()
	var v string
	if err := f.DB.QueryRow(f.ctx, q, args...).Scan(&v); err != nil {
		f.t.Fatal(err)
	}
	return v
}
func (f *fleet) add(lat float64, capacity int) string {
	return f.value(`WITH a AS (INSERT INTO actors(role,lat,lng) VALUES('rider',$1,0) RETURNING id)
 INSERT INTO riders(id,lat,lng,capacity) SELECT id,$1,0,$2 FROM a RETURNING id`, lat, capacity)
}
func (f *fleet) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}
func (f *fleet) call(id, path, body string, want int) {
	f.t.Helper()
	jwt, err := f.Token(Actor{id, "rider"})
	if err != nil {
		f.t.Error(err)
		return
	}
	method := "POST"
	if path == "/offers" {
		method = "GET"
	}
	if !strings.HasPrefix(path, "/api/") {
		path = "/api/riders/" + id + path
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+jwt)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != want {
		f.t.Errorf("%s got %d want %d: %s", path, w.Code, want, w.Body)
	}
}
func (f *fleet) assert(q string, args ...any) {
	f.t.Helper()
	var ok bool
	if err := f.DB.QueryRow(f.ctx, "SELECT "+q, args...).Scan(&ok); err != nil || !ok {
		f.t.Fatalf("assert %s: %v", q, err)
	}
}
func (f *fleet) batch(n int, fn func()) {
	var wg sync.WaitGroup
	for range n {
		wg.Go(fn)
	}
	wg.Wait()
}
func TestDispatchCapacityAndRaces(t *testing.T) {
	f := newFleet(t, 100)
	rider := f.add(.001, 2)
	f.batch(100, func() {
		err := f.processOne(f.ctx)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Error(err)
		}
	})
	f.assert("count(*)=2 FROM offers WHERE status='PENDING'")
	f.assert("reserved_count=2 AND active_count=0 FROM riders")
	offer := f.value("SELECT id FROM offers LIMIT 1")
	path := "/offers/" + offer + "/accept"
	f.batch(100, func() { f.call(rider, path, "", 200) })
	f.assert("count(*)=1 FROM assignments")
	f.assert("reserved_count=1 AND active_count=1 FROM riders")
	if _, err := f.DB.Exec(f.ctx, "UPDATE riders SET reserved_count=2"); err == nil {
		t.Fatal("capacity check missing")
	}
	if _, err := f.DB.Exec(f.ctx, "INSERT INTO offers(order_id,rider_id,expires_at) SELECT order_id,rider_id,expires_at FROM offers WHERE status='PENDING'"); err == nil {
		t.Fatal("duplicate pending offer")
	}
	order := f.value("SELECT order_id FROM assignments")
	f.call(rider, "/api/orders/"+order+"/status", `{"status":"PICKED_UP"}`, 200)
	f.exec("UPDATE riders SET last_seen_at=now()-interval '60 seconds'")
	f.must(f.sweep(f.ctx))
	f.assert("reserved_count=0 AND active_count=1 FROM riders")
	f.call(rider, "/location", `{"lat":0,"lng":0}`, 200)
	f.call(rider, "/api/orders/"+order+"/status", `{"status":"DELIVERED"}`, 200)
	f.call(rider, "/api/orders/"+order+"/status", `{"status":"DELIVERED"}`, 200)
	f.assert("active_count=0 FROM riders")
}
func TestDispatchRecovery(t *testing.T) {
	f := newFleet(t, 1)
	r := f.add(.001, 1)
	s := f.add(.002, 1)
	f.add(.04, 1)
	f.exec("UPDATE jobs SET lease_token=gen_random_uuid(),lease_until=now()+interval '5 seconds'")
	if err := f.processOne(f.ctx); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	f.exec("UPDATE jobs SET lease_until=now()-interval '1 second'")
	f.exec("UPDATE riders SET last_seen_at=now()-interval '60 seconds' WHERE id=$1", r)
	f.must(f.processOne(f.ctx))
	f.assert("rider_id=$1 FROM offers", s)
	offer := f.value("SELECT id FROM offers")
	f.call(r, "/offers/"+offer+"/accept", "", 404)
	f.call(s, "/offers/"+offer+"/accept", "", 200)
	f.exec("UPDATE riders SET last_seen_at=now()-interval '60 seconds'")
	f.must(f.sweep(f.ctx))
	f.must(f.sweep(f.ctx))
	f.assert("state='REVOKED' FROM assignments")
	f.call(s, "/offers/"+offer+"/accept", "", 409)
	f.must(f.processOne(f.ctx))
	f.assert("attempts=1 FROM jobs")
	ping := fmt.Sprintf(`{"lat":0,"lng":0,"timestamp":%d}`, time.Now().UnixMilli())
	f.call(r, "/location", ping, 200)
	f.call(r, "/location", ping, 409)
	f.call(r, "/location", `{"lat":90,"lng":0}`, 400)
	f.assert("heartbeat_version=2 FROM riders WHERE id=$1", r)
	if _, err := f.Redis.ZScore(f.ctx, geoKeys[1], r).Result(); err != nil {
		t.Fatal(err)
	}
	f.must(f.processOne(f.ctx))
	f.assert("rider_id=$1 FROM offers WHERE status='PENDING'", r)
	f.assert("active_count=0 AND reserved_count=0 FROM riders WHERE id=$1", s)
}
func TestDispatchWallClock(t *testing.T) {
	if testing.Short() {
		t.Skip("real 30s boundary")
	}
	t.Parallel()
	f := newFleet(t, 2)
	near := f.add(.001, 2)
	far := f.add(.002, 1)
	f.must(f.processOne(f.ctx))
	f.must(f.processOne(f.ctx))
	f.assert("count(*)=2 FROM offers WHERE rider_id=$1 AND expires_at-created_at=interval '30 seconds'", near)
	first := f.value("SELECT id FROM offers ORDER BY created_at LIMIT 1")
	second := f.value("SELECT id FROM offers ORDER BY created_at DESC LIMIT 1")
	time.Sleep(29 * time.Second)
	f.call(near, "/offers", "", 200)
	f.call(near, "/offers/"+first+"/accept", "", 200)
	f.assert("count(*)=0 FROM offers WHERE rider_id=$1", far)
	tx, err := f.DB.Begin(f.ctx)
	f.must(err)
	defer tx.Rollback(context.Background())
	f.must(lockRider(f.ctx, tx, near))
	done := make(chan bool)
	go func() { defer close(done); f.call(near, "/offers/"+second+"/accept", "", 409) }()
	// Observe a real waiter on this session before crossing the database deadline.
	for {
		var waiting, valid bool
		f.must(f.DB.QueryRow(f.ctx, `SELECT EXISTS(SELECT FROM pg_stat_activity WHERE $2::int=ANY(pg_blocking_pids(pid)) AND wait_event_type='Lock'),
        expires_at>clock_timestamp() FROM offers WHERE id=$1`, second, tx.Conn().PgConn().PID()).Scan(&waiting, &valid))
		if !valid {
			t.Fatal("accept was not blocked before expiry")
		}
		if waiting {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	for {
		var expired bool
		f.must(tx.QueryRow(f.ctx, "SELECT expires_at<=clock_timestamp() FROM offers WHERE id=$1", second).Scan(&expired))
		if expired {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.must(tx.Commit(f.ctx))
	<-done
	f.must(f.processOne(f.ctx))
	f.must(f.processOne(f.ctx))
	f.assert("rider_id=$1 FROM offers WHERE status='PENDING'", far)
	f.assert("active_count=1 AND reserved_count=0 FROM riders WHERE id=$1", near)
	f.call(near, "/offers/"+first+"/accept", "", 200)
}

func TestDispatchDuplicateWakeAndRadius(t *testing.T) {
	f := newFleet(t, 1)
	r := f.add(.021, 1) // ~2.34 km, outside the initial 500m.
	f.add(.024, 1)
	f.exec("UPDATE riders SET last_seen_at=clock_timestamp()-interval '59 seconds' WHERE id=$1", r)
	f.must(f.processOne(f.ctx))
	f.assert("rider_id=$1 FROM offers", r)
	f.exec("UPDATE riders SET last_seen_at=clock_timestamp()")
	f.batch(100, func() {
		if _, err := f.DB.Exec(f.ctx, "INSERT INTO jobs(order_id) SELECT id FROM orders ON CONFLICT DO NOTHING"); err != nil {
			t.Error(err)
		}
		if err := f.processOne(f.ctx); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Error(err)
		}
	})
	f.assert("count(*)=1 FROM offers")
	f.assert("sum(reserved_count)=1 FROM riders")
	f.exec("UPDATE jobs SET run_at=clock_timestamp(),initial_km=2")
	f.must(f.processOne(f.ctx)) // a spurious early delivery must not shorten the window
	f.assert("run_at=expires_at FROM jobs JOIN offers USING(order_id)")
	f.assert("status='PENDING' FROM offers")
}

func TestDispatchBackpressureAndRedisLoss(t *testing.T) {
	f := newFleet(t, 2)
	r := f.add(.001, 1)
	f.add(.04, 1)
	f.must(f.Redis.Close()) // local client only, no shared service interruption
	f.call(r, "/location", `{"lat":0,"lng":0}`, 200)
	f.must(f.processOne(f.ctx))
	f.must(f.processOne(f.ctx))
	f.assert("count(*)=1 FROM jobs WHERE attempts=1 AND run_at>clock_timestamp()")
	offer := f.value("SELECT id FROM offers")
	f.call(r, "/offers/"+offer+"/accept", "", 200)
	order := f.value("SELECT order_id FROM offers")
	for _, status := range []string{"PICKED_UP", "DELIVERED"} {
		f.call(r, "/api/orders/"+order+"/status", fmt.Sprintf(`{"status":"%s"}`, status), 200)
	}
	f.assert("run_at<=clock_timestamp() FROM jobs")
	f.must(f.processOne(f.ctx))
	f.assert("reserved_count=1 AND active_count=0 FROM riders WHERE id=$1", r)
	f.assert("count(*)=1 FROM offers WHERE status='PENDING' AND order_id<>$1", order)
}

func TestDispatchOfflineAndHeartbeatRace(t *testing.T) {
	f := newFleet(t, 1)
	rider := f.add(.001, 1)
	f.must(f.processOne(f.ctx))
	f.exec("UPDATE riders SET last_seen_at=clock_timestamp()-interval '60 seconds'")
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := f.sweep(f.ctx); err != nil {
			t.Error(err)
		}
	})
	wg.Go(func() { f.call(rider, "/location", `{"lat":0,"lng":0}`, 200) })
	wg.Wait()
	f.assert("last_seen_at>clock_timestamp()-interval '60 seconds' FROM riders")
	f.assert("reserved_count=(SELECT count(*) FROM offers WHERE status='PENDING') FROM riders")
	f.assert("count(*)=1 FROM jobs")
	f.assert("status IN ('PENDING','OFFLINE') FROM offers")
}

func TestDispatchExpiryVsCancellation(t *testing.T) {
	f := newFleet(t, 1)
	f.add(.001, 1)
	f.must(f.processOne(f.ctx))
	f.exec("UPDATE offers SET expires_at=clock_timestamp(); UPDATE jobs SET run_at=clock_timestamp()")
	id := f.value("SELECT id FROM orders")
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := f.processOne(f.ctx); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Error(err)
		}
	})
	wg.Go(func() {
		err := f.transaction(f.ctx, func(tx pgx.Tx) error {
			var restaurant string
			if err := tx.QueryRow(f.ctx, "SELECT restaurant_id FROM orders WHERE id=$1 FOR UPDATE", id).Scan(&restaurant); err != nil {
				return err
			}
			return applyTransition(f.ctx, tx, id, "CANCELLED", Actor{restaurant, "restaurant"})
		})
		if err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	f.assert("status='CANCELLED' AND payment_status='REFUND_PENDING' FROM orders")
	f.assert("reserved_count=0 AND active_count=0 FROM riders")
	f.assert("count(*)=0 FROM jobs")
	f.assert("status IN ('EXPIRED','CANCELLED') FROM offers")
}

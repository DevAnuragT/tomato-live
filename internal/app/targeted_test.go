package app

import (
	"testing"
	"time"
)

func TestEmptySearchBackoffAndMissedWake(t *testing.T) {
	f := newFleet(t, 1)
	for _, band := range [][2]float64{{2, 2.4}, {4, 4.8}, {7, 8}, {7, 8}} {
		f.exec("UPDATE jobs SET run_at=clock_timestamp()")
		before := f.value("SELECT clock_timestamp()::text")
		f.must(f.processOne(f.ctx))
		f.assert(`run_at >= $1::timestamptz + $2::float8*interval '1s' AND
   run_at <= clock_timestamp()+$3::float8*interval '1s' FROM jobs`, before, band[0], band[1])
	}
	// A supply event skips the locked job. No more movement to rescue it.
	tx, err := f.DB.Begin(f.ctx)
	f.must(err)
	defer tx.Rollback(f.ctx)
	_, err = tx.Exec(f.ctx, "SELECT order_id FROM jobs FOR UPDATE")
	f.must(err)
	r := f.add(.001, 1)
	f.call(r, "/location", `{"lat":0,"lng":0}`, 200)
	f.must(tx.Commit(f.ctx))
	f.assert("run_at>clock_timestamp() FROM jobs")
	deadline := time.Now().Add(9 * time.Second)
	for f.value("select (run_at>clock_timestamp())::text from jobs") == "true" {
		if time.Now().After(deadline) {
			t.Fatal("missed wake starved job")
		}
		time.Sleep(50 * time.Millisecond)
	}
	f.must(f.processOne(f.ctx))
	f.assert("attempts=0 AND run_at=expires_at AND expires_at-created_at=interval '30 seconds' FROM jobs JOIN offers USING(order_id)")
	// Even a spurious early delivery with a high retry count must use expiry.
	f.exec("UPDATE jobs SET attempts=20,run_at=now()")
	f.must(f.processOne(f.ctx))
	f.assert("attempts=0 AND run_at=expires_at AND status='PENDING' FROM jobs JOIN offers USING(order_id)")
}

func TestWakeAfterBackoffPreservesUrgentFIFO(t *testing.T) {
	f := newFleet(t, 130)
	f.exec("UPDATE orders SET ready_at=now()-interval '20 minutes' WHERE idempotency_key='1'")
	f.exec(`UPDATE jobs SET attempts=9,run_at=now()+interval '8 seconds',
 priority=CASE WHEN ready_since<now()-interval '15 minutes' THEN 0 ELSE 1 END`)
	r := f.add(.01, 1)
	f.call(r, "/location", `{"lat":0,"lng":0}`, 200)
	f.assert("count(*)=128 FROM jobs WHERE run_at<=now()")
	f.must(f.processOne(f.ctx))
	f.assert("idempotency_key='1' FROM offers f JOIN orders o ON f.order_id=o.id")
}

func TestSuspendedFleetCustodyAndRecovery(t *testing.T) {
	f := newFleet(t, 2)
	r := f.add(0, 2)
	for range 2 {
		f.must(f.processOne(f.ctx))
		f.call(r, "/offers/"+f.value("SELECT id FROM offers WHERE status='PENDING'")+"/accept", "", 200)
	}
	id := f.value("SELECT id FROM orders LIMIT 1")
	f.call(r, "/api/orders/"+id+"/status", `{"status":"PICKED_UP"}`, 200)
	customer := Actor{f.value("SELECT customer_id FROM orders LIMIT 1"), "customer"}
	check := func(stale bool) {
		s, e := f.readSnapshot(f.ctx, customer, id)
		f.must(e)
		f.addETA(f.ctx, &s)
		if s.Rider == nil || *s.Rider != r || s.Status != "PICKED_UP" || s.Stale != stale || (s.ETA == nil) != stale {
			t.Fatalf("invalid custody snapshot %+v", s)
		}
	}
	check(false)
	f.exec("UPDATE riders SET last_seen_at=now()-interval '306 seconds'")
	check(true)
	f.must(f.sweep(f.ctx))
	f.assert("count(*)=1 FROM assignments WHERE state='REVOKED'")
	check(true)
	f.call(r, "/location", `{"lat":0.001,"lng":0}`, 200)
	check(false)
	f.assert("active_count=1 AND reserved_count=0 FROM riders")
}

func TestSequentialSavingIsNotBatch(t *testing.T) {
	// The second pickup is exactly at the first destination. Sequential
	// service would save distance, but only the shared route is a batch.
	start, mid, end := Point{}, Point{.01, 0}, Point{.02, 0}
	old := []stop{{"a", "pickup", start}, {"a", "dropoff", mid}}
	extra := []stop{{"b", "pickup", mid}, {"b", "dropoff", end}}
	limits := map[string]protection{"a": {measure(start, 25, old)["a"], 0}, "b": {measure(start, 25, extra)["b"], 480}}
	if path, _, _ := choose(start, 25, old, extra, limits); path != nil {
		t.Fatal(path)
	}
	limits["a"] = protection{limits["a"].solo, 480}
	path, _, _ := choose(start, 25, old, extra, limits)
	if len(path) != 4 || path[1].Kind != "pickup" {
		t.Fatal(path)
	}
}

func TestReassignedSequentialRiskUsesCurrentSolo(t *testing.T) {
	f := newFleet(t, 2)
	r := f.add(0, 2)
	f.add(.002, 2)
	f.exec("UPDATE orders SET dropoff_lat=.004,dropoff_lng=0")
	f.must(f.processOne(f.ctx))
	f.call(r, "/offers/"+f.value("SELECT id FROM offers")+"/accept", "", 200)
	// Preserve a large original allowance after revocation. This short
	// replacement trip now has a much smaller current delay allowance.
	f.exec("INSERT INTO budgets(order_id,original_seconds) SELECT order_id,2000 FROM jobs")
	f.must(f.processOne(f.ctx))
	f.call(r, "/offers/"+f.value("SELECT id FROM offers WHERE status='PENDING'")+"/accept", "", 200)
	f.assert("late_risk AND used_seconds=0 FROM budgets WHERE original_seconds=2000")
	f.assert("count(*)=0 FROM batches")
	f.assert("active_count=2 FROM riders WHERE id=$1", r)
}

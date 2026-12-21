package app

import (
	"github.com/jackc/pgx/v5"
	"testing"
)

// Simulate a crash at the SQL boundary. The order, queue and durable event must
// all roll back. A later retry can transition and replay the journal normally.
func TestReadyRollbackAndJournal(t *testing.T) {
	f := newFleet(t, 1)
	f.exec("DELETE FROM jobs;UPDATE orders SET status='ACCEPTED',ready_at=NULL")
	order := f.value("SELECT id FROM orders")
	actor := Actor{f.value("SELECT restaurant_id FROM orders"), "restaurant"}
	tx, err := f.DB.Begin(f.ctx)
	f.must(err)
	defer tx.Rollback(f.ctx)
	f.must(applyTransition(f.ctx, tx, order, "READY", actor))
	f.must(tx.Rollback(f.ctx))
	f.assert("status='ACCEPTED' AND NOT EXISTS(SELECT FROM jobs) FROM orders")
	f.assert("status='ACCEPTED' FROM events ORDER BY id DESC LIMIT 1")
	f.must(f.transaction(f.ctx, func(tx pgx.Tx) error { return applyTransition(f.ctx, tx, order, "READY", actor) }))
	f.assert("count(*)=1 FROM jobs")
	f.assert("status='READY' FROM events ORDER BY id DESC LIMIT 1")
}
func TestSimultaneousRouteInsertions(t *testing.T) {
	f := newFleet(t, 2)
	rider := f.add(.001, 2)
	f.must(f.processOne(f.ctx))
	f.must(f.processOne(f.ctx))
	a := f.value("SELECT id FROM offers ORDER BY id LIMIT 1")
	b := f.value("SELECT id FROM offers ORDER BY id DESC LIMIT 1")
	done := make(chan struct{})
	go func() { defer close(done); f.call(rider, "/offers/"+a+"/accept", "", 200) }()
	f.call(rider, "/offers/"+b+"/accept", "", 200)
	<-done
	f.assert("active_count=2 AND reserved_count=0 AND route_version=2 AND jsonb_array_length(route)=4 FROM riders")
	f.assert("count(distinct s->>'order_id')=2 FROM riders,jsonb_array_elements(route) s")
	if _, err := f.DB.Exec(f.ctx, "INSERT INTO assignments(order_id,rider_id,offer_id) SELECT order_id,rider_id,offer_id FROM assignments LIMIT 1"); err == nil {
		t.Fatal("duplicate assignment")
	}
}

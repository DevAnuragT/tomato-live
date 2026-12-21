package app

import (
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
	// A different offer avoids tripping the independent offer_id key.
	_, err := f.DB.Exec(f.ctx, `WITH extra AS (
        INSERT INTO offers(order_id,rider_id,status,expires_at)
        SELECT order_id,rider_id,'ACCEPTED',now()+interval '30 seconds' FROM assignments LIMIT 1 RETURNING *)
        INSERT INTO assignments(order_id,rider_id,offer_id) SELECT order_id,rider_id,id FROM extra`)
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "23505" || pg.ConstraintName != "one_active" {
		t.Fatalf("expected one_active, got %v", err)
	}

}

// Drop the actual client connection after a reservation has been written but
// before COMMIT. The durable lease remains, while all in-flight changes vanish.
func TestLostWorkerConnection(t *testing.T) {
	f := newFleet(t, 1)
	f.add(.001, 1)
	f.exec("UPDATE jobs SET lease_token=gen_random_uuid(),lease_until=clock_timestamp()+interval '5 seconds'")
	j := job{id: f.value("SELECT order_id FROM jobs"), token: f.value("SELECT lease_token FROM jobs"), initialKM: .5}
	conn, err := f.DB.Acquire(f.ctx)
	f.must(err)
	defer conn.Release()
	tx, err := conn.Begin(f.ctx)
	f.must(err)
	_, err = tx.Exec(f.ctx, "SELECT id FROM orders FOR UPDATE; SELECT order_id FROM jobs FOR UPDATE")
	f.must(err)
	f.must(f.reserve(f.ctx, tx, j, 0, 0, 1))
	var count int
	f.must(tx.QueryRow(f.ctx, "SELECT count(*) FROM offers").Scan(&count))
	if count != 1 {
		t.Fatal(count)
	}
	f.must(conn.Conn().Close(f.ctx))
	f.assert("count(*)=0 FROM offers")
	f.assert("reserved_count=0 FROM riders")
	f.exec("UPDATE jobs SET lease_until=now()-interval '1 second'")
	f.must(f.processOne(f.ctx))
	f.assert("count(*)=1 FROM offers WHERE status='PENDING'")
	f.assert("reserved_count=1 FROM riders")
}

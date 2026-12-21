-- Apply the upgrade to populated pre-003 data in a disposable transaction.
\set ON_ERROR_STOP on
BEGIN;
CREATE SCHEMA audit_upgrade;
SET LOCAL search_path TO audit_upgrade;
\ir ../migrations/001.sql
\ir ../migrations/002.sql
INSERT INTO actors(role,lat,lng) VALUES('restaurant',0,0),('customer',0,0),('rider',0,0);
INSERT INTO riders(id,capacity,lat,lng) SELECT id,2,0,0 FROM actors WHERE role='rider';
INSERT INTO orders(customer_id,restaurant_id,pickup_lat,pickup_lng,dropoff_lat,dropoff_lng,
                  total,status,payment_status,ready_at,idempotency_key,request_hash)
 SELECT c.id,r.id,0,0,0,0,1,'READY','PAID',now(),n::text,'hash'
 FROM actors c,actors r,generate_series(1,20000)n WHERE c.role='customer' AND r.role='restaurant';
INSERT INTO offers(order_id,rider_id,status,expires_at)
 SELECT o.id,r.id,'ACCEPTED',now()+interval '30 seconds' FROM orders o,riders r
 WHERE o.idempotency_key::int<=15000;
INSERT INTO assignments(order_id,rider_id,offer_id,state)
 SELECT f.order_id,f.rider_id,f.id,CASE WHEN o.idempotency_key='1' THEN 'ACTIVE' ELSE 'DELIVERED' END
 FROM offers f JOIN orders o ON f.order_id=o.id;
INSERT INTO offers(order_id,rider_id,expires_at)
 SELECT o.id,r.id,now()+interval '30 seconds' FROM orders o,riders r WHERE o.idempotency_key='15001';
INSERT INTO jobs(order_id) SELECT id FROM orders WHERE idempotency_key::int>15000;
INSERT INTO zones(cell,ratio,initial_km) VALUES('quiet',0,2);
\ir ../migrations/003.sql
DO $$
BEGIN
 IF NOT EXISTS (SELECT FROM riders WHERE active_count=1 AND reserved_count=1)
 OR EXISTS (SELECT FROM jobs WHERE ready_since IS NULL)
 OR NOT EXISTS (SELECT FROM zones WHERE initial_km=.5)
 OR NOT EXISTS (SELECT FROM service_environment WHERE evaluation)
 THEN RAISE EXCEPTION 'populated upgrade lost an invariant'; END IF;
END $$;
SELECT 'reconciled counts, ages, radius and evaluation mode' AS upgrade;
WITH inserted AS (
 INSERT INTO actors(role,lat,lng)
 SELECT 'rider',0,case when n=1 then .001 else 3+(.001*n) end FROM generate_series(1,20000)n
 RETURNING *)
INSERT INTO riders(id,capacity,lat,lng) SELECT id,1,lat,lng FROM inserted;
ANALYZE riders;
ANALYZE assignments;
ANALYZE jobs;
SELECT id AS delivered FROM orders WHERE idempotency_key='14795' \gset
SELECT id AS unassigned FROM orders WHERE idempotency_key='17300' \gset
EXPLAIN (ANALYZE,BUFFERS) SELECT rider_id FROM assignments
 WHERE order_id=:'delivered' AND state IN ('ACTIVE','DELIVERED') LIMIT 1;
EXPLAIN (ANALYZE,BUFFERS) SELECT rider_id FROM assignments
 WHERE order_id=:'unassigned' AND state IN ('ACTIVE','DELIVERED') LIMIT 1;
EXPLAIN (ANALYZE,BUFFERS) SELECT id FROM riders
 WHERE (point(lng,lat) <@ box(point(-.01,-.01),point(.01,.01))
 OR point(lng,lat) <@ box(point(-360.01,-.01),point(-359.99,.01)))
 AND active_count+reserved_count<capacity AND last_seen_at>statement_timestamp()-interval '60 seconds';
EXPLAIN (ANALYZE,BUFFERS) SELECT order_id FROM jobs
 WHERE run_at<=statement_timestamp() AND (lease_until IS NULL OR lease_until<=statement_timestamp())
 ORDER BY priority DESC,ready_since,order_id LIMIT 1 FOR UPDATE SKIP LOCKED;
EXPLAIN (ANALYZE,BUFFERS) SELECT order_id FROM jobs WHERE ready_since<=statement_timestamp()-interval '15 minutes'
 AND run_at<=statement_timestamp() AND (lease_until IS NULL OR lease_until<=statement_timestamp())
 ORDER BY ready_since,order_id LIMIT 1 FOR UPDATE SKIP LOCKED;
ROLLBACK;

CREATE TABLE actors(
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), role text NOT NULL CHECK(role IN ('admin','restaurant','customer','rider')),
 lat float8 NOT NULL, lng float8 NOT NULL, created_at timestamptz DEFAULT now());
CREATE TABLE riders(
 id uuid PRIMARY KEY REFERENCES actors, capacity int NOT NULL CHECK(capacity>0),
 active_count int NOT NULL DEFAULT 0, reserved_count int NOT NULL DEFAULT 0,
 CHECK(active_count>=0 AND reserved_count>=0 AND active_count+reserved_count<=capacity),
 lat float8 NOT NULL, lng float8 NOT NULL, last_seen_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 client_at timestamptz, heartbeat_version bigint NOT NULL DEFAULT 1, speed_kmh float8 NOT NULL DEFAULT 25,
 route_version bigint NOT NULL DEFAULT 0, route jsonb NOT NULL DEFAULT '[]');
CREATE INDEX nearby ON riders(lat,lng) WHERE active_count+reserved_count<capacity;
CREATE INDEX stale ON riders(last_seen_at);
CREATE TABLE orders(
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), customer_id uuid NOT NULL REFERENCES actors, restaurant_id uuid NOT NULL REFERENCES actors,
 pickup_lat float8 NOT NULL,pickup_lng float8 NOT NULL,dropoff_lat float8 NOT NULL,dropoff_lng float8 NOT NULL,
 status text NOT NULL DEFAULT 'PLACED' CHECK(status IN ('PLACED','ACCEPTED','READY','PICKED_UP','DELIVERED','CANCELLED')),
 payment_status text NOT NULL DEFAULT 'PENDING' CHECK(payment_status IN ('PENDING','PAID','REFUND_PENDING')),
 CHECK(status IN ('PLACED','CANCELLED') OR payment_status='PAID'),
 total bigint NOT NULL CHECK(total>0), idempotency_key text NOT NULL, request_hash text NOT NULL, UNIQUE(customer_id,idempotency_key),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),ready_at timestamptz,promised_at timestamptz,updated_at timestamptz DEFAULT clock_timestamp());
CREATE TABLE payment_events(id text PRIMARY KEY, order_id uuid UNIQUE NOT NULL REFERENCES orders, amount bigint NOT NULL, body_hash text NOT NULL,received_at timestamptz DEFAULT clock_timestamp());
CREATE TABLE offers(
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), order_id uuid NOT NULL REFERENCES orders,rider_id uuid NOT NULL REFERENCES riders,
 status text NOT NULL DEFAULT 'PENDING' CHECK(status IN ('PENDING','ACCEPTED','EXPIRED','CANCELLED','OFFLINE')),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),expires_at timestamptz NOT NULL,attempt_round int NOT NULL DEFAULT 1);
CREATE UNIQUE INDEX one_pending ON offers(order_id) WHERE status='PENDING';
CREATE INDEX history ON offers(order_id,created_at);
CREATE INDEX inbox ON offers(rider_id,expires_at) WHERE status='PENDING';
CREATE TABLE assignments(
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), order_id uuid NOT NULL REFERENCES orders,rider_id uuid NOT NULL REFERENCES riders,offer_id uuid UNIQUE NOT NULL REFERENCES offers,
 state text NOT NULL DEFAULT 'ACTIVE' CHECK(state IN ('ACTIVE','DELIVERED','CANCELLED','REVOKED')),
 assigned_at timestamptz NOT NULL DEFAULT clock_timestamp(),ended_at timestamptz);
CREATE UNIQUE INDEX one_active ON assignments(order_id) WHERE state='ACTIVE';
CREATE INDEX workload ON assignments(rider_id) WHERE state='ACTIVE';
CREATE TABLE jobs(order_id uuid PRIMARY KEY REFERENCES orders, run_at timestamptz NOT NULL DEFAULT clock_timestamp(), lease_token uuid,lease_until timestamptz,attempts int NOT NULL DEFAULT 0,attempt_round int NOT NULL DEFAULT 1,priority float8 NOT NULL DEFAULT 0);
CREATE INDEX due ON jobs(run_at);
CREATE TABLE events(id bigserial PRIMARY KEY,order_id uuid REFERENCES orders,kind text NOT NULL,status text NOT NULL,rider_id uuid,occurred_at timestamptz NOT NULL DEFAULT clock_timestamp());
CREATE INDEX stream ON events(order_id,id);
CREATE FUNCTION journal() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_TABLE_NAME='orders' THEN
  INSERT INTO events(order_id,kind,status) VALUES(NEW.id,'order',NEW.status);
 ELSE
  INSERT INTO events(order_id,kind,status,rider_id) SELECT NEW.order_id,NEW.state,status,NEW.rider_id FROM orders WHERE id=NEW.order_id;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER order_event AFTER INSERT OR UPDATE OF status,payment_status ON orders FOR EACH ROW EXECUTE FUNCTION journal();
CREATE TRIGGER assignment_event AFTER INSERT OR UPDATE OF state ON assignments FOR EACH ROW EXECUTE FUNCTION journal();

ALTER TABLE jobs ADD COLUMN initial_km float8 NOT NULL DEFAULT 0.5;
CREATE TABLE budgets(order_id uuid PRIMARY KEY REFERENCES orders, original_seconds float8 NOT NULL, used_seconds float8 NOT NULL DEFAULT 0,
 CHECK(used_seconds>=0 AND used_seconds<=least(480,original_seconds*.25)));
CREATE TABLE batches(id bigserial PRIMARY KEY, rider_id uuid NOT NULL REFERENCES riders, order_id uuid NOT NULL REFERENCES orders,
 path jsonb NOT NULL, baseline_km float8 NOT NULL, planned_km float8 NOT NULL,created_at timestamptz DEFAULT clock_timestamp());
CREATE INDEX arrivals ON orders(ready_at) WHERE ready_at IS NOT NULL;
CREATE INDEX releases ON assignments(ended_at) WHERE ended_at IS NOT NULL;
CREATE TABLE zones(cell text PRIMARY KEY,ratio float8 NOT NULL,initial_km float8 NOT NULL,updated_at timestamptz DEFAULT now());

-- Persist the search bound for releases from workers and HTTP transactions.
ALTER TABLE jobs ADD COLUMN search_km float8 NOT NULL DEFAULT 3;
CREATE INDEX parked ON jobs(order_id) WHERE attempts>0 AND lease_token IS NULL;
CREATE FUNCTION wake_supply(y float8,x float8) RETURNS void LANGUAGE sql AS $$
 UPDATE jobs SET run_at=statement_timestamp() WHERE order_id IN (
 SELECT j.order_id FROM jobs j JOIN orders o ON o.id=j.order_id
 WHERE j.attempts>0 AND j.lease_token IS NULL AND j.run_at>statement_timestamp()
 AND abs(o.pickup_lat-y)<=j.search_km/110
 AND power(sin(radians(o.pickup_lat-y)/2),2)
   +cos(radians(y))*cos(radians(o.pickup_lat))*power(sin(radians(o.pickup_lng-x)/2),2)
   <=power(sin(j.search_km/12742),2)
 ORDER BY o.ready_at,j.order_id LIMIT 128 FOR UPDATE OF j SKIP LOCKED)
$$;

-- Stop old writers for the cutover. Existing over-capacity or mismatched data
-- must abort the migration rather than silently dropping accepted work.
LOCK TABLE riders,offers,assignments IN SHARE ROW EXCLUSIVE MODE;
ALTER TABLE offers ADD UNIQUE(id,order_id,rider_id);
ALTER TABLE assignments ADD CONSTRAINT same_offer
 FOREIGN KEY (offer_id,order_id,rider_id) REFERENCES offers(id,order_id,rider_id);
UPDATE riders r SET
 active_count=(SELECT count(*) FROM assignments WHERE rider_id=r.id AND state='ACTIVE'),
 reserved_count=(SELECT count(*) FROM offers WHERE rider_id=r.id AND status='PENDING');

CREATE FUNCTION guard_counts() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF (TG_OP='INSERT' AND (NEW.active_count<>0 OR NEW.reserved_count<>0))
 OR (TG_OP='UPDATE' AND pg_trigger_depth()=1 AND
     (OLD.active_count,OLD.reserved_count) IS DISTINCT FROM (NEW.active_count,NEW.reserved_count)) THEN
  RAISE EXCEPTION 'slot counts are derived' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER derived_counts BEFORE INSERT OR UPDATE OF active_count,reserved_count
 ON riders FOR EACH ROW EXECUTE FUNCTION guard_counts();

-- Atomic increments serialize competing inserts on the rider's capacity CHECK.
CREATE FUNCTION account_slot() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE delta int;
BEGIN
 IF TG_OP='UPDATE' AND (NEW.rider_id,NEW.order_id) IS DISTINCT FROM (OLD.rider_id,OLD.order_id) THEN
  RAISE EXCEPTION 'slot ownership is immutable' USING ERRCODE='23514';
 END IF;
 IF TG_TABLE_NAME='offers' THEN
  delta:=coalesce((NEW.status='PENDING')::int,0)-coalesce((OLD.status='PENDING')::int,0);
  IF delta<>0 THEN
   UPDATE riders SET reserved_count=reserved_count+delta WHERE id=coalesce(NEW.rider_id,OLD.rider_id);
  END IF;
 ELSE
  delta:=coalesce((NEW.state='ACTIVE')::int,0)-coalesce((OLD.state='ACTIVE')::int,0);
  IF delta<>0 THEN
   UPDATE riders SET active_count=active_count+delta WHERE id=coalesce(NEW.rider_id,OLD.rider_id);
  END IF;
 END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER offer_slot AFTER INSERT OR UPDATE OR DELETE ON offers FOR EACH ROW EXECUTE FUNCTION account_slot();
CREATE TRIGGER assignment_slot AFTER INSERT OR UPDATE OR DELETE ON assignments FOR EACH ROW EXECUTE FUNCTION account_slot();

ALTER TABLE zones DROP COLUMN initial_km;
ALTER TABLE zones ADD COLUMN initial_km float8 GENERATED ALWAYS AS
 (CASE WHEN ratio>2 THEN 2 WHEN ratio>=1 THEN 1 ELSE .5 END) STORED;
ALTER TABLE budgets ADD COLUMN late_risk boolean NOT NULL DEFAULT false;
CREATE INDEX order_rider_history ON assignments(order_id) INCLUDE (rider_id)
 WHERE state IN ('ACTIVE','DELIVERED');

-- Keep both scheduling tiers indexable without sorting through order history.
ALTER TABLE jobs ADD COLUMN ready_since timestamptz, ADD COLUMN refreshed_at timestamptz;
UPDATE jobs j SET ready_since=o.ready_at FROM orders o WHERE o.id=j.order_id;
CREATE FUNCTION job_clock() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_TABLE_NAME='jobs' THEN
  SELECT ready_at INTO NEW.ready_since FROM orders WHERE id=NEW.order_id;
 ELSE
  UPDATE jobs SET ready_since=NEW.ready_at WHERE order_id=NEW.id;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER remember_age BEFORE INSERT ON jobs FOR EACH ROW EXECUTE FUNCTION job_clock();
CREATE TRIGGER sync_age AFTER UPDATE OF ready_at ON orders FOR EACH ROW
 WHEN (OLD.ready_at IS DISTINCT FROM NEW.ready_at) EXECUTE FUNCTION job_clock();
CREATE INDEX oldest_jobs ON jobs(ready_since,order_id);
CREATE INDEX scored_jobs ON jobs(priority DESC,ready_since,order_id);
CREATE INDEX refresh_jobs ON jobs(refreshed_at NULLS FIRST,order_id);
CREATE INDEX available_position ON riders USING gist(point(lng,lat))
 WHERE active_count+reserved_count<capacity;

CREATE TABLE service_environment(singleton boolean PRIMARY KEY CHECK(singleton),evaluation boolean NOT NULL);
-- Existing installations that have seeded customers/riders are evaluation
-- installations. The only non-admin provisioning path is the fixture hook.
INSERT INTO service_environment SELECT true,true WHERE EXISTS(SELECT FROM actors WHERE role<>'admin');

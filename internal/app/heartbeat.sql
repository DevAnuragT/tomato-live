-- Serialize against recovery, then sample the clock. A duplicate client time
-- cannot advance last_seen_at. A ping and any nearby wakeups commit together.
WITH previous AS MATERIALIZED (
 SELECT * FROM riders WHERE id=$1 FOR UPDATE
), sample AS MATERIALIZED (
 SELECT *,clock_timestamp() AS received,
  111*sqrt(power($2::float8-lat,2)+power(($3::float8-lng)*cos(radians($2)),2)) AS moved
 FROM previous
), velocity AS (
 SELECT *,extract(epoch FROM received-last_seen_at)::float8 AS elapsed,
  coalesce($4::float8,moved*3600/greatest(.001,extract(epoch FROM received-last_seen_at))) AS observed
 FROM sample
), ping AS (
 UPDATE riders r SET lat=$2,lng=$3,
  speed_kmh=CASE WHEN v.elapsed>=60 THEN 25
                 WHEN v.elapsed>=1 AND v.observed<=100 THEN .8*v.speed_kmh+.2*greatest(5,v.observed)
                 ELSE v.speed_kmh END,
  client_at=coalesce($5::timestamptz,v.client_at),
  heartbeat_version=v.heartbeat_version+1,last_seen_at=v.received
 FROM velocity v WHERE r.id=v.id AND
  ($5::timestamptz IS NULL OR (($5>v.client_at OR v.client_at IS NULL)
    AND $5>v.received-interval '60 seconds' AND $5<=v.received+interval '5 seconds'))
 RETURNING r.last_seen_at,(v.elapsed>=60 OR v.moved>=.1) AS wake
), awakened AS (
 UPDATE jobs SET run_at=statement_timestamp() WHERE (SELECT wake FROM ping) AND order_id IN (
 SELECT j.order_id FROM jobs j JOIN orders o ON o.id=j.order_id
 WHERE j.attempts>0 AND lease_token IS NULL AND run_at>statement_timestamp()
 AND abs(o.pickup_lat-$2)<.03 AND (abs(o.pickup_lng-$3)<.35 OR abs(o.pickup_lng-$3)>359.65)
 ORDER BY o.ready_at LIMIT 16 FOR UPDATE OF j SKIP LOCKED)
)
SELECT last_seen_at FROM ping

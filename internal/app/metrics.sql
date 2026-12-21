WITH online AS (
 SELECT * FROM riders WHERE last_seen_at>now()-interval '60 seconds'
), pending AS (
 SELECT order_id,rider_id,expires_at FROM offers WHERE status='PENDING'
), zones_now AS (
 SELECT cell,round(ratio::numeric,2) ratio,initial_km FROM zones
 WHERE updated_at>now()-interval '30 seconds' ORDER BY ratio DESC LIMIT 6
), latest AS (
 SELECT left(order_id::text,8) ref,status,kind,occurred_at FROM events ORDER BY id DESC LIMIT 10
), recent_batches AS (
 SELECT left(rider_id::text,8) rider,baseline_km,planned_km,path FROM batches ORDER BY id DESC LIMIT 5
), fleet AS (
 SELECT left(id::text,8) ref,lat,lng,active_count,reserved_count,capacity FROM online ORDER BY id LIMIT 500
)
SELECT json_build_object(
 'as_of',now(), 'online',count(*),'capacity',coalesce(sum(capacity),0),
 'free',coalesce(sum(capacity-active_count-reserved_count),0),
 'active',coalesce(sum(active_count),0),'reserved',coalesce(sum(reserved_count),0),
 'jobs',(SELECT count(*) FROM jobs),
 'waiting',(SELECT count(*) FROM jobs j WHERE NOT EXISTS(SELECT FROM pending p WHERE p.order_id=j.order_id)),
 'offline_custody',(SELECT count(*) FROM assignments a JOIN riders r ON a.rider_id=r.id JOIN orders o ON o.id=a.order_id
 WHERE a.state='ACTIVE' AND o.status='PICKED_UP' AND r.last_seen_at<=now()-interval '60 seconds'),
 'next_expiry',(SELECT min(expires_at) FROM pending),
 'recent',(SELECT json_agg(latest) FROM latest),'zones',(SELECT json_agg(zones_now) FROM zones_now),
 'batches',(SELECT json_agg(recent_batches) FROM recent_batches),'fleet',(SELECT json_agg(fleet) FROM fleet))
FROM online

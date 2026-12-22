-- Reconstruct half-open occupancy intervals from the whole offer history.
-- Expired reservations use expiry as a lower bound on actual release time.
WITH o AS (SELECT * FROM orders WHERE pickup_lat=%s),
 f AS (SELECT f.* FROM offers f JOIN o ON f.order_id=o.id),
 a AS (SELECT a.* FROM assignments a JOIN o ON a.order_id=o.id),
 spans AS (
   SELECT f.*,coalesce(a.ended_at,f.expires_at) AS stop_at,
    lag(coalesce(a.ended_at,f.expires_at)) OVER(PARTITION BY f.order_id ORDER BY f.created_at) AS prior_end
   FROM f LEFT JOIN a ON a.offer_id=f.id),
 edges AS (SELECT rider_id,created_at t,1 d FROM spans UNION ALL SELECT rider_id,stop_at,-1 FROM spans),
 slots AS (SELECT sum(d) OVER(PARTITION BY rider_id ORDER BY t,d ROWS UNBOUNDED PRECEDING) n FROM edges),
 first_offer AS (SELECT order_id,min(created_at) t FROM f GROUP BY order_id)
SELECT count(*) orders,
 count(*) FILTER (WHERE status='DELIVERED' AND payment_status='PAID') delivered,
 round(extract(epoch FROM max(ready_at)-min(ready_at))::numeric,3)::float8 ready_span_s,
 (SELECT count(*) FROM a) assigned,
 (SELECT count(DISTINCT order_id) FROM a) distinct_orders,
 (SELECT count(*) FROM f) offers,
 (SELECT count(*) FROM f WHERE status='EXPIRED') expired,
 (SELECT count(*) FROM f WHERE status='PENDING') outstanding,
 (SELECT count(*) FROM f WHERE expires_at-created_at<>interval '30 seconds') bad_windows,
 (SELECT count(*) FROM spans WHERE prior_end>created_at) overlap,
 (SELECT count(*) FROM a LEFT JOIN f ON a.offer_id=f.id WHERE f.id IS NULL OR f.status<>'ACCEPTED'
  OR f.rider_id<>a.rider_id OR f.order_id<>a.order_id OR a.assigned_at>=f.expires_at OR a.ended_at IS NULL) bad_links,
 (SELECT max(n) FROM slots) peak_slots,
 (SELECT count(*) FROM batches b JOIN o ON b.order_id=o.id) optimized,
 (SELECT count(*) FROM budgets b JOIN o ON b.order_id=o.id WHERE late_risk) late_risk,
 count(*) FILTER(WHERE (SELECT string_agg(e.status,',' ORDER BY e.id) FROM events e WHERE e.order_id=o.id AND kind='order')
 IS DISTINCT FROM 'PLACED,PLACED,ACCEPTED,READY,PICKED_UP,DELIVERED') bad_history,
 percentile_cont(array[.5,.95,.99,1]) WITHIN GROUP(ORDER BY extract(epoch FROM t-ready_at)*1000) first_offer_ms,
 (SELECT percentile_cont(array[.5,.95,.99,1]) WITHIN GROUP(ORDER BY extract(epoch FROM a.assigned_at-o.ready_at)*1000)
  FROM a JOIN o ON a.order_id=o.id) assigned_ms,
 (SELECT percentile_cont(array[.5,.95,.99,1]) WITHIN GROUP(ORDER BY extract(epoch FROM a.assigned_at-f.created_at))
  FROM a JOIN f ON f.id=a.offer_id) response_s,
 (SELECT percentile_cont(array[.5,.95,.99,1]) WITHIN GROUP(ORDER BY extract(epoch FROM ended_at-assigned_at)) FROM a) hold_s
FROM o LEFT JOIN first_offer ON o.id=first_offer.order_id

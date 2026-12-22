-- Run after the two bursts to separate capacity waits from the initial wave.
-- Order the first offers by creation time, not by who eventually accepted.
WITH firsts AS (
  SELECT o.pickup_lat AS cohort,o.id,o.ready_at,min(f.created_at) AS offered,
         min(o.ready_at) OVER (PARTITION BY o.pickup_lat) AS started
  FROM orders o JOIN offers f ON o.id=f.order_id
  WHERE o.pickup_lat IN (20,21)
  GROUP BY o.id
), numbered AS (
  SELECT *,row_number() OVER (PARTITION BY cohort ORDER BY offered,id) AS seq
  FROM firsts
), measured AS (
  SELECT n.*,x.assigned_at,x.ended_at,x.rider_id AS winner,
    old.rider_id AS prior,old.attempt_round AS old_round,accepted.attempt_round,
    extract(epoch FROM accepted.created_at-old.expires_at) AS gap,
    extract(epoch FROM n.offered-n.ready_at)*1000 AS first_ms
  FROM numbered n JOIN assignments x ON x.order_id=n.id
  JOIN offers accepted ON accepted.id=x.offer_id
  LEFT JOIN offers old ON old.order_id=n.id AND old.status='EXPIRED'
)
SELECT json_agg(stats ORDER BY cohort) FROM (
  SELECT cohort,count(*) AS orders,
    percentile_cont(0.95) WITHIN GROUP (ORDER BY first_ms) FILTER (WHERE seq<=200) AS first_200_p95_ms,
    max(first_ms) FILTER (WHERE seq<=200) AS first_200_max_ms,
    min(first_ms) FILTER (WHERE seq>200) AS overflow_min_ms,
    percentile_cont(0.95) WITHIN GROUP (ORDER BY first_ms) FILTER (WHERE seq>200) AS overflow_p95_ms,
    count(*) FILTER (WHERE assigned_at<=started+interval '120 seconds') AS accepted_by_120,
    count(*) FILTER (WHERE ended_at<=started+interval '120 seconds') AS delivered_by_120,
    count(prior) AS reoffers,count(*) FILTER (WHERE winner=prior) AS repeated_rider,
    count(*) FILTER (WHERE winner=prior AND attempt_round=old_round) AS repeated_same_round,
    count(*) FILTER (WHERE attempt_round>old_round) AS later_round,
    min(gap) AS min_reoffer_gap_s, max(gap) AS max_reoffer_gap_s,
    min(gap) FILTER (WHERE winner=prior) AS min_repeat_gap_s
  FROM measured GROUP BY cohort
) stats;

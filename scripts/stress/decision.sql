-- These cohorts have one assignment per order and no revocations. Classify
-- each insertion at acceptance, even if a solo order is later paired.
WITH decisions AS (
 SELECT o.pickup_lat cohort,b.late_risk, p.path,
 CASE WHEN p.order_id IS NOT NULL THEN 'optimized'
      WHEN EXISTS (SELECT FROM assignments prior WHERE prior.rider_id=a.rider_id
          AND prior.assigned_at<a.assigned_at AND (prior.ended_at IS NULL OR prior.ended_at>a.assigned_at))
      THEN 'sequential' ELSE 'solo' END AS decision
 FROM assignments a JOIN orders o ON o.id=a.order_id
 JOIN budgets b ON b.order_id=o.id LEFT JOIN batches p ON p.order_id=o.id AND p.rider_id=a.rider_id
 WHERE o.pickup_lat IN (19,20,21)
)
SELECT json_agg(stats ORDER BY cohort,decision) FROM (
 SELECT cohort,decision,count(*) AS insertions,count(*) FILTER (WHERE late_risk) AS warnings,
 count(*) FILTER (WHERE path IS NOT NULL AND
   (path->-2->>'kind' IS DISTINCT FROM 'dropoff' OR path->-1->>'kind' IS DISTINCT FROM 'dropoff')) AS invalid_shared
 FROM decisions GROUP BY cohort,decision
) stats;

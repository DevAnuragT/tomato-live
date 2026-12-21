package app

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"log/slog"
	"time"
)

func (a *App) recoverOffline(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			work, cancel := context.WithTimeout(ctx, 3*time.Second)
			err := a.sweep(work)
			cancel()
			if err != nil && ctx.Err() == nil {
				slog.Error("offline recovery", "error", err)
			}
		}
	}
}

type staleWork struct {
	Order, Rider string
	Pending      bool
}

func (a *App) sweep(ctx context.Context) error {
	rows, err := a.DB.Query(ctx, `(SELECT order_id,rider_id,true FROM offers f JOIN riders r ON r.id=f.rider_id
 WHERE f.status='PENDING' AND r.last_seen_at<=statement_timestamp()-interval '60 seconds'
 ORDER BY r.last_seen_at,f.id LIMIT 64)
 UNION ALL (SELECT order_id,rider_id,false FROM assignments a JOIN riders r ON r.id=a.rider_id JOIN orders o ON o.id=a.order_id
 WHERE a.state='ACTIVE' AND o.status='READY' AND r.last_seen_at<=statement_timestamp()-interval '60 seconds' ORDER BY r.last_seen_at,a.id LIMIT 64)`)
	if err != nil {
		return err
	}
	stale, err := pgx.CollectRows(rows, pgx.RowToStructByPos[staleWork])
	if err != nil {
		return err
	}
	for _, s := range stale {
		err = a.transaction(ctx, func(tx pgx.Tx) error {
			var status string
			if err := tx.QueryRow(ctx, "SELECT status FROM orders WHERE id=$1 FOR UPDATE", s.Order).Scan(&status); err != nil {
				return err
			}
			if status != "READY" {
				return nil
			} // custody never changes after pickup
			if err := lockRider(ctx, tx, s.Rider); err != nil {
				return err
			}
			live, err := online(ctx, tx, s.Rider)
			if err != nil || live {
				return err
			}
			if s.Pending {
				var reason string
				err = tx.QueryRow(ctx, `SELECT CASE WHEN expires_at<=clock_timestamp() THEN 'EXPIRED' ELSE 'OFFLINE' END
 FROM offers WHERE order_id=$1 AND rider_id=$2 AND status='PENDING'`, s.Order, s.Rider).Scan(&reason)
				if errors.Is(err, pgx.ErrNoRows) {
					return nil
				}
				if err != nil {
					return err
				}
				if err = releaseOffer(ctx, tx, s.Order, s.Rider, reason); err != nil {
					return err
				}
				return (job{id: s.Order}).reschedule(ctx, tx, nil)
			}
			var active bool
			if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM assignments WHERE order_id=$1 AND rider_id=$2 AND state='ACTIVE')", s.Order, s.Rider).Scan(&active); err != nil || !active {
				return err
			}
			if err = releaseAssignment(ctx, tx, s.Order, s.Rider, "REVOKED"); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `INSERT INTO jobs(order_id,attempt_round) SELECT $1,coalesce(max(attempt_round),0)+1 FROM offers WHERE order_id=$1`, s.Order)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

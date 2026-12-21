package migrations

import (
	"context"
	"embed"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed *.sql
var scripts embed.FS

func Apply(ctx context.Context, db *pgxpool.Pool) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(7129481); CREATE TABLE IF NOT EXISTS schema_versions(name text PRIMARY KEY)"); err != nil {
			return err
		}
		files, err := scripts.ReadDir(".")
		if err != nil {
			return err
		}
		for _, f := range files {
			var done bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM schema_versions WHERE name=$1)", f.Name()).Scan(&done); err != nil {
				return err
			}
			if done {
				continue
			}
			sql, err := scripts.ReadFile(f.Name())
			if err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, string(sql)); err != nil {
				return fmt.Errorf("%s: %w", f.Name(), err)
			}
			if _, err = tx.Exec(ctx, "INSERT INTO schema_versions VALUES ($1)", f.Name()); err != nil {
				return err
			}
		}
		return nil
	})
}

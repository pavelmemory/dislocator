// Package db handles the Postgres connection pool, migrations, and seeding.
package db

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"dislocator/backend/migrations"
)

// Connect opens a pgx pool.
func Connect(ctx context.Context, url string) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping: %w", err)
	}
	return pool, nil
}

// Migrate applies any not-yet-applied .up.sql migrations in filename order.
// It records applied migrations in schema_migrations, making startup
// idempotent.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	if _, err := pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version TEXT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		return fmt.Errorf("read migrations: %w", err)
	}
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".up.sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	for _, name := range names {
		var exists bool
		if err := pool.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=$1)`, name,
		).Scan(&exists); err != nil {
			return fmt.Errorf("check migration %s: %w", name, err)
		}
		if exists {
			continue
		}
		sqlBytes, err := migrations.FS.ReadFile(name)
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(sqlBytes)); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("apply %s: %w", name, err)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO schema_migrations(version) VALUES($1)`, name); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("record %s: %w", name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit %s: %w", name, err)
		}
	}
	return nil
}

// SeedAdmin creates the initial admin user (login/password) if it does not
// already exist. It is idempotent: once the login exists, nothing changes.
func SeedAdmin(ctx context.Context, pool *pgxpool.Pool, login, password string) error {
	var exists bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM users WHERE login=$1)`, login,
	).Scan(&exists); err != nil {
		return fmt.Errorf("check seed user: %w", err)
	}
	if exists {
		return nil
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	_, err = pool.Exec(ctx,
		`INSERT INTO users(login, password_hash, role) VALUES($1,$2,'admin')
		 ON CONFLICT (login) DO NOTHING`, login, string(hash))
	if err != nil {
		return fmt.Errorf("insert seed user: %w", err)
	}
	return nil
}

// SeedServiceUser creates or updates the machine account with role "service".
// Unlike SeedAdmin it always (re)writes the password hash, so rotating the
// password is just changing SERVICE_PASSWORD and restarting. It refuses to
// touch an existing login that is not a service account.
func SeedServiceUser(ctx context.Context, pool *pgxpool.Pool, login, password string) error {
	var role, hash string
	err := pool.QueryRow(ctx,
		`SELECT role, password_hash FROM users WHERE login=$1`, login,
	).Scan(&role, &hash)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// create below
	case err != nil:
		return fmt.Errorf("check service user: %w", err)
	case role != "service":
		return fmt.Errorf("login %q already exists with role %q; choose another SERVICE_LOGIN", login, role)
	default:
		if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil {
			return nil // unchanged
		}
	}

	newHash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	_, err = pool.Exec(ctx,
		`INSERT INTO users(login, password_hash, role) VALUES($1,$2,'service')
		 ON CONFLICT (login) DO UPDATE SET password_hash=EXCLUDED.password_hash
		 WHERE users.role='service'`, login, string(newHash))
	if err != nil {
		return fmt.Errorf("upsert service user: %w", err)
	}
	return nil
}

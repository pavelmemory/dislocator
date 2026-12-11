package importer

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"dislocator/backend/internal/db"
)

// These tests need a disposable PostgreSQL database; all its data is wiped.
//
//	TEST_DATABASE_URL=postgres://... go test ./internal/importer/
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE dislocation, imports CASCADE`); err != nil {
		t.Fatal(err)
	}
	if err := db.SeedServiceUser(ctx, pool, "test-bot", "0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	return pool
}

func runSample(t *testing.T, pool *pgxpool.Pool, key string) *Result {
	t.Helper()
	f, err := os.Open("../../testdata/sample.xlsx")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	res, err := Run(context.Background(), pool, f, Opts{
		Filename: "sample.xlsx", UploadedBy: "test-bot", Source: SourceTelegram, ExternalID: key,
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	return res
}

func TestRunUpsertAndReplay(t *testing.T) {
	pool := testPool(t)

	first := runSample(t, pool, "tg:1:1")
	if first.Replayed || first.Inserted == 0 || len(first.Errors) != 0 {
		t.Fatalf("first import: %+v", first)
	}
	if first.Inserted+first.Updated != first.RowCount {
		t.Fatalf("inserted+updated=%d, row_count=%d", first.Inserted+first.Updated, first.RowCount)
	}

	replay := runSample(t, pool, "tg:1:1")
	if !replay.Replayed || replay.ImportID != first.ImportID || replay.Inserted != first.Inserted {
		t.Fatalf("replay: %+v, first: %+v", replay, first)
	}

	again := runSample(t, pool, "tg:1:2")
	if again.Replayed || again.Inserted != 0 || again.Updated != again.RowCount {
		t.Fatalf("second import of same file should only update: %+v", again)
	}
}

func TestRunSkipsRowsTheDatabaseRejects(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	// Reject one wagon via a temporary CHECK constraint to simulate a DB-level
	// row failure (62939939 is the wagon on line 3 of sample.xlsx).
	if _, err := pool.Exec(ctx,
		`ALTER TABLE dislocation ADD CONSTRAINT test_reject_wagon CHECK (wagon_number <> 62939939)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `ALTER TABLE dislocation DROP CONSTRAINT IF EXISTS test_reject_wagon`)
	})

	res := runSample(t, pool, "")
	if len(res.Errors) == 0 {
		t.Fatal("expected row errors")
	}
	if res.Errors[0].Line != 3 || res.Errors[0].Code != "23514" {
		t.Fatalf("first error = %+v, want line 3 code 23514", res.Errors[0])
	}
	if got := res.Inserted + res.Updated + len(res.Errors); got != res.RowCount {
		t.Fatalf("inserted+updated+errors=%d, row_count=%d", got, res.RowCount)
	}

	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM dislocation`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != res.Inserted {
		t.Fatalf("rows in table = %d, inserted = %d", n, res.Inserted)
	}
}

func TestSeedServiceUserRefusesHumanLogin(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	if err := db.SeedAdmin(ctx, pool, "someadmin", "pw"); err != nil {
		t.Fatal(err)
	}
	err := db.SeedServiceUser(ctx, pool, "someadmin", "0123456789abcdef0123456789abcdef")
	if err == nil {
		t.Fatal("expected error when SERVICE_LOGIN collides with a human account")
	}
	if errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

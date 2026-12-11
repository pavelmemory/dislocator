// Package importer stores a parsed dislocation .xlsx into the database. It is
// shared by the web upload (admin UI) and the service import (Telegram bot).
//
// Semantics (same for every source):
//   - Each data row is upserted on the business key
//     (wagon_number, operation_date, operation): a new key is INSERTED, an
//     existing key is UPDATED. A duplicate is therefore never an error.
//   - A non-empty cell that cannot be converted to its column type is stored
//     as NULL and reported as an Issue (warning); the row is still stored.
//   - A row the database refuses is skipped and reported as a RowError with
//     its spreadsheet line; every other row is still committed.
package importer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"dislocator/backend/internal/columns"
	"dislocator/backend/internal/parser"
	"dislocator/backend/internal/query"
)

// Sources of an import.
const (
	SourceWeb      = "web"
	SourceTelegram = "telegram"
)

// Opts describes one import request.
type Opts struct {
	Filename   string
	UploadedBy string
	Source     string
	// ExternalID is an optional idempotency key. When an import with the
	// same key already exists its stored Result is returned (Replayed=true)
	// and nothing is written.
	ExternalID string
}

// RowError is a spreadsheet line that could not be stored.
type RowError struct {
	Line int `json:"line"`
	// Code is the PostgreSQL SQLSTATE when the database refused the row
	// (e.g. 22003 = numeric value out of range), empty otherwise.
	Code   string `json:"code,omitempty"`
	Reason string `json:"reason"`
}

// Result is the outcome of an import. It is returned as JSON to the caller
// and stored in imports.result for idempotent replay.
type Result struct {
	ImportID int64  `json:"import_id"`
	Filename string `json:"filename"`
	// RowCount is the number of data rows found in the file.
	RowCount int `json:"row_count"`
	Inserted int `json:"inserted"`
	Updated  int `json:"updated"`
	// Errors are lines that were NOT stored.
	Errors []RowError `json:"errors"`
	// Warnings / Issues are cells stored as NULL because they could not be
	// parsed; the row itself was stored. Warnings is the legacy string form.
	Warnings []string       `json:"warnings,omitempty"`
	Issues   []parser.Issue `json:"issues"`
	Replayed bool           `json:"replayed"`
}

// ParseError means the file is not a readable dislocation workbook.
type ParseError struct{ Err error }

func (e *ParseError) Error() string { return "cannot parse file: " + e.Err.Error() }
func (e *ParseError) Unwrap() error { return e.Err }

// ErrNoRows means the workbook parsed but contains no data rows.
var ErrNoRows = errors.New("no data rows found in file")

// ErrInProgress means another request with the same ExternalID is being
// processed right now; the caller should retry later.
var ErrInProgress = errors.New("import with this idempotency key is in progress")

// Run parses r and stores its rows. On ErrNoRows the returned Result still
// carries the parser warnings.
func Run(ctx context.Context, pool *pgxpool.Pool, r io.Reader, o Opts) (*Result, error) {
	if o.Source == "" {
		o.Source = SourceWeb
	}
	if o.ExternalID != "" {
		res, found, err := lookup(ctx, pool, o.ExternalID)
		if err != nil {
			return nil, err
		}
		if found {
			return res, nil
		}
	}

	parsed, err := parser.Parse(r)
	if err != nil {
		return nil, &ParseError{Err: err}
	}
	res := &Result{
		Filename: o.Filename,
		RowCount: len(parsed.Rows),
		Errors:   []RowError{},
		Warnings: parsed.Warnings,
		Issues:   parsed.Issues,
	}
	if res.Issues == nil {
		res.Issues = []parser.Issue{}
	}
	if len(parsed.Rows) == 0 {
		return res, ErrNoRows
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)

	var extID interface{}
	if o.ExternalID != "" {
		extID = o.ExternalID
	}
	// With an external id, a concurrent request holding the same key makes
	// this INSERT wait for it; afterwards ON CONFLICT yields no row and we
	// replay the stored result instead.
	err = tx.QueryRow(ctx,
		`INSERT INTO imports(filename, uploaded_by, row_count, source, external_id)
		 VALUES($1,$2,$3,$4,$5)
		 ON CONFLICT (external_id) WHERE external_id IS NOT NULL DO NOTHING
		 RETURNING id`,
		o.Filename, o.UploadedBy, len(parsed.Rows), o.Source, extID,
	).Scan(&res.ImportID)
	if errors.Is(err, pgx.ErrNoRows) {
		_ = tx.Rollback(ctx)
		prev, found, lerr := lookup(ctx, pool, o.ExternalID)
		if lerr != nil {
			return nil, lerr
		}
		if !found {
			return nil, ErrInProgress
		}
		return prev, nil
	}
	if err != nil {
		return nil, fmt.Errorf("create import record: %w", err)
	}

	if err := store(ctx, tx, res, parsed); err != nil {
		return nil, err
	}

	stored, err := json.Marshal(res)
	if err != nil {
		return nil, fmt.Errorf("encode result: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE imports SET result=$1::jsonb WHERE id=$2`, string(stored), res.ImportID,
	); err != nil {
		return nil, fmt.Errorf("save import result: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return res, nil
}

// lookup returns the stored result of a finished import with this key.
func lookup(ctx context.Context, pool *pgxpool.Pool, externalID string) (*Result, bool, error) {
	var raw []byte
	err := pool.QueryRow(ctx,
		`SELECT result FROM imports WHERE external_id=$1`, externalID,
	).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("lookup import: %w", err)
	}
	if raw == nil {
		return nil, false, ErrInProgress
	}
	var res Result
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, false, fmt.Errorf("decode stored result: %w", err)
	}
	res.Replayed = true
	return &res, true, nil
}

// store upserts all rows. Fast path: one pipelined batch inside a savepoint.
// If any row fails, the savepoint is rolled back and rows are retried one by
// one, each in its own savepoint, so only the failing lines are skipped.
func store(ctx context.Context, tx pgx.Tx, res *Result, parsed *parser.Result) error {
	upsertSQL := buildUpsertSQL()
	args := func(i int) []interface{} {
		a := make([]interface{}, 0, len(columns.All())+1)
		a = append(a, res.ImportID)
		for _, c := range columns.All() {
			a = append(a, parsed.Rows[i][c.Key])
		}
		return a
	}

	// --- fast path ---
	sp, err := tx.Begin(ctx)
	if err != nil {
		return fmt.Errorf("savepoint: %w", err)
	}
	batch := &pgx.Batch{}
	for i := range parsed.Rows {
		batch.Queue(upsertSQL, args(i)...)
	}
	br := sp.SendBatch(ctx, batch)
	inserted, updated := 0, 0
	var batchErr error
	// Read every result (even after a failure) so the connection is fully
	// drained before the savepoint is rolled back.
	for range parsed.Rows {
		var wasInsert bool
		if err := br.QueryRow().Scan(&wasInsert); err != nil {
			if batchErr == nil {
				batchErr = err
			}
			continue
		}
		if wasInsert {
			inserted++
		} else {
			updated++
		}
	}
	if err := br.Close(); err != nil && batchErr == nil {
		batchErr = err
	}
	if batchErr == nil {
		if err := sp.Commit(ctx); err != nil {
			return fmt.Errorf("release savepoint: %w", err)
		}
		res.Inserted, res.Updated = inserted, updated
		return nil
	}
	if !isRowError(batchErr) {
		return fmt.Errorf("store rows: %w", batchErr)
	}
	if err := sp.Rollback(ctx); err != nil {
		return fmt.Errorf("rollback savepoint: %w", err)
	}

	// --- slow path: row by row ---
	for i := range parsed.Rows {
		rsp, err := tx.Begin(ctx)
		if err != nil {
			return fmt.Errorf("savepoint: %w", err)
		}
		var wasInsert bool
		if err := rsp.QueryRow(ctx, upsertSQL, args(i)...).Scan(&wasInsert); err != nil {
			if !isRowError(err) {
				return fmt.Errorf("store line %d: %w", parsed.Lines[i], err)
			}
			if rerr := rsp.Rollback(ctx); rerr != nil {
				return fmt.Errorf("rollback savepoint: %w", rerr)
			}
			res.Errors = append(res.Errors, rowError(parsed.Lines[i], err))
			continue
		}
		if err := rsp.Commit(ctx); err != nil {
			return fmt.Errorf("release savepoint: %w", err)
		}
		if wasInsert {
			res.Inserted++
		} else {
			res.Updated++
		}
	}
	return nil
}

// isRowError reports whether err is a data problem specific to one row (so
// the row can be skipped) rather than a connection/system failure.
func isRowError(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	// Class 22 = data exception, class 23 = integrity constraint violation.
	return strings.HasPrefix(pgErr.Code, "22") || strings.HasPrefix(pgErr.Code, "23")
}

func rowError(line int, err error) RowError {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		reason := pgErr.Message
		if pgErr.ColumnName != "" {
			reason += " (column " + pgErr.ColumnName + ")"
		}
		return RowError{Line: line, Code: pgErr.Code, Reason: reason}
	}
	return RowError{Line: line, Reason: err.Error()}
}

// buildUpsertSQL constructs the INSERT ... ON CONFLICT ... DO UPDATE statement
// for a single dislocation row (import_id + all registry columns), keyed on the
// business-key columns. Placeholders are $1..$N in (import_id, cols...) order.
// RETURNING (xmax = 0) distinguishes inserts (true) from updates (false).
func buildUpsertSQL() string {
	cols := columns.All()
	names := make([]string, 0, len(cols)+1)
	placeholders := make([]string, 0, len(cols)+1)
	names = append(names, "import_id")
	placeholders = append(placeholders, "$1")
	for i, c := range cols {
		names = append(names, `"`+c.Key+`"`)
		placeholders = append(placeholders, fmt.Sprintf("$%d", i+2))
	}

	// On conflict, refresh import_id and every column from the incoming row.
	setParts := []string{"import_id = EXCLUDED.import_id"}
	for _, c := range cols {
		setParts = append(setParts, fmt.Sprintf(`"%s" = EXCLUDED."%s"`, c.Key, c.Key))
	}

	return fmt.Sprintf(
		`INSERT INTO %s (%s) VALUES (%s)
		 ON CONFLICT (wagon_number, operation_date, operation)
		 DO UPDATE SET %s
		 RETURNING (xmax = 0) AS inserted`,
		query.Table,
		strings.Join(names, ", "),
		strings.Join(placeholders, ", "),
		strings.Join(setParts, ", "),
	)
}

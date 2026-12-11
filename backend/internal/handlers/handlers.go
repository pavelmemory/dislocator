// Package handlers implements the HTTP API described in CONTRACT.md.
package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"dislocator/backend/internal/auth"
	"dislocator/backend/internal/columns"
	"dislocator/backend/internal/config"
	"dislocator/backend/internal/importer"
	"dislocator/backend/internal/query"
)

// API bundles handler dependencies.
type API struct {
	Pool *pgxpool.Pool
	Auth *auth.Manager
	Cfg  config.Config
}

// New builds an API.
func New(pool *pgxpool.Pool, mgr *auth.Manager, cfg config.Config) *API {
	return &API{Pool: pool, Auth: mgr, Cfg: cfg}
}

// --- helpers ---

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func decodeJSON(r *http.Request, dst interface{}) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

// --- health & columns ---

// Health responds with service status.
func (a *API) Health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// Columns returns the embedded columns array.
func (a *API) Columns(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(columns.RawJSON())
}

// --- auth ---

type loginReq struct {
	Login    string `json:"login"`
	Password string `json:"password"`
}

// Login verifies credentials and returns a JWT.
func (a *API) Login(w http.ResponseWriter, r *http.Request) {
	var req loginReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Login == "" || req.Password == "" {
		writeErr(w, http.StatusBadRequest, "login and password are required")
		return
	}
	var hash, role string
	err := a.Pool.QueryRow(r.Context(),
		`SELECT password_hash, role FROM users WHERE login=$1`, req.Login,
	).Scan(&hash, &role)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "database error")
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil {
		writeErr(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	token, _, err := a.Auth.Issue(req.Login, role)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "cannot issue token")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"token": token, "role": role, "login": req.Login,
	})
}

// Me returns the authenticated user's identity.
func (a *API) Me(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.FromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not authenticated")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"login": claims.Subject, "role": claims.Role,
	})
}

// --- signup links ---

type signupLinkReq struct {
	Role string `json:"role"`
}

// CreateSignupLink issues a one-time registration link (admin only).
func (a *API) CreateSignupLink(w http.ResponseWriter, r *http.Request) {
	claims, _ := auth.FromContext(r.Context())
	var req signupLinkReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Role != auth.RoleAdmin && req.Role != auth.RoleViewer {
		writeErr(w, http.StatusBadRequest, "role must be 'admin' or 'viewer'")
		return
	}
	token := uuid.New()
	expires := time.Now().Add(24 * time.Hour)
	_, err := a.Pool.Exec(r.Context(),
		`INSERT INTO signup_links(token, role, expires_at, created_by)
		 VALUES($1,$2,$3,$4)`, token, req.Role, expires, claims.Subject)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "cannot create signup link")
		return
	}
	url := a.Cfg.FrontendURL + "/register?token=" + token.String()
	writeJSON(w, http.StatusCreated, map[string]interface{}{
		"token":      token.String(),
		"role":       req.Role,
		"expires_at": expires.Format(time.RFC3339),
		"url":        url,
	})
}

// GetSignupLink validates a signup link and reports its status.
func (a *API) GetSignupLink(w http.ResponseWriter, r *http.Request) {
	tokenStr := chi.URLParam(r, "token")
	token, err := uuid.Parse(tokenStr)
	if err != nil {
		writeErr(w, http.StatusNotFound, "signup link not found")
		return
	}
	var role string
	var expires time.Time
	var usedAt *time.Time
	err = a.Pool.QueryRow(r.Context(),
		`SELECT role, expires_at, used_at FROM signup_links WHERE token=$1`, token,
	).Scan(&role, &expires, &usedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "signup link not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "database error")
		return
	}
	valid := usedAt == nil && expires.After(time.Now())
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"role":       role,
		"expires_at": expires.Format(time.RFC3339),
		"valid":      valid,
	})
}

type registerReq struct {
	Token    string `json:"token"`
	Login    string `json:"login"`
	Password string `json:"password"`
}

// Register consumes a signup link and creates a user.
func (a *API) Register(w http.ResponseWriter, r *http.Request) {
	var req registerReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Login == "" || len(req.Password) < 4 {
		writeErr(w, http.StatusBadRequest, "login required and password must be at least 4 characters")
		return
	}
	token, err := uuid.Parse(req.Token)
	if err != nil {
		writeErr(w, http.StatusGone, "signup link is invalid or expired")
		return
	}

	ctx := r.Context()
	tx, err := a.Pool.Begin(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "database error")
		return
	}
	defer tx.Rollback(ctx)

	var role string
	var expires time.Time
	var usedAt *time.Time
	err = tx.QueryRow(ctx,
		`SELECT role, expires_at, used_at FROM signup_links WHERE token=$1 FOR UPDATE`, token,
	).Scan(&role, &expires, &usedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusGone, "signup link is invalid or expired")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "database error")
		return
	}
	if usedAt != nil || !expires.After(time.Now()) {
		writeErr(w, http.StatusGone, "signup link is invalid or expired")
		return
	}

	// Login uniqueness.
	var exists bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM users WHERE login=$1)`, req.Login,
	).Scan(&exists); err != nil {
		writeErr(w, http.StatusInternalServerError, "database error")
		return
	}
	if exists {
		writeErr(w, http.StatusConflict, "login already taken")
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "cannot hash password")
		return
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO users(login, password_hash, role) VALUES($1,$2,$3)`,
		req.Login, string(hash), role); err != nil {
		writeErr(w, http.StatusInternalServerError, "cannot create user")
		return
	}
	if _, err := tx.Exec(ctx,
		`UPDATE signup_links SET used_at=now() WHERE token=$1`, token); err != nil {
		writeErr(w, http.StatusInternalServerError, "cannot consume signup link")
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, "database error")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]interface{}{
		"login": req.Login, "role": role,
	})
}

// --- imports (upload) ---

// maxImportBytes caps an uploaded workbook.
const maxImportBytes = 64 << 20

// Upload parses an xlsx and upserts its rows as a new import (admin only).
func (a *API) Upload(w http.ResponseWriter, r *http.Request) {
	claims, _ := auth.FromContext(r.Context())

	r.Body = http.MaxBytesReader(w, r.Body, maxImportBytes+1<<20)
	if err := r.ParseMultipartForm(maxImportBytes); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid multipart form")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "missing file field")
		return
	}
	defer file.Close()

	a.runImport(w, r, file, importer.Opts{
		Filename:   header.Filename,
		UploadedBy: claims.Subject,
		Source:     importer.SourceWeb,
	})
}

// maxServiceImportBytes is Telegram's bot download limit (20 MB).
const maxServiceImportBytes = 20 << 20

// maxIdempotencyKeyLen bounds the Idempotency-Key header.
const maxIdempotencyKeyLen = 200

// ServiceImport is the machine-to-machine import used by the Telegram bot
// (service role only). Same storage semantics as Upload; additionally an
// optional Idempotency-Key header makes retries return the first result.
func (a *API) ServiceImport(w http.ResponseWriter, r *http.Request) {
	claims, _ := auth.FromContext(r.Context())

	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if len(key) > maxIdempotencyKeyLen {
		writeErr(w, http.StatusBadRequest, "Idempotency-Key too long")
		return
	}
	source := strings.TrimSpace(r.URL.Query().Get("source"))
	if source == "" {
		source = importer.SourceTelegram
	}
	if source != importer.SourceTelegram {
		writeErr(w, http.StatusBadRequest, "unknown source")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxServiceImportBytes+1<<20)
	if err := r.ParseMultipartForm(maxServiceImportBytes); err != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, "file too large or invalid multipart form")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "missing file field")
		return
	}
	defer file.Close()
	if !strings.HasSuffix(strings.ToLower(header.Filename), ".xlsx") {
		writeErr(w, http.StatusUnsupportedMediaType, "only .xlsx files are supported")
		return
	}

	a.runImport(w, r, file, importer.Opts{
		Filename:   header.Filename,
		UploadedBy: claims.Subject,
		Source:     source,
		ExternalID: key,
	})
}

func (a *API) runImport(w http.ResponseWriter, r *http.Request, file io.Reader, o importer.Opts) {
	res, err := importer.Run(r.Context(), a.Pool, file, o)
	var perr *importer.ParseError
	switch {
	case errors.As(err, &perr):
		writeErr(w, http.StatusUnprocessableEntity, perr.Error())
	case errors.Is(err, importer.ErrNoRows):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]interface{}{
			"error":    err.Error(),
			"warnings": res.Warnings,
		})
	case errors.Is(err, importer.ErrInProgress):
		writeErr(w, http.StatusConflict, err.Error())
	case err != nil:
		log.Printf("import %q by %s failed: %v", o.Filename, o.UploadedBy, err)
		writeErr(w, http.StatusInternalServerError, "cannot store rows")
	case res.Replayed:
		writeJSON(w, http.StatusOK, res)
	default:
		writeJSON(w, http.StatusCreated, res)
	}
}

// --- data query ---

// Data returns filtered, sorted, paginated dislocation rows.
func (a *API) Data(w http.ResponseWriter, r *http.Request) {
	built := query.Build(r.URL.Query())
	ctx := r.Context()

	var total int64
	if err := a.Pool.QueryRow(ctx, built.CountSQL, built.Args...).Scan(&total); err != nil {
		writeErr(w, http.StatusInternalServerError, "query error: "+err.Error())
		return
	}

	rows, err := a.Pool.Query(ctx, built.DataSQL, built.Args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "query error: "+err.Error())
		return
	}
	defer rows.Close()

	cols := columns.All()
	out := make([]map[string]interface{}, 0)
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "scan error: "+err.Error())
			return
		}
		obj := make(map[string]interface{}, len(cols)+1)
		// vals[0] = id, then columns in registry order.
		obj["id"] = vals[0]
		for i, c := range cols {
			obj[c.Key] = formatValue(vals[i+1])
		}
		out = append(out, obj)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, "query error: "+err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"rows":      out,
		"total":     total,
		"page":      built.Page,
		"page_size": built.PageSize,
	})
}

// DeleteData removes the given rows by id (admin only).
type deleteReq struct {
	IDs []int64 `json:"ids"`
}

func (a *API) DeleteData(w http.ResponseWriter, r *http.Request) {
	var req deleteReq
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if len(req.IDs) == 0 {
		writeErr(w, http.StatusBadRequest, "no ids provided")
		return
	}
	tag, err := a.Pool.Exec(r.Context(),
		`DELETE FROM dislocation WHERE id = ANY($1)`, req.IDs)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "delete error: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"deleted": tag.RowsAffected()})
}

// --- user preferences (server-side, per account) ---

// GetPreferences returns the current user's saved UI preferences (opaque JSON
// object), or {} if none are stored yet.
func (a *API) GetPreferences(w http.ResponseWriter, r *http.Request) {
	claims, _ := auth.FromContext(r.Context())

	var raw []byte
	err := a.Pool.QueryRow(r.Context(),
		`SELECT prefs FROM user_preferences WHERE login=$1`, claims.Subject,
	).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		raw = []byte(`{}`)
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "database error")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	// { "prefs": <stored json> }
	_, _ = w.Write([]byte(`{"prefs":`))
	_, _ = w.Write(raw)
	_, _ = w.Write([]byte("}"))
}

// SavePreferences stores the current user's UI preferences. The body must be a
// JSON object; it is stored opaquely (the server does not interpret its shape).
func (a *API) SavePreferences(w http.ResponseWriter, r *http.Request) {
	claims, _ := auth.FromContext(r.Context())

	body, err := io.ReadAll(io.LimitReader(r.Body, 256<<10)) // 256 KiB cap
	if err != nil {
		writeErr(w, http.StatusBadRequest, "cannot read body")
		return
	}
	// Validate it is a JSON object (reject arrays/strings/etc).
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(body, &probe); err != nil {
		writeErr(w, http.StatusBadRequest, "preferences must be a JSON object")
		return
	}

	if _, err := a.Pool.Exec(r.Context(),
		`INSERT INTO user_preferences(login, prefs, updated_at)
		 VALUES($1, $2::jsonb, now())
		 ON CONFLICT (login) DO UPDATE SET prefs=EXCLUDED.prefs, updated_at=now()`,
		claims.Subject, string(body),
	); err != nil {
		writeErr(w, http.StatusInternalServerError, "cannot save preferences")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// formatValue converts DB values to JSON-friendly forms: dates/datetimes to
// ISO 8601 strings, everything else unchanged (nil -> null).
func formatValue(v interface{}) interface{} {
	switch t := v.(type) {
	case time.Time:
		return t.Format("2006-01-02T15:04:05")
	default:
		return v
	}
}

# Dislocator — Shared Contract (v1)

Both backend and frontend implement against this document. `docs/columns.json` is the machine-readable column list; this file describes behavior, DB schema, and the HTTP API.

## 1. Domain / column model

- Source file: single sheet `Висновок`, two header rows (row 1 = group/standalone labels, row 2 = sub-labels for grouped columns), data starts at **row 3**.
- Column 1 `№ п/п` is **skipped** — not parsed, not stored.
- 34 stored columns, defined in `docs/columns.json` (ordered). Each has:
  - `key` — ascii identifier (DB column name + JSON field name).
  - `group` — top-level header for two-level display (`ВРП ВУ-23`, `ВРП ВУ-36`) or `null`.
  - `label` — Russian display name (exact xlsx sub-header).
  - `type` — `text` | `integer` | `date` | `datetime`.
  - `search` — `multi` (text/integer) or `range` (date/datetime).
  - `xlsx_col` — 1-based source column index.
- Both apps MUST derive columns from this list (backend embeds `columns.json`; frontend imports it) so ordering and metadata never drift. Backend also exposes it via `GET /api/columns`.

### Types & formatting
- `integer`: stored `BIGINT` nullable. Displayed as-is.
- `text`: stored `TEXT` nullable. Trailing/leading whitespace trimmed on import.
- `date`: stored `DATE` nullable. Displayed `DD.MM.YYYY`.
- `datetime`: stored `TIMESTAMP` (no tz) nullable. Displayed `DD.MM.YYYY HH:mm`. (Times shown `hh:mm`.)
- Empty xlsx cells → `NULL`.

## 2. Database schema (Postgres 16)

Migrations live in `backend/migrations` (`0001_init.up.sql` etc.). Applied automatically by backend on startup.

```sql
CREATE TABLE users (
  login         TEXT PRIMARY KEY,           -- business PK, unique
  password_hash TEXT NOT NULL,              -- bcrypt
  role          TEXT NOT NULL CHECK (role IN ('admin','viewer','service')),
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE signup_links (
  token       UUID PRIMARY KEY,             -- random, unguessable
  role        TEXT NOT NULL CHECK (role IN ('admin','viewer')),
  expires_at  TIMESTAMPTZ NOT NULL,         -- created_at + 24h
  used_at     TIMESTAMPTZ,                  -- NULL until consumed
  created_by  TEXT NOT NULL REFERENCES users(login),
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE imports (
  id           BIGSERIAL PRIMARY KEY,
  filename     TEXT NOT NULL,
  uploaded_by  TEXT NOT NULL REFERENCES users(login),
  uploaded_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  row_count    INTEGER NOT NULL DEFAULT 0,
  source       TEXT NOT NULL DEFAULT 'web',   -- 'web' | 'telegram'
  external_id  TEXT,                          -- idempotency key, unique when not NULL
  result       JSONB                          -- import summary, replayed on retry
);

CREATE TABLE dislocation (
  id         BIGSERIAL PRIMARY KEY,
  import_id  BIGINT NOT NULL REFERENCES imports(id) ON DELETE CASCADE,
  -- ... 34 columns from columns.json, e.g.:
  wagon_number BIGINT,
  rps          TEXT,
  operation_date TIMESTAMP,
  planned_repair_date DATE,
  -- ...
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX ON dislocation (import_id);
-- helpful indexes on commonly filtered/sorted cols (wagon_number, operation_date, ...).
```

Seed: on startup, if user `test` does not exist, create it with role `admin`, password `test` (bcrypt). Idempotent.

## 3. Auth

- Login → `POST /api/auth/login` returns a **JWT access token** (HS256, secret from env `JWT_SECRET`, TTL 12h) with claims `{ sub: login, role, exp }`.
- Frontend stores the token and sends `Authorization: Bearer <token>` on every request.
- Middleware: `requireAuth` (valid token) and `requireRole(...)`. Viewer and admin can read data; only admin can upload and create signup links.
- Role `service` is a machine account (the Telegram bot). It may call **only** `POST /api/service/imports`; every other authenticated endpoint returns 403 for it. Its token TTL is 15 min. It is created/updated on startup from `SERVICE_LOGIN`/`SERVICE_PASSWORD` (password ≥ 32 chars) and can never be created through a signup link.

## 4. HTTP API

Base path `/api`. All JSON. Errors: `{ "error": "message" }` with appropriate status (400/401/403/404/409/422/500).

| Method | Path | Auth | Body / Query | Response |
|---|---|---|---|---|
| GET  | `/api/health` | none | — | `{ "status": "ok" }` |
| GET  | `/api/columns` | none | — | contents of columns.json `.columns` |
| GET  | `/api/openapi.json` | none | — | OpenAPI 3.1 spec of this API (`backend/internal/openapi/openapi.json`; `DataRow` columns filled from columns.json). A test fails if a route is missing from it. |
| GET  | `/api/docs` | none | — | Swagger UI (HTML) for `/api/openapi.json`; assets from the jsDelivr CDN |
| POST | `/api/auth/login` | none | `{ login, password }` | `{ token, role, login }` |
| GET  | `/api/auth/me` | auth | — | `{ login, role }` |
| POST | `/api/admin/signup-links` | admin | `{ role: "admin"\|"viewer" }` | `{ token, role, expires_at, url }` |
| GET  | `/api/signup-links/:token` | none | — | `{ role, expires_at, valid: bool }` (checks not expired/used) |
| POST | `/api/register` | none | `{ token, login, password }` | `201 { login, role }`; 409 if login taken; 410 if link invalid/expired/used |
| POST | `/api/admin/imports` | admin | multipart `file` (.xlsx) | `201 { import_id, filename, row_count, inserted, updated, errors[], issues[], warnings[] }`; 422 on parse errors with details |
| POST | `/api/service/imports` | service | multipart `file` (.xlsx ≤ 20 MB); header `Idempotency-Key` (optional) | same body as above; `201` new, `200` replay (`replayed: true`); 409 key in progress; 413/415 |
| GET  | `/api/data` | auth | see §5 | `{ rows: [...], total, page, page_size }` |

### Register flow
1. Admin `POST /api/admin/signup-links {role}` → gets `token` + `url` = `${FRONTEND_URL}/register?token=<token>`.
2. Invitee opens url; frontend `GET /api/signup-links/:token` to validate & show role; on submit `POST /api/register {token,login,password}`.
3. Register: verify link valid (exists, `used_at IS NULL`, `expires_at > now()`); login unique; create user with the link's role; set `used_at=now()`. Password min length 4 (prototype).

### Upload / parse rules
- Accept `.xlsx`. Parse sheet `Висновок` (or first sheet). Skip rows 1–2. For each data row where `№ вагона` (xlsx col 2) is non-empty, map xlsx_col → key per columns.json, coercing to the column type. Trim text. Cells that fail integer/date coercion when the cell is non-empty → record a row-level warning but still import the row with NULL for that cell (don't abort the whole file). Create one `imports` row; **upsert** every data row on the business key `(wagon_number, operation_date, operation)` — new key → inserted, existing key → updated (never an error). If the database refuses a specific row (SQLSTATE class 22/23), that row is skipped and reported in `errors: [{line, code, reason}]` while all other rows are stored. Cell coercion problems are reported in `issues: [{line, column, label, type, value, reason}]` (and legacy `warnings` strings). See `docs/telegram/ARCHITECTURE.md`.

## 5. `GET /api/data` — query semantics (v2)

Filtering is limited to **№ вагона** (`wagon_number`) and **дата операции**
(`operation_date`). There is no per-column filtering or per-column sorting.
Ordering: within each wagon, `operation_date ASC`. Across wagons, rows follow the **order the wagons were entered** in the `wagons` list (`array_position`); when no wagon list is given, wagons fall back to `wagon_number ASC`.

Query params:
- `wagons` — comma-separated list of wagon numbers (integers). Optional; empty = all wagons. Non-numeric tokens ignored, duplicates removed.
- `mode` — `current` (default) or `period`.
  - **`current`** (поточна дислокація): the single most recent row per wagon — `DISTINCT ON (wagon_number) ... ORDER BY wagon_number, operation_date DESC`, then ordered `wagon_number ASC, operation_date ASC`. `total` = count of distinct matching wagons.
  - **`period`** (дислокація за період): every row whose `operation_date` is within the inclusive range. `total` = count of matching rows.
- `date_from`, `date_to` — `YYYY-MM-DD`, used only in `period` mode. Inclusive; `date_to` covers the whole day (end at 23:59:59.999). Either may be omitted for an open bound.
- `page` (1-based, default 1), `page_size` (default 50; allowed 25,50,100,200).
- Response `rows`: array of objects keyed by column `key`. Datetimes as **ISO 8601 strings** (`2026-09-01T06:23:00`), integers as numbers, text as strings, missing as `null`. Also include `id`.

Export (`GET /api/data/export`) honors the same `wagons`/`mode`/`date_from`/`date_to` params (no pagination), or `ids=1,2,3` to export a manual selection.

## 6. Frontend URL sharing

Shareable state (encoded in the URL query string, reproduced on load): `wagons`, `mode`, `date_from`, `date_to`, `page`, `page_size`. Per-user table layout — column **order**, **widths**, and **show/hide** — is NOT shared via the URL; it is stored **server-side per account** (`GET`/`PUT /api/preferences`, under the `columnLayout` key), so it follows the user across browsers/devices. `localStorage` is kept only as an instant cache; the server value wins on load.

## 7. Frontend behavior notes (v2)

- Language: **Ukrainian** for all UI chrome. The data **column names stay unchanged** (the original Russian labels from `columns.json`).
- Filter form on top (not per-column): a textarea to paste multiple `№ вагона` values separated by spaces/newlines/tabs/commas (any combination), plus two radio modes — `поточна дислокація` (current) and `дислокація за період` (period, which reveals `Дата з` / `Дата по` date pickers shown as `dd.mm.yyyy` with a calendar + manual entry).
- Table header keeps the two-level group layout (`ВРП ВУ-23` / `ВРП ВУ-36`). No per-column filter row, no sort controls.
- Columns can be **reordered by drag** and **resized by dragging their border**; order + widths + show/hide are persisted per user **server-side** (via `/api/preferences`), cached in `localStorage`.
- Results are visually **grouped by `wagon_number`**: consecutive rows of the same wagon form a group, and groups are separated by a greyed spacer row half the height of a normal cell.
- **Compact rows** (minimal cell height).
- Pagination controls with page size selector (25/50/100/200), default 50.
- Admin actions live in the gear menu (upload, invite). Row selection + delete (admin) + export selected remain.
- Dates `DD.MM.YYYY`, datetimes `DD.MM.YYYY HH:mm`.

## 8. Env vars

Backend: `DATABASE_URL`, `JWT_SECRET`, `FRONTEND_URL`, `PORT` (default 8080), `ADMIN_LOGIN`/`ADMIN_PASSWORD` (initial admin), `SERVICE_LOGIN` (default `telegram-bot`) / `SERVICE_PASSWORD` (enables the service account; ≥ 32 chars).
Frontend (build-time): `VITE_API_BASE` (default `/api` — same origin behind Caddy).

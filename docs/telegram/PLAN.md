# Plan: import dislocation files via Telegram

Status: **implemented**. The manual setup is still to be done, see [SETUP.md](SETUP.md).
Diagrams: [ARCHITECTURE.md](ARCHITECTURE.md).

## Goal

Forward an `.xlsx` to a Telegram bot (private chat) or post it in a channel where
the bot is an admin, and get a reply with:

- how many **new** rows were added (and how many existing rows were updated);
- **one error per line** that could not be stored, with the reason.

Requirements:

- Duplicates behave **like the web upload**: same business key
  `(wagon_number, operation_date, operation)` → the row is **updated**, which is
  not an error.
- Unparseable cells behave like the web upload too: **stored blank** and reported
  as a warning.
- The bot uses a dedicated **service role and service user** to call the API.
- The bot runs on hosting that is **free with no time limit**, and the setup must
  be secure.
- A document lists everything the owner has to do by hand.

## Decisions

| Topic | Decision | Why |
|---|---|---|
| Bot hosting | **Cloudflare Workers + Queues** (free) | Free with no expiry or card. HTTPS, encrypted secrets. Queues joined the free plan on 2026‑02‑04 (10k ops/day). A queue consumer gets 15 min wall time, enough to wait out Render's 30–60 s cold start; plain `waitUntil` is capped at 30 s. |
| Bot language | TypeScript, no framework | About 400 lines, no runtime dependencies. Easy to test with vitest. |
| Reply language | Ukrainian | Matches the web UI. Column labels stay as in `columns.json`. |
| Service auth | Login + password → JWT (role `service`, 15 min TTL) | Reuses the existing `/auth/login` and JWT middleware. The password is ≥ 32 random characters, stored bcrypt-hashed. |
| Service user creation | Env seed `SERVICE_LOGIN` / `SERVICE_PASSWORD` on startup (upsert hash) | Render free has no shell. Rotation is just changing the env var. Invite links can't create service users. |
| Least privilege | `RequireRole(admin, viewer)` on all human endpoints, `RequireRole(service)` on `/api/service/imports` | The service account can import and nothing else. |
| Per-line errors | Batch upsert in a savepoint; on a row-level DB error, roll back and redo row by row with one savepoint each | Fast when everything is valid. Bad lines are skipped instead of failing the whole file. Also benefits the web upload. |
| Idempotency | `Idempotency-Key: tg:<chat_id>:<message_id>` → `imports.external_id` (unique) + `imports.result` (JSONB) | Telegram and Queue retries return the first result instead of importing twice and replying twice. |
| Long reports | Cut the message at 4096 characters and attach the full `*-report.txt` | Telegram message limit. |
| Cold start | Consumer polls `/api/health` for ~2.5 min, then re-enqueues itself with backoff (5 attempts) | Render free sleeps after 15 min idle. |

## What changed

### Backend (Go)

- `migrations/0005_service_role.*`: the `users.role` CHECK now allows `service`.
  `imports` gains `source`, `external_id` (unique when not NULL) and `result`.
- `internal/auth`: adds `RoleService`, `ServiceTTL` (15 min) and
  `RequireRole(roles...)`. `RequireAdmin` now delegates to it.
- `internal/config`: adds `SERVICE_LOGIN` (default `telegram-bot`) and
  `SERVICE_PASSWORD` (≥ 32 chars, must differ from `ADMIN_LOGIN`).
- `internal/db`: adds `SeedServiceUser`, which upserts the hash and refuses to
  touch a human login.
- `internal/parser`: adds `Result.Lines` (the spreadsheet line of each row) and
  `Result.Issues` (structured cell warnings with label and type). Integers out of
  the int64 range now produce a warning instead of overflowing silently.
- `internal/importer` (new): the shared import core (upsert, savepoint fallback,
  idempotent replay), extracted from `handlers.Upload`.
- `internal/handlers`: `Upload` is now a thin wrapper. New `ServiceImport`
  (≤ 20 MB, `.xlsx` only, `Idempotency-Key`).
- `cmd/server`: seeds the service user and adds the new routes and role guards.
- Tests: `auth_test.go` (role matrix, TTL), `parser_test.go` (lines, int range),
  `importer_test.go` (upsert counts, replay, row-level DB rejection; needs
  `TEST_DATABASE_URL`).

### Frontend

- The upload result now also lists lines that were not stored (`errors`).

### Telegram bot (`telegram-bot/`, new)

- `src/index.ts`: webhook (`fetch`) and consumer (`queue`).
- `src/auth.ts`: constant-time secret check and the allowlist.
- `src/telegram.ts`: Bot API client.
- `src/backend.ts`: wake-up, service login, import.
- `src/format.ts`: Ukrainian reply text, truncation, report file.
- `scripts/set-webhook.mjs`: registers the webhook with `secret_token`.
- `test/`: 18 vitest tests (webhook auth and allowlist, formatting, consumer
  success, retry, give-up, permanent errors, attachment).

### Config and docs

- `render.yaml`, `.env.example`, `docker-compose.yml`: new service env vars.
- `docs/telegram/{PLAN,ARCHITECTURE,SETUP}.md`, plus updates to `README.md`,
  `docs/CONTRACT.md` and `docs/DEPLOYMENT.md`.

## Verification

```bash
# backend unit tests
cd backend && go test ./...
# + DB-backed importer tests (disposable database, data is wiped!)
docker run -d --rm --name pg -e POSTGRES_PASSWORD=pw -p 55432:5432 postgres:16
TEST_DATABASE_URL='postgres://postgres:pw@localhost:55432/postgres?sslmode=disable' go test ./internal/importer/
docker stop pg

# bot
cd telegram-bot && npm install && npm run typecheck && npm test
npx wrangler deploy --dry-run --outdir /tmp/out   # bundles without deploying
```

Manual end-to-end check (done locally while developing): with the server running
and `SERVICE_PASSWORD` set,

- service login → `POST /api/service/imports` (sample.xlsx) returned `201`
  with 459 inserted;
- the same `Idempotency-Key` returned `200` with `replayed: true`;
- a non-xlsx file returned `415`;
- an admin on the service route got `403`, and the service account on `/api/data`
  got `403`;
- the admin web upload still worked (459 updated).

Production: follow [SETUP.md](SETUP.md) steps 4–7.

## Possible follow-ups

- Rate-limit `/api/auth/login` (e.g. `go-chi/httprate`) to slow down password guessing.
- `/stats` bot command showing the last imports.
- A GitHub Action that runs `wrangler deploy` on changes to `telegram-bot/**`
  (needs a `CLOUDFLARE_API_TOKEN` repo secret).

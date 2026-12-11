# Telegram import — architecture

Forward a dislocation `.xlsx` to the Telegram bot (private chat) or post it in a
channel where the bot is an admin. The bot imports it through the backend API and
replies with the number of new and updated rows, every line that could not be
stored (with the reason), and cells that were stored as blank.

Setup steps: [SETUP.md](SETUP.md). Design decisions and history: [PLAN.md](PLAN.md).

## Components

| Component | Where it runs | Code |
|---|---|---|
| Telegram bot (webhook + queue consumer) | Cloudflare Workers + Cloudflare Queues (free) | `telegram-bot/` |
| Backend API (`POST /api/service/imports`) | Render (free, Docker) | `backend/` |
| Database | Neon PostgreSQL (free) | `backend/migrations/` |

## Data flow

```mermaid
flowchart LR
  U["👤 User forwards .xlsx<br/>(private chat or channel)"] --> TG["Telegram Bot API"]
  TG -- "① webhook HTTPS<br/>+ X-Telegram-Bot-Api-Secret-Token" --> W["CF Worker<br/>fetch() — webhook"]
  W -- "② enqueue job<br/>{chat, message, file_id}" --> Q[("CF Queue<br/>tg-imports")]
  W -. "200 OK immediately" .-> TG
  Q --> C["CF Worker<br/>queue() — consumer"]
  C -- "③ getFile + download (≤ 20 MB)" --> TG
  C -- "④ GET /api/health (wake up)<br/>POST /api/auth/login (service user)" --> B["Go API<br/>Render"]
  C -- "⑤ POST /api/service/imports<br/>Bearer JWT + Idempotency-Key" --> B
  B -- "upsert rows" --> DB[("Neon<br/>PostgreSQL")]
  C -- "⑥ edit progress message<br/>(+ report .txt if long)" --> TG
  Q -. "after 3 platform retries" .-> DLQ[("tg-imports-dlq")]
```

Why there's a queue: Telegram expects a quick webhook answer, and `waitUntil()`
work is cut off 30 s after the response. A sleeping Render free instance can take
30–60 s to wake up. A queue consumer gets up to 15 minutes of wall time, so the
webhook only acknowledges and enqueues, and the consumer does the slow part.

## Sequence

```mermaid
sequenceDiagram
  autonumber
  actor User
  participant TG as Telegram
  participant WH as Worker (webhook)
  participant Q as Queue
  participant C as Worker (consumer)
  participant API as Backend API
  participant DB as Postgres

  User->>TG: forward disl.xlsx
  TG->>WH: POST /telegram/webhook (secret header)
  WH->>WH: check secret, check allowlist, .xlsx, ≤ 20 MB
  WH->>Q: send job (attempt 1)
  WH-->>TG: 200 OK
  Q->>C: deliver job
  C->>TG: reply "⏳ Імпортую «disl.xlsx»…"
  C->>TG: getFile + download
  loop until healthy (≤ ~2.5 min)
    C->>API: GET /api/health
  end
  alt backend still asleep / 5xx / network error
    C->>TG: edit "⏳ … сервер прокидається, спроба N"
    C->>Q: re-enqueue (attempt+1, delay 30s·2^n, max 5 attempts)
  else backend up
    C->>API: POST /api/auth/login (service user)
    API-->>C: JWT (role=service, 15 min)
    C->>API: POST /api/service/imports (file, Idempotency-Key tg:chat:msg)
    API->>DB: INSERT … ON CONFLICT DO UPDATE (batch, savepoint)
    opt a row is refused by the DB
      API->>DB: rollback savepoint, retry row-by-row
    end
    API-->>C: {inserted, updated, errors[], issues[]}
    C->>TG: edit progress → result summary
    opt summary > 4096 chars
      C->>TG: sendDocument disl-report.txt
    end
  end
```

## Trust boundaries and secrets

```mermaid
flowchart TB
  subgraph Telegram["Telegram cloud"]
    BOT["Bot @YourBot<br/>knows: bot token, webhook secret_token"]
  end
  subgraph CF["Cloudflare (Workers + Queues)"]
    WK["dislocator-telegram-bot<br/>secrets: TELEGRAM_BOT_TOKEN,<br/>TELEGRAM_WEBHOOK_SECRET, SERVICE_PASSWORD<br/>vars: allowlists, API_BASE_URL"]
  end
  subgraph Render["Render"]
    API["Go API<br/>env: JWT_SECRET, SERVICE_PASSWORD,<br/>DATABASE_URL"]
  end
  subgraph Neon["Neon"]
    PG[("users.password_hash (bcrypt)<br/>imports, dislocation")]
  end
  BOT -- "HTTPS, secret header" --> WK
  WK -- "HTTPS, bot token in URL" --> BOT
  WK -- "HTTPS, service JWT" --> API
  API -- "TLS (sslmode=require)" --> PG
```

## Security model

| Threat | Mitigation |
|---|---|
| Someone calls the webhook URL directly | Telegram sends `X-Telegram-Bot-Api-Secret-Token`. The Worker compares it in constant time and returns 401 otherwise. If no secret is configured, every request is rejected. |
| A stranger messages the bot | Only `ALLOWED_USER_IDS` (private chat) and `ALLOWED_CHAT_IDS` (channels) are processed. Everyone else is **silently ignored**: no reply, so the bot doesn't reveal anything. Only their ids are logged, which helps you fill the allowlist. |
| Bot added to random groups | BotFather `/setjoingroups → Disable`. Groups aren't processed unless allowlisted anyway. |
| Bot secret leaks from the Worker | The service account can **only** `POST /api/service/imports`. It gets 403 on data, export, delete, invites and preferences. Its JWT lives 15 minutes. Rotation is described in SETUP.md. |
| Service account used from the web UI | `RequireRole(admin, viewer)` guards every human endpoint, so the service role can't read anything. |
| Service account created via an invite link | `signup_links.role` CHECK allows only admin/viewer. The service user exists only through the `SERVICE_LOGIN` / `SERVICE_PASSWORD` env seed, which also refuses to take over a human login. |
| Weak service password | The backend refuses to start if `SERVICE_PASSWORD` is shorter than 32 characters. It's stored as a bcrypt hash. |
| Duplicate import on retries | Telegram redelivery and queue retries reuse `Idempotency-Key = tg:<chat_id>:<message_id>`. The backend stores the result in `imports.result` and replays it (`replayed: true`). Re-importing the same rows is harmless anyway, because it's an upsert. |
| Bot uses a human account by mistake | The Worker checks that `/auth/login` returned `role: "service"` and aborts otherwise. |
| Secrets in git or logs | Secrets live only in `wrangler secret` and the Render env. `wrangler.toml` holds non-secret vars only. Logs contain ids and counts, never tokens or file contents. |
| Oversized uploads | The Worker rejects files over 20 MB (Telegram limit). The backend caps the service upload body at about 21 MB and accepts only `.xlsx`. |
| Transport | HTTPS on every hop (Telegram ↔ Cloudflare ↔ Render), TLS to Neon. |

## Import semantics (same as the web upload)

- Every data row (line ≥ 3 with a non-empty `№ вагона`) is **upserted** on the
  business key `(wagon_number, operation_date, operation)`. A new key is counted as
  **Нових** (new), an existing key as **Оновлено** (updated). A duplicate is never
  an error.
- A non-empty cell that can't be converted to its column type is stored as
  **NULL**. It's reported as a warning ("Збережено, але клітинку залишено
  порожньою", stored but the cell was left empty) with the line, the column label
  and the value.
- A line the database refuses (SQLSTATE class 22/23) is **not stored**. It's
  reported as an error ("Не додано", not added) with the line and the reason. All
  other lines are still committed: the fast batch runs inside a savepoint, and on
  failure the import falls back to one savepoint per row.
- Errors that aren't caused by a single row (connection lost and similar) abort
  the whole import, nothing is stored, and the bot retries.

## Backend API used by the bot

`POST /api/service/imports?source=telegram`. Role `service`.

- Body: multipart `file` (`.xlsx`, ≤ 20 MB).
- Header `Idempotency-Key` (optional, ≤ 200 characters).
- `201` new import, `200` replay of an earlier one:

```json
{
  "import_id": 42, "filename": "disl.xlsx", "row_count": 459,
  "inserted": 120, "updated": 339,
  "errors":  [{ "line": 57, "code": "22003", "reason": "value out of range ..." }],
  "issues":  [{ "line": 88, "column": "operation_date", "label": "дата операции",
                "type": "datetime", "value": "32.13.2026", "reason": "cannot parse date ..." }],
  "warnings": ["row 88, column \"operation_date\": cannot parse date ..."],
  "replayed": false
}
```

- `401` no or bad token · `403` not a service account · `409` same key still being
  processed (retry) · `413` too large · `415` not `.xlsx` · `422` unreadable
  workbook or no data rows · `500` storage failure (retry).

## Limits and failure modes

| Item | Free-tier limit | Effect |
|---|---|---|
| Workers requests | 100,000 per day | One per Telegram update, far more than needed. |
| Workers CPU | 10 ms per invocation (network waits don't count) | The bot only moves bytes and formats text. XLSX parsing happens in Go on Render. |
| Queues | 10,000 operations per day (write + read + delete ≈ 3 per file; retries add more) | About 3,000 files per day. |
| Queue retention | 24 h | Undelivered jobs older than a day are dropped. |
| Telegram download | 20 MB per file | Bigger files: use the web upload. The bot says so. |
| Telegram message | 4096 characters | Longer reports are cut short and the full list is attached as `*-report.txt`. |
| Render cold start | 30–60 s | The consumer polls `/api/health` for up to ~2.5 min, then re-enqueues itself (5 attempts, 30 s → 8 min delays). |

If Cloudflare's free tier ever changes, the fallback is to move the same logic into
the Go backend as a webhook handler. Render redelivers through Telegram's own
retries, and the idempotency key already makes that safe.

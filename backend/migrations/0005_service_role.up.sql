-- Service role + import idempotency for machine clients (Telegram bot).

-- 1) Allow the 'service' role on users. signup_links keeps its own CHECK
--    (admin/viewer only), so a service account can never be created through an
--    invite link — only by the backend's env-driven seed.
ALTER TABLE users DROP CONSTRAINT IF EXISTS users_role_check;
ALTER TABLE users ADD CONSTRAINT users_role_check
    CHECK (role IN ('admin','viewer','service'));

-- 2) Import provenance + idempotency.
--    source      — 'web' (admin UI upload) or 'telegram'.
--    external_id — caller-supplied idempotency key (e.g. tg:<chat>:<message>);
--                  NULL for web uploads. Unique so a retried request is detected.
--    result      — the JSON summary returned to the caller, replayed on retry.
ALTER TABLE imports ADD COLUMN IF NOT EXISTS source TEXT NOT NULL DEFAULT 'web';
ALTER TABLE imports ADD COLUMN IF NOT EXISTS external_id TEXT;
ALTER TABLE imports ADD COLUMN IF NOT EXISTS result JSONB;
CREATE UNIQUE INDEX IF NOT EXISTS imports_external_id_key
    ON imports (external_id) WHERE external_id IS NOT NULL;

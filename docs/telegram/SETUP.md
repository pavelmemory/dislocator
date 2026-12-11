# Telegram import — what you need to do yourself

Everything in this repo is ready. This checklist covers the manual parts:
accounts, secrets, deployment and the first test. It takes about 30 minutes.
How it works: [ARCHITECTURE.md](ARCHITECTURE.md).

**Prerequisites:** the web app is already deployed as described in
[../DEPLOYMENT.md](../DEPLOYMENT.md) (Neon + Render + Netlify), and you have
**Node.js ≥ 22.12** (Node 22 LTS; it ships with npm 10 — no separate npm install needed) and `openssl` on your computer.

| # | Where | What | Done |
|---|---|---|---|
| 1 | Telegram / @BotFather | Create the bot, save the token, lock it down | ☐ |
| 2 | Telegram | Find your user id (and channel id) | ☐ |
| 3 | Your terminal | Generate two secrets | ☐ |
| 4 | Render | Enable the service account, redeploy, verify | ☐ |
| 5 | Cloudflare | Sign up, create queues, set secrets, deploy the Worker | ☐ |
| 6 | Your terminal | Register the webhook | ☐ |
| 7 | Telegram | Smoke test | ☐ |

---

## 1. Create the bot (@BotFather)

1. In Telegram, open **@BotFather** → `/newbot`.
2. Choose a display name (e.g. `Dislocator Import`) and a username that ends in
   `bot` (e.g. `dislocator_import_bot`).
3. BotFather replies with a **token** like `1234567890:AAE…`. This is your
   `TELEGRAM_BOT_TOKEN`. Treat it like a password: anyone with it controls the bot.
4. Lock the bot down:
   - `/setjoingroups` → choose your bot → **Disable** (nobody can add it to groups).
   - Leave `/setprivacy` **Enabled** (the default).
5. Optional: `/setdescription`, `/setabouttext`, `/setuserpic`.

## 2. Find the ids to allow

The bot ignores everyone who isn't on its allowlist.

- **Your user id** (for forwarding files to the bot in a private chat): message
  **@userinfobot** and it replies with your numeric `Id`. Repeat for every person
  who should be able to import.
- **Channel id** (optional, if you want to post files in a channel):
  1. Open the channel → *Administrators* → *Add admin* → pick your bot. It only
     needs **Post messages** (to reply).
  2. Get the id. Easiest way: finish steps 5–6 with the channel not yet in
     `ALLOWED_CHAT_IDS`, post a file, and run `npx wrangler tail`. The ignored
     post is logged as `{"event":"ignored_unauthorized","chat_id":-100…}`.
     Channel ids start with `-100`.

The same `wrangler tail` trick works for user ids.

## 3. Generate secrets

```bash
openssl rand -base64 48 | tr -d '\n'; echo   # → SERVICE_PASSWORD (≥ 32 chars)
openssl rand -hex 32                          # → TELEGRAM_WEBHOOK_SECRET
```

Keep both in your password manager. `SERVICE_PASSWORD` goes to **both** Render and
Cloudflare. `TELEGRAM_WEBHOOK_SECRET` goes to Cloudflare and is used once in step 6.

## 4. Enable the service account on the backend (Render)

1. Push this code to GitHub (Render redeploys from `main`).
2. Render dashboard → **dislocator-api** → **Environment** → add:
   - `SERVICE_PASSWORD` = the value from step 3
   - `SERVICE_LOGIN` = `telegram-bot` (already in `render.yaml`; any name that
     isn't a human login works)
3. Save. Render redeploys. On startup the backend runs migration
   `0005_service_role` and creates or updates the `telegram-bot` user with role
   `service`. The log shows `service user "telegram-bot" enabled`.
4. Verify (replace the URL and password):

   ```bash
   API=https://dislocator-api.onrender.com/api
   TOKEN=$(curl -s $API/auth/login -H 'Content-Type: application/json' \
     -d '{"login":"telegram-bot","password":"<SERVICE_PASSWORD>"}' | sed -E 's/.*"token":"([^"]+)".*/\1/')
   curl -s -o /dev/null -w '%{http_code}\n' -H "Authorization: Bearer $TOKEN" $API/data
   # → 403  (the service account cannot read data — correct)
   ```

## 5. Deploy the bot (Cloudflare Workers, free)

1. Sign up at <https://dash.cloudflare.com/sign-up>. The free plan needs no
   credit card.
2. In the repo:

   ```bash
   cd telegram-bot
   npm install
   npx wrangler login                       # opens the browser once
   npx wrangler queues create tg-imports
   npx wrangler queues create tg-imports-dlq
   ```

3. Edit the `[vars]` in `telegram-bot/wrangler.toml`:
   - `API_BASE_URL` = your Render URL **with `/api`**, e.g.
     `https://dislocator-api.onrender.com/api`
   - `SERVICE_LOGIN` = same as on Render (`telegram-bot`)
   - `ALLOWED_USER_IDS` = comma-separated user ids from step 2, e.g. `"123456789,987654321"`
   - `ALLOWED_CHAT_IDS` = channel ids, e.g. `"-1001234567890"` (or `""`)

   These ids aren't secret, so they can be committed.
4. Store the secrets. Each command prompts for the value, which is never written
   to disk:

   ```bash
   npx wrangler secret put TELEGRAM_BOT_TOKEN
   npx wrangler secret put TELEGRAM_WEBHOOK_SECRET
   npx wrangler secret put SERVICE_PASSWORD
   ```

5. Deploy:

   ```bash
   npm test          # optional sanity check
   npx wrangler deploy
   ```

   Note the printed URL, e.g. `https://dislocator-telegram-bot.<your-subdomain>.workers.dev`.
   The first deploy asks you to pick a free `workers.dev` subdomain.

## 6. Point Telegram at the Worker

```bash
cd telegram-bot
TELEGRAM_BOT_TOKEN='<token>' \
TELEGRAM_WEBHOOK_SECRET='<webhook secret from step 3>' \
WORKER_URL='https://dislocator-telegram-bot.<your-subdomain>.workers.dev' \
npm run set-webhook
```

Expected output: `setWebhook: ok` and `getWebhookInfo` showing your URL with no
`last_error_message`. (Start the line with a space so the token doesn't end up in
your shell history, if your shell supports that.)

## 7. Smoke test

1. Run `npx wrangler tail` in one terminal to watch the logs.
2. In Telegram, open your bot → **Start** → forward or send
   `backend/testdata/sample.xlsx`.
3. Within a few seconds you should get "⏳ Імпортую «sample.xlsx»…". If Render was
   asleep, it can take up to a minute. The message then changes to
   `✅ Імпорт «sample.xlsx» завершено … Нових: N · Оновлено: M …`.
4. Send the same file again as a **new** message. Expect `Нових: 0 · Оновлено: 459`.
5. Check the rows in the web UI.

---

## Day-to-day operations

| Task | How |
|---|---|
| Watch logs | `cd telegram-bot && npx wrangler tail` (or Cloudflare dashboard → Workers → *Logs*) |
| Allow another person or channel | Edit `ALLOWED_USER_IDS` / `ALLOWED_CHAT_IDS` in `wrangler.toml` → `npx wrangler deploy` |
| Rotate the service password | New value: Render env `SERVICE_PASSWORD` (redeploy) **and** `npx wrangler secret put SERVICE_PASSWORD`. The backend updates the hash on startup. |
| Rotate the bot token | @BotFather → `/revoke` → `npx wrangler secret put TELEGRAM_BOT_TOKEN` → re-run step 6 |
| Rotate the webhook secret | `npx wrangler secret put TELEGRAM_WEBHOOK_SECRET` → re-run step 6 with the new value |
| Disable the bot quickly | Stop updates: `curl https://api.telegram.org/bot<token>/deleteWebhook`. Cut off API access: set a new random `SERVICE_PASSWORD` on Render only. (Just deleting the env var does **not** remove the existing user.) |
| Update bot code | `cd telegram-bot && npx wrangler deploy` |
| Inspect failed jobs | Cloudflare dashboard → Queues → `tg-imports-dlq` (kept 24 h on the free plan) |

## Troubleshooting

| Symptom | Likely cause / fix |
|---|---|
| Bot never answers | The webhook isn't set or is failing: run `getWebhookInfo` (step 6 prints it). With `last_error_message: 401`, the webhook secret in Cloudflare and the one passed to `set-webhook` differ. |
| Bot never answers, `wrangler tail` shows `ignored_unauthorized` | Your id isn't in `ALLOWED_USER_IDS` / `ALLOWED_CHAT_IDS`. Add the logged id and redeploy. |
| "помилка налаштування бота (сервісний обліковий запис)" | `SERVICE_PASSWORD` differs between Render and Cloudflare, `SERVICE_LOGIN` differs, or `SERVICE_LOGIN` is a human account. |
| "сервер прокидається, спроба N" for a long time | Render is down or `API_BASE_URL` is wrong (it must end in `/api`). Check `https://…/api/health`. |
| "файл не схожий на звіт дислокації" | The file isn't a valid `.xlsx` (e.g. an old `.xls` renamed). Save it as `.xlsx`. |
| "Файл більший за 20 МБ" | Telegram limit for bots. Use the web upload. |
| Posted in a channel, nothing happens | The bot must be a channel **admin**, and the channel id must be in `ALLOWED_CHAT_IDS`. |

## Costs

Everything here runs on free tiers with no time limit: Cloudflare Workers Free
(100k requests/day), Cloudflare Queues on the Workers Free plan (10k
operations/day, since Feb 2026), Render Free, and Neon Free. No credit card is
needed for Cloudflare.

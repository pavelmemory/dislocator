// Registers the Worker as the bot's webhook.
//
//   TELEGRAM_BOT_TOKEN=... TELEGRAM_WEBHOOK_SECRET=... \
//   WORKER_URL=https://dislocator-telegram-bot.<you>.workers.dev \
//   npm run set-webhook
//
// Use the same TELEGRAM_WEBHOOK_SECRET you stored with `wrangler secret put`.
const { TELEGRAM_BOT_TOKEN: token, TELEGRAM_WEBHOOK_SECRET: secret, WORKER_URL: worker } = process.env;
if (!token || !secret || !worker) {
  console.error('Set TELEGRAM_BOT_TOKEN, TELEGRAM_WEBHOOK_SECRET and WORKER_URL.');
  process.exit(1);
}
if (!/^[A-Za-z0-9_-]{1,256}$/.test(secret)) {
  console.error('TELEGRAM_WEBHOOK_SECRET may only contain A-Z a-z 0-9 _ - (1-256 chars).');
  process.exit(1);
}
const api = (method, body) =>
  fetch(`https://api.telegram.org/bot${token}/${method}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body ?? {}),
  }).then((r) => r.json());

const url = `${worker.replace(/\/+$/, '')}/telegram/webhook`;
const set = await api('setWebhook', {
  url,
  secret_token: secret,
  allowed_updates: ['message', 'channel_post'],
  drop_pending_updates: true,
  max_connections: 10,
});
console.log('setWebhook:', set.ok ? 'ok' : set.description);
const info = await api('getWebhookInfo');
const { url: u, pending_update_count, last_error_message } = info.result ?? {};
console.log('getWebhookInfo:', { url: u, pending_update_count, last_error_message });
process.exit(set.ok ? 0 : 1);

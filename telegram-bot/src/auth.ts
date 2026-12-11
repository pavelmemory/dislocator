// Request authentication (webhook secret) and sender authorization (allowlist).
import type { Env, TgMessage } from './types';

/** Constant-time string comparison (avoids leaking the secret via timing). */
export function safeEqual(a: string, b: string): boolean {
  const enc = new TextEncoder();
  const x = enc.encode(a);
  const y = enc.encode(b);
  // Compare over the longer length so the time does not depend on where the
  // first difference is; a length mismatch still fails.
  const len = Math.max(x.length, y.length);
  let diff = x.length ^ y.length;
  for (let i = 0; i < len; i++) {
    diff |= (x[i] ?? 0) ^ (y[i] ?? 0);
  }
  return diff === 0;
}

/** True when the request carries Telegram's secret_token header for our webhook. */
export function isFromTelegram(req: Request, env: Env): boolean {
  const got = req.headers.get('X-Telegram-Bot-Api-Secret-Token') ?? '';
  return env.TELEGRAM_WEBHOOK_SECRET.length > 0 && safeEqual(got, env.TELEGRAM_WEBHOOK_SECRET);
}

export function parseIds(list: string | undefined): Set<number> {
  const ids = new Set<number>();
  for (const part of (list ?? '').split(/[\s,]+/)) {
    if (part === '') continue;
    const n = Number(part);
    if (Number.isSafeInteger(n)) ids.add(n);
  }
  return ids;
}

/**
 * A message may trigger an import when:
 *  - it was posted in an allowlisted chat (channel, or a private chat id), or
 *  - it was sent in a private chat by an allowlisted user.
 */
export function isAllowed(msg: TgMessage, env: Env): boolean {
  if (parseIds(env.ALLOWED_CHAT_IDS).has(msg.chat.id)) return true;
  return (
    msg.chat.type === 'private' &&
    msg.from !== undefined &&
    parseIds(env.ALLOWED_USER_IDS).has(msg.from.id)
  );
}

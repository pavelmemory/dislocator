// Dislocator Telegram import bot (Cloudflare Worker).
//
//   Telegram ──webhook──▶ fetch()  ──enqueue──▶ Queue ──▶ queue()  ──▶ backend API
//                         (fast ack)                     (download, import, reply)
//
// See docs/telegram/ARCHITECTURE.md.
import { isAllowed, isFromTelegram } from './auth';
import { Backend, BackendError } from './backend';
import { formatResult, TEXT } from './format';
import { MAX_DOWNLOAD_BYTES, Telegram, TelegramError } from './telegram';
import type { Env, ImportJob, TgMessage, TgUpdate } from './types';

export const WEBHOOK_PATH = '/telegram/webhook';

/** Our own attempts per file (transient failures only). */
export const MAX_ATTEMPTS = 5;

/** Delay before attempt n+1 (seconds). */
export function retryDelaySeconds(attempt: number): number {
  return Math.min(30 * 2 ** (attempt - 1), 600);
}

// ---------------------------------------------------------------- webhook ---

export async function handleWebhook(req: Request, env: Env): Promise<Response> {
  const url = new URL(req.url);
  if (url.pathname !== WEBHOOK_PATH) return new Response('not found', { status: 404 });
  if (req.method !== 'POST') return new Response('method not allowed', { status: 405 });
  if (!isFromTelegram(req, env)) return new Response('unauthorized', { status: 401 });

  let update: TgUpdate;
  try {
    update = (await req.json()) as TgUpdate;
  } catch {
    return new Response('bad request', { status: 400 });
  }

  const msg = update.message ?? update.channel_post;
  if (!msg) return ok();

  if (!isAllowed(msg, env)) {
    // Logged (ids only) so the admin can find ids for the allowlist via `wrangler tail`.
    console.log(
      JSON.stringify({
        event: 'ignored_unauthorized',
        chat_id: msg.chat.id,
        chat_type: msg.chat.type,
        from_id: msg.from?.id,
      }),
    );
    return ok();
  }

  const tg = new Telegram(env.TELEGRAM_BOT_TOKEN);
  try {
    await handleAllowedMessage(msg, env, tg);
  } catch (e) {
    if (e instanceof TelegramError && e.permanent) {
      console.error(JSON.stringify({ event: 'telegram_error', method: e.method, status: e.status }));
      return ok(); // retrying would fail the same way
    }
    // Queue or transient Telegram failure: let Telegram redeliver the update.
    console.error(JSON.stringify({ event: 'webhook_error', error: String(e) }));
    return new Response('retry', { status: 500 });
  }
  return ok();
}

async function handleAllowedMessage(msg: TgMessage, env: Env, tg: Telegram): Promise<void> {
  const isChannel = msg.chat.type === 'channel';
  const doc = msg.document;

  if (!doc) {
    // Do not spam channels with hints for ordinary posts.
    if (!isChannel) await tg.sendMessage(msg.chat.id, TEXT.help, msg.message_id);
    return;
  }
  const name = doc.file_name ?? 'file.xlsx';
  if (!name.toLowerCase().endsWith('.xlsx')) {
    if (!isChannel) await tg.sendMessage(msg.chat.id, TEXT.notXlsx, msg.message_id);
    return;
  }
  if ((doc.file_size ?? 0) > MAX_DOWNLOAD_BYTES) {
    await tg.sendMessage(msg.chat.id, TEXT.tooBig, msg.message_id);
    return;
  }

  const job: ImportJob = {
    chatId: msg.chat.id,
    messageId: msg.message_id,
    fileId: doc.file_id,
    fileName: name,
    attempt: 1,
  };
  await env.IMPORT_QUEUE.send(job);
  console.log(JSON.stringify({ event: 'enqueued', chat_id: job.chatId, message_id: job.messageId }));
}

function ok(): Response {
  return new Response('ok');
}

// --------------------------------------------------------------- consumer ---

export interface ConsumerDeps {
  tg?: Telegram;
  backend?: Backend;
}

/** Process one job. Never throws for expected failures; reschedules transient ones. */
export async function processJob(job: ImportJob, env: Env, deps: ConsumerDeps = {}): Promise<void> {
  const tg = deps.tg ?? new Telegram(env.TELEGRAM_BOT_TOKEN);
  const backend = deps.backend ?? new Backend(env);
  const log = (event: string, extra: Record<string, unknown> = {}) =>
    console.log(
      JSON.stringify({ event, chat_id: job.chatId, message_id: job.messageId, attempt: job.attempt, ...extra }),
    );

  if (job.progressMessageId === undefined) {
    try {
      job.progressMessageId = await tg.sendMessage(job.chatId, TEXT.progress(job.fileName), job.messageId);
    } catch (e) {
      log('progress_message_failed', { error: String(e) });
    }
  }

  try {
    const content = await tg.downloadFile(job.fileId);
    await backend.wakeUp();
    const token = await backend.login();
    const result = await backend.importFile(token, job.fileName, content, `tg:${job.chatId}:${job.messageId}`);
    log('imported', {
      import_id: result.import_id,
      inserted: result.inserted,
      updated: result.updated,
      errors: result.errors.length,
      replayed: result.replayed,
    });

    const reply = formatResult(result);
    await tg.replyOrEdit(job.chatId, job.messageId, job.progressMessageId, reply.text);
    if (reply.attachment) {
      await tg.sendDocument(job.chatId, reply.attachment.fileName, reply.attachment.content, job.messageId);
    }
  } catch (e) {
    const permanent =
      (e instanceof BackendError && e.permanent) || (e instanceof TelegramError && e.permanent);
    log('import_failed', { error: String(e), permanent });

    if (permanent) {
      await tg.replyOrEdit(job.chatId, job.messageId, job.progressMessageId, TEXT.failed(job.fileName, reason(e)));
      return;
    }
    if (job.attempt >= MAX_ATTEMPTS) {
      await tg.replyOrEdit(job.chatId, job.messageId, job.progressMessageId, TEXT.gaveUp(job.fileName));
      return;
    }
    const next: ImportJob = { ...job, attempt: job.attempt + 1 };
    if (job.progressMessageId !== undefined) {
      await tg
        .editMessageText(job.chatId, job.progressMessageId, TEXT.waking(job.fileName, next.attempt))
        .catch(() => undefined);
    }
    await env.IMPORT_QUEUE.send(next, { delaySeconds: retryDelaySeconds(job.attempt) });
  }
}

function reason(e: unknown): string {
  if (e instanceof BackendError) {
    if (e.status === 401 || e.status === 403) return TEXT.misconfigured;
    if (e.status === 422) {
      return e.message.includes('no data rows') ? TEXT.noRows : TEXT.parseFailed;
    }
    return e.message;
  }
  if (e instanceof TelegramError) return `Telegram: ${e.description}`;
  return String(e);
}

export async function handleQueue(batch: MessageBatch<ImportJob>, env: Env): Promise<void> {
  for (const m of batch.messages) {
    try {
      await processJob(m.body, env);
      m.ack();
    } catch (e) {
      // Unexpected (e.g. Telegram down while replying): let the platform retry,
      // and after max_retries the message lands in the dead-letter queue.
      console.error(JSON.stringify({ event: 'consumer_error', error: String(e) }));
      m.retry({ delaySeconds: 60 });
    }
  }
}

export default {
  fetch: (req: Request, env: Env) => handleWebhook(req, env),
  queue: (batch: MessageBatch<ImportJob>, env: Env) => handleQueue(batch, env),
} satisfies ExportedHandler<Env, ImportJob>;

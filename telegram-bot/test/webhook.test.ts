import { afterEach, describe, expect, it, vi } from 'vitest';
import { handleWebhook } from '../src/index';
import { safeEqual } from '../src/auth';
import { makeEnv, mockFetch, tgOk } from './helpers';

afterEach(() => vi.unstubAllGlobals());

const URL = 'https://bot.example.test/telegram/webhook';
function post(update: unknown, secret = 'hook-secret') {
  return new Request(URL, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-Telegram-Bot-Api-Secret-Token': secret },
    body: JSON.stringify(update),
  });
}
const doc = (name = 'disl.xlsx', size = 1000) => ({
  file_id: 'F1',
  file_unique_id: 'U1',
  file_name: name,
  file_size: size,
});
const privateMsg = (fromId: number, extra: object) => ({
  update_id: 1,
  message: { message_id: 7, chat: { id: fromId, type: 'private' }, from: { id: fromId }, ...extra },
});

describe('safeEqual', () => {
  it('compares strings', () => {
    expect(safeEqual('abc', 'abc')).toBe(true);
    expect(safeEqual('abc', 'abd')).toBe(false);
    expect(safeEqual('abc', 'abcd')).toBe(false);
    expect(safeEqual('', '')).toBe(true);
  });
});

describe('webhook', () => {
  it('rejects a missing or wrong secret', async () => {
    const env = makeEnv();
    expect((await handleWebhook(post({}, 'wrong'), env)).status).toBe(401);
    const noHeader = new Request(URL, { method: 'POST', body: '{}' });
    expect((await handleWebhook(noHeader, env)).status).toBe(401);
    expect(env.sent).toHaveLength(0);
  });

  it('rejects everything when no secret is configured', async () => {
    const env = makeEnv({ TELEGRAM_WEBHOOK_SECRET: '' });
    expect((await handleWebhook(post({}, ''), env)).status).toBe(401);
  });

  it('404s other paths', async () => {
    const env = makeEnv();
    const res = await handleWebhook(new Request('https://bot.example.test/'), env);
    expect(res.status).toBe(404);
  });

  it('silently ignores users that are not allowlisted', async () => {
    const calls = mockFetch({});
    const env = makeEnv();
    const res = await handleWebhook(post(privateMsg(999, { document: doc() })), env);
    expect(res.status).toBe(200);
    expect(env.sent).toHaveLength(0);
    expect(calls).toHaveLength(0); // no reply at all
  });

  it('enqueues an xlsx from an allowlisted user', async () => {
    mockFetch({});
    const env = makeEnv();
    const res = await handleWebhook(post(privateMsg(111, { document: doc() })), env);
    expect(res.status).toBe(200);
    expect(env.sent).toEqual([
      { job: { chatId: 111, messageId: 7, fileId: 'F1', fileName: 'disl.xlsx', attempt: 1 }, delay: undefined },
    ]);
  });

  it('enqueues a channel post from an allowlisted channel', async () => {
    mockFetch({});
    const env = makeEnv();
    const update = {
      update_id: 2,
      channel_post: { message_id: 9, chat: { id: -1001234, type: 'channel' }, document: doc() },
    };
    await handleWebhook(post(update), env);
    expect(env.sent[0]?.job.chatId).toBe(-1001234);
  });

  it('replies with a hint for non-xlsx files and too-big files', async () => {
    const calls = mockFetch({ sendMessage: () => tgOk({ message_id: 1 }) });
    const env = makeEnv();
    await handleWebhook(post(privateMsg(111, { document: doc('a.pdf') })), env);
    await handleWebhook(post(privateMsg(111, { document: doc('a.xlsx', 25 * 1024 * 1024) })), env);
    expect(env.sent).toHaveLength(0);
    expect(calls.map((c) => (c.body as { text: string }).text)).toEqual([
      expect.stringContaining('.xlsx'),
      expect.stringContaining('20 МБ'),
    ]);
  });

  it('asks Telegram to redeliver when the queue is unavailable', async () => {
    mockFetch({});
    const env = makeEnv();
    (env.IMPORT_QUEUE.send as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new Error('queue down'));
    const res = await handleWebhook(post(privateMsg(111, { document: doc() })), env);
    expect(res.status).toBe(500);
  });
});

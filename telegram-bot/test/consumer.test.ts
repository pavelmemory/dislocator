import { afterEach, describe, expect, it, vi } from 'vitest';
import { MAX_ATTEMPTS, processJob } from '../src/index';
import { Backend } from '../src/backend';
import type { ImportJob, ImportResult } from '../src/types';
import { makeEnv, mockFetch, tgOk } from './helpers';

afterEach(() => vi.unstubAllGlobals());

const job = (over: Partial<ImportJob> = {}): ImportJob => ({
  chatId: 111,
  messageId: 7,
  fileId: 'F1',
  fileName: 'disl.xlsx',
  attempt: 1,
  ...over,
});
const result: ImportResult = {
  import_id: 1,
  filename: 'disl.xlsx',
  row_count: 3,
  inserted: 2,
  updated: 1,
  errors: [],
  issues: [],
  replayed: false,
};
const fast = (env: ReturnType<typeof makeEnv>) =>
  new Backend(env, { wakeTimeoutMs: 0, wakeIntervalMs: 0, sleep: async () => {} });

function telegramRoutes() {
  return {
    '/sendMessage': () => tgOk({ message_id: 500 }),
    '/editMessageText': () => tgOk(true),
    '/sendDocument': () => tgOk({ message_id: 501 }),
    '/getFile': () => tgOk({ file_path: 'documents/file_1.xlsx' }),
    '/file/bot': () => new Response(new Uint8Array([1, 2, 3])),
  };
}

describe('processJob', () => {
  it('downloads, imports with an idempotency key and edits the progress message', async () => {
    let importReq: Request | undefined;
    const calls = mockFetch({
      ...telegramRoutes(),
      '/api/health': () => Response.json({ status: 'ok' }),
      '/api/auth/login': () => Response.json({ token: 'JWT', role: 'service', login: 'telegram-bot' }),
      '/api/service/imports': (req) => {
        importReq = req;
        return Response.json(result, { status: 201 });
      },
    });
    const env = makeEnv();
    await processJob(job(), env, { backend: fast(env) });

    expect(importReq?.headers.get('Idempotency-Key')).toBe('tg:111:7');
    expect(importReq?.headers.get('Authorization')).toBe('Bearer JWT');
    const login = calls.find((c) => c.url.endsWith('/api/auth/login'));
    expect(login?.body).toEqual({ login: 'telegram-bot', password: 'p'.repeat(40) });
    const edit = calls.find((c) => c.url.endsWith('/editMessageText'));
    expect((edit?.body as { message_id: number; text: string }).message_id).toBe(500);
    expect((edit?.body as { text: string }).text).toContain('Нових: 2 · Оновлено: 1');
    expect(env.sent).toHaveLength(0);
  });

  it('re-enqueues with a delay while the backend is asleep', async () => {
    mockFetch({ ...telegramRoutes(), '/api/health': () => new Response('', { status: 502 }) });
    const env = makeEnv();
    await processJob(job(), env, { backend: fast(env) });
    expect(env.sent).toHaveLength(1);
    expect(env.sent[0]?.job).toMatchObject({ attempt: 2, progressMessageId: 500 });
    expect(env.sent[0]?.delay).toBeGreaterThan(0);
  });

  it('gives up after MAX_ATTEMPTS and tells the user', async () => {
    const calls = mockFetch({ ...telegramRoutes(), '/api/health': () => new Response('', { status: 502 }) });
    const env = makeEnv();
    await processJob(job({ attempt: MAX_ATTEMPTS, progressMessageId: 500 }), env, { backend: fast(env) });
    expect(env.sent).toHaveLength(0);
    const edit = calls.filter((c) => c.url.endsWith('/editMessageText')).pop();
    expect((edit?.body as { text: string }).text).toContain('Спробуйте переслати файл пізніше');
  });

  it('reports an unreadable file without retrying', async () => {
    const calls = mockFetch({
      ...telegramRoutes(),
      '/api/health': () => Response.json({ status: 'ok' }),
      '/api/auth/login': () => Response.json({ token: 'JWT', role: 'service' }),
      '/api/service/imports': () => Response.json({ error: 'cannot parse file: zip: not a valid zip file' }, { status: 422 }),
    });
    const env = makeEnv();
    await processJob(job(), env, { backend: fast(env) });
    expect(env.sent).toHaveLength(0);
    const edit = calls.filter((c) => c.url.endsWith('/editMessageText')).pop();
    expect((edit?.body as { text: string }).text).toContain('не схожий на звіт дислокації');
  });

  it('refuses to use a non-service account', async () => {
    const calls = mockFetch({
      ...telegramRoutes(),
      '/api/health': () => Response.json({ status: 'ok' }),
      '/api/auth/login': () => Response.json({ token: 'JWT', role: 'admin' }),
    });
    const env = makeEnv();
    await processJob(job(), env, { backend: fast(env) });
    expect(calls.some((c) => c.url.includes('/service/imports'))).toBe(false);
    const edit = calls.filter((c) => c.url.endsWith('/editMessageText')).pop();
    expect((edit?.body as { text: string }).text).toContain('помилка налаштування бота');
  });

  it('attaches a report file when the message is too long', async () => {
    const errors = Array.from({ length: 400 }, (_, i) => ({ line: i + 3, reason: 'bad value here' }));
    const calls = mockFetch({
      ...telegramRoutes(),
      '/api/health': () => Response.json({ status: 'ok' }),
      '/api/auth/login': () => Response.json({ token: 'JWT', role: 'service' }),
      '/api/service/imports': () => Response.json({ ...result, errors }, { status: 201 }),
    });
    const env = makeEnv();
    await processJob(job(), env, { backend: fast(env) });
    expect(calls.some((c) => c.url.endsWith('/sendDocument'))).toBe(true);
  });
});

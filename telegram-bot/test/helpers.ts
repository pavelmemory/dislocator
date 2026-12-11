import { vi } from 'vitest';
import type { Env, ImportJob } from '../src/types';

export function makeEnv(overrides: Partial<Env> = {}): Env & { sent: { job: ImportJob; delay?: number }[] } {
  const sent: { job: ImportJob; delay?: number }[] = [];
  const queue = {
    send: vi.fn(async (job: ImportJob, opts?: { delaySeconds?: number }) => {
      sent.push({ job: structuredClone(job), delay: opts?.delaySeconds });
    }),
  } as unknown as Queue<ImportJob>;
  return {
    TELEGRAM_BOT_TOKEN: '123:TEST',
    TELEGRAM_WEBHOOK_SECRET: 'hook-secret',
    SERVICE_PASSWORD: 'p'.repeat(40),
    API_BASE_URL: 'https://api.example.test/api/',
    SERVICE_LOGIN: 'telegram-bot',
    ALLOWED_USER_IDS: '111, 222',
    ALLOWED_CHAT_IDS: '-1001234',
    IMPORT_QUEUE: queue,
    sent,
    ...overrides,
  };
}

/** Records Telegram calls and routes fetch() by URL. */
export function mockFetch(routes: Record<string, (req: Request) => Response | Promise<Response>>) {
  const calls: { url: string; body: unknown }[] = [];
  const fn = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const req = new Request(input, init);
    let body: unknown = undefined;
    const ct = req.headers.get('content-type') ?? '';
    if (ct.includes('application/json')) body = await req.clone().json();
    calls.push({ url: req.url, body });
    for (const [pattern, handler] of Object.entries(routes)) {
      if (req.url.includes(pattern)) return handler(req);
    }
    return new Response('no route ' + req.url, { status: 599 });
  });
  vi.stubGlobal('fetch', fn);
  return calls;
}

export const tgOk = (result: unknown) => Response.json({ ok: true, result });

// Client for the Dislocator backend API (service account).
import type { Env, ImportResult } from './types';

/** Backend failure. `permanent` = retrying the same request will not help. */
export class BackendError extends Error {
  constructor(
    message: string,
    readonly status: number,
    readonly permanent: boolean,
  ) {
    super(message);
  }
}

export interface BackendOptions {
  /** Total time to wait for a sleeping (free tier) backend to wake up. */
  wakeTimeoutMs?: number;
  /** Delay between health probes. */
  wakeIntervalMs?: number;
  /** Timeout for one HTTP request. */
  requestTimeoutMs?: number;
  sleep?: (ms: number) => Promise<void>;
}

const defaultSleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));

export class Backend {
  private readonly base: string;
  private readonly wakeTimeoutMs: number;
  private readonly wakeIntervalMs: number;
  private readonly requestTimeoutMs: number;
  private readonly sleep: (ms: number) => Promise<void>;

  constructor(
    private readonly env: Env,
    opts: BackendOptions = {},
  ) {
    this.base = env.API_BASE_URL.replace(/\/+$/, '');
    this.wakeTimeoutMs = opts.wakeTimeoutMs ?? 150_000;
    this.wakeIntervalMs = opts.wakeIntervalMs ?? 5_000;
    this.requestTimeoutMs = opts.requestTimeoutMs ?? 90_000;
    this.sleep = opts.sleep ?? defaultSleep;
  }

  private async fetch(path: string, init: RequestInit = {}): Promise<Response> {
    try {
      return await fetch(this.base + path, {
        ...init,
        signal: AbortSignal.timeout(this.requestTimeoutMs),
      });
    } catch (e) {
      throw new BackendError(`backend unreachable: ${(e as Error).message}`, 0, false);
    }
  }

  /** Poll /health until the backend answers (Render free instances sleep when idle). */
  async wakeUp(): Promise<void> {
    const deadline = Date.now() + this.wakeTimeoutMs;
    for (;;) {
      try {
        const res = await this.fetch('/health');
        if (res.ok) return;
      } catch {
        // keep polling
      }
      if (Date.now() >= deadline) {
        throw new BackendError('backend did not wake up in time', 503, false);
      }
      await this.sleep(this.wakeIntervalMs);
    }
  }

  /** Log in as the service account and return a short-lived JWT. */
  async login(): Promise<string> {
    const res = await this.fetch('/auth/login', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ login: this.env.SERVICE_LOGIN, password: this.env.SERVICE_PASSWORD }),
    });
    if (!res.ok) throw await toError(res, 'service login failed');
    const data = (await res.json()) as { token?: string; role?: string };
    if (!data.token) throw new BackendError('service login returned no token', 500, false);
    if (data.role !== 'service') {
      // Refuse to act with a human account; it would have far wider rights.
      throw new BackendError(`SERVICE_LOGIN has role "${data.role}", expected "service"`, 403, true);
    }
    return data.token;
  }

  /** Upload a workbook. idempotencyKey makes retries return the first result. */
  async importFile(
    token: string,
    fileName: string,
    content: ArrayBuffer,
    idempotencyKey: string,
  ): Promise<ImportResult> {
    const form = new FormData();
    form.append(
      'file',
      new Blob([content], {
        type: 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet',
      }),
      fileName,
    );
    const res = await this.fetch('/service/imports?source=telegram', {
      method: 'POST',
      headers: { Authorization: `Bearer ${token}`, 'Idempotency-Key': idempotencyKey },
      body: form,
    });
    if (res.status !== 200 && res.status !== 201) throw await toError(res, 'import failed');
    return (await res.json()) as ImportResult;
  }
}

async function toError(res: Response, prefix: string): Promise<BackendError> {
  let detail = '';
  try {
    const body = (await res.json()) as { error?: string };
    detail = body.error ?? '';
  } catch {
    // non-JSON body
  }
  // 408/409/429 and 5xx are worth retrying; other 4xx are not.
  const transient = res.status >= 500 || [408, 409, 429].includes(res.status);
  return new BackendError(
    detail ? `${prefix}: ${detail}` : `${prefix}: HTTP ${res.status}`,
    res.status,
    !transient,
  );
}

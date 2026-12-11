// Minimal Telegram Bot API client. Never logs the token (it is part of the URL).

const API = 'https://api.telegram.org';

/** Telegram's limit for files a bot may download. */
export const MAX_DOWNLOAD_BYTES = 20 * 1024 * 1024;
/** Telegram's limit for a message text. */
export const MAX_MESSAGE_CHARS = 4096;

export class TelegramError extends Error {
  constructor(
    readonly method: string,
    readonly status: number,
    readonly description: string,
  ) {
    super(`telegram ${method} failed: ${status} ${description}`);
  }
  /** 4xx other than 429 will not succeed on retry. */
  get permanent(): boolean {
    return this.status >= 400 && this.status < 500 && this.status !== 429;
  }
}

export class Telegram {
  constructor(private readonly token: string) {}

  private async call<T>(method: string, body: BodyInit, json: boolean): Promise<T> {
    const res = await fetch(`${API}/bot${this.token}/${method}`, {
      method: 'POST',
      headers: json ? { 'Content-Type': 'application/json' } : undefined,
      body,
    });
    const data = (await res.json().catch(() => ({}))) as {
      ok?: boolean;
      result?: T;
      description?: string;
    };
    if (!res.ok || !data.ok) {
      throw new TelegramError(method, res.status, data.description ?? 'unknown error');
    }
    return data.result as T;
  }

  private callJson<T>(method: string, params: Record<string, unknown>): Promise<T> {
    return this.call<T>(method, JSON.stringify(params), true);
  }

  async sendMessage(chatId: number, text: string, replyTo?: number): Promise<number> {
    const msg = await this.callJson<{ message_id: number }>('sendMessage', {
      chat_id: chatId,
      text,
      link_preview_options: { is_disabled: true },
      ...(replyTo
        ? { reply_parameters: { message_id: replyTo, allow_sending_without_reply: true } }
        : {}),
    });
    return msg.message_id;
  }

  async editMessageText(chatId: number, messageId: number, text: string): Promise<void> {
    try {
      await this.callJson('editMessageText', {
        chat_id: chatId,
        message_id: messageId,
        text,
        link_preview_options: { is_disabled: true },
      });
    } catch (e) {
      // Editing to identical text is reported as an error; it is harmless.
      if (e instanceof TelegramError && e.description.includes('message is not modified')) return;
      throw e;
    }
  }

  /** Edit the progress message when we have one, otherwise reply to the original message. */
  async replyOrEdit(chatId: number, replyTo: number, progressId: number | undefined, text: string) {
    if (progressId !== undefined) {
      try {
        await this.editMessageText(chatId, progressId, text);
        return;
      } catch (e) {
        if (!(e instanceof TelegramError) || !e.permanent) throw e;
        // Progress message was deleted: fall through to a fresh reply.
      }
    }
    await this.sendMessage(chatId, text, replyTo);
  }

  async sendDocument(
    chatId: number,
    fileName: string,
    content: string,
    replyTo?: number,
  ): Promise<void> {
    const form = new FormData();
    form.append('chat_id', String(chatId));
    form.append('document', new Blob([content], { type: 'text/plain;charset=utf-8' }), fileName);
    if (replyTo) {
      form.append(
        'reply_parameters',
        JSON.stringify({ message_id: replyTo, allow_sending_without_reply: true }),
      );
    }
    await this.call('sendDocument', form, false);
  }

  /** Download a file the bot received (max 20 MB). */
  async downloadFile(fileId: string): Promise<ArrayBuffer> {
    const file = await this.callJson<{ file_path?: string; file_size?: number }>('getFile', {
      file_id: fileId,
    });
    if (!file.file_path) throw new TelegramError('getFile', 400, 'file is not downloadable');
    const res = await fetch(`${API}/file/bot${this.token}/${file.file_path}`);
    if (!res.ok) throw new TelegramError('downloadFile', res.status, res.statusText);
    return res.arrayBuffer();
  }
}

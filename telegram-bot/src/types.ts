// Shared types for the Telegram import bot.

export interface Env {
  // Secrets (wrangler secret put …)
  TELEGRAM_BOT_TOKEN: string;
  TELEGRAM_WEBHOOK_SECRET: string;
  SERVICE_PASSWORD: string;
  // Vars (wrangler.toml)
  API_BASE_URL: string;
  SERVICE_LOGIN: string;
  ALLOWED_USER_IDS: string;
  ALLOWED_CHAT_IDS: string;
  // Bindings
  IMPORT_QUEUE: Queue<ImportJob>;
}

/** One forwarded file waiting to be imported. */
export interface ImportJob {
  chatId: number;
  messageId: number;
  fileId: string;
  fileName: string;
  /** Our own attempt counter (1-based); we re-enqueue with a delay on transient failures. */
  attempt: number;
  /** "⏳ importing…" message to edit with the result, once sent. */
  progressMessageId?: number;
}

// --- Telegram Bot API (only the fields we use) ---

export interface TgUser {
  id: number;
  is_bot?: boolean;
}

export interface TgChat {
  id: number;
  type: 'private' | 'group' | 'supergroup' | 'channel';
  title?: string;
}

export interface TgDocument {
  file_id: string;
  file_unique_id: string;
  file_name?: string;
  mime_type?: string;
  file_size?: number;
}

export interface TgMessage {
  message_id: number;
  chat: TgChat;
  from?: TgUser;
  text?: string;
  document?: TgDocument;
}

export interface TgUpdate {
  update_id: number;
  message?: TgMessage;
  channel_post?: TgMessage;
}

// --- Backend API ---

export interface RowError {
  line: number;
  code?: string;
  reason: string;
}

export interface CellIssue {
  line: number;
  column: string;
  label: string;
  type: string;
  value: string;
  reason: string;
}

export interface ImportResult {
  import_id: number;
  filename: string;
  row_count: number;
  inserted: number;
  updated: number;
  errors: RowError[];
  issues: CellIssue[];
  replayed: boolean;
}

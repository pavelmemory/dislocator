// Reply texts (Ukrainian, matching the web UI). Plain text: no parse_mode, so
// file names and cell values never need escaping.
import { MAX_MESSAGE_CHARS } from './telegram';
import type { CellIssue, ImportResult, RowError } from './types';

/** Human explanation for PostgreSQL SQLSTATE codes the backend may return. */
const SQLSTATE_UK: Record<string, string> = {
  '22001': 'текст задовгий для цього поля',
  '22003': 'число поза допустимим діапазоном',
  '22007': 'некоректний формат дати/часу',
  '22008': 'дата/час поза допустимим діапазоном',
  '22P02': 'некоректне значення',
  '23502': "відсутнє обов'язкове значення",
  '23505': 'порушення унікальності',
  '23514': 'значення не пройшло перевірку бази даних',
};

export function describeRowError(e: RowError): string {
  const uk = e.code ? SQLSTATE_UK[e.code] : undefined;
  return uk ? `Рядок ${e.line}: ${uk} (${e.reason})` : `Рядок ${e.line}: ${e.reason}`;
}

export function describeIssue(i: CellIssue): string {
  let what: string;
  switch (i.type) {
    case 'integer':
      what = `не ціле число або поза діапазоном «${i.value}»`;
      break;
    case 'date':
    case 'datetime':
      what = `не вдалося розпізнати дату «${i.value}»`;
      break;
    default:
      what = `некоректне значення «${i.value}»`;
  }
  return `Рядок ${i.line}, «${i.label}»: ${what}`;
}

export interface Reply {
  /** Message text, always <= 4096 characters. */
  text: string;
  /** Full report to attach as a file when the message had to be shortened. */
  attachment?: { fileName: string; content: string };
}

/** Build the result message for a finished import. */
export function formatResult(r: ImportResult, limit = MAX_MESSAGE_CHARS): Reply {
  const head: string[] = [];
  head.push(
    r.errors.length === 0 ? `✅ Імпорт «${r.filename}» завершено` : `⚠️ Імпорт «${r.filename}» завершено з помилками`,
  );
  if (r.replayed) head.push('(цей файл уже було імпортовано раніше — показано той самий результат)');
  head.push(`Рядків у файлі: ${r.row_count}`);
  head.push(
    `Нових: ${r.inserted} · Оновлено: ${r.updated} · Помилок: ${r.errors.length} · Попереджень: ${r.issues.length}`,
  );

  const sections: { title: string; lines: string[] }[] = [];
  if (r.errors.length > 0) {
    sections.push({
      title: `❌ Не додано рядків: ${r.errors.length}`,
      lines: r.errors.map(describeRowError),
    });
  }
  if (r.issues.length > 0) {
    sections.push({
      title: `⚠️ Збережено, але клітинку залишено порожньою: ${r.issues.length}`,
      lines: r.issues.map(describeIssue),
    });
  }

  const full = [head.join('\n'), ...sections.map((s) => [s.title, ...s.lines.map((l) => `• ${l}`)].join('\n'))].join(
    '\n\n',
  );
  if (full.length <= limit) return { text: full };

  // Too long: show as many items as fit, then point to the attached report.
  const footer = '\n\n📎 Повний список — у файлі нижче.';
  const budget = limit - footer.length;
  let text = head.join('\n');
  outer: for (const s of sections) {
    const title = `\n\n${s.title}`;
    if (text.length + title.length > budget) break;
    text += title;
    for (let i = 0; i < s.lines.length; i++) {
      const line = `\n• ${s.lines[i]}`;
      const more = `\n… ще ${s.lines.length - i}`;
      if (text.length + line.length + more.length > budget) {
        text += more;
        break outer;
      }
      text += line;
    }
  }
  text = (text + footer).slice(0, limit);

  const report = [
    `Імпорт «${r.filename}» (import #${r.import_id})`,
    head.slice(1).join('\n'),
    ...sections.map((s) => [s.title, ...s.lines].join('\n')),
  ].join('\n\n');
  const base = r.filename.replace(/\.[^.]+$/, '');
  return { text, attachment: { fileName: `${base}-report.txt`, content: report + '\n' } };
}

export const TEXT = {
  help:
    'Перешліть сюди файл дислокації .xlsx — я імпортую його в базу та повідомлю, ' +
    'скільки рядків додано, оновлено та які рядки не вдалося додати.',
  notXlsx: 'Підтримуються лише файли .xlsx.',
  tooBig: 'Файл більший за 20 МБ — Telegram не дозволяє ботам завантажувати такі файли. Завантажте його через веб-інтерфейс.',
  progress: (name: string) => `⏳ Імпортую «${name}»…`,
  waking: (name: string, attempt: number) =>
    `⏳ Імпортую «${name}»… (сервер прокидається, спроба ${attempt})`,
  failed: (name: string, reason: string) => `❌ Не вдалося імпортувати «${name}»: ${reason}`,
  gaveUp: (name: string) =>
    `❌ Не вдалося імпортувати «${name}»: сервер недоступний. Спробуйте переслати файл пізніше.`,
  parseFailed: 'файл не схожий на звіт дислокації (не вдалося прочитати аркуш)',
  noRows: 'у файлі не знайдено жодного рядка з даними',
  misconfigured: 'помилка налаштування бота (сервісний обліковий запис). Зверніться до адміністратора.',
};

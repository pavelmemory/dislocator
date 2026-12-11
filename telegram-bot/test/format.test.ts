import { describe, expect, it } from 'vitest';
import { formatResult } from '../src/format';
import type { ImportResult } from '../src/types';

const base: ImportResult = {
  import_id: 5,
  filename: 'disl.xlsx',
  row_count: 10,
  inserted: 7,
  updated: 2,
  errors: [{ line: 57, code: '22003', reason: 'value out of range' }],
  issues: [
    { line: 88, column: 'operation_date', label: 'дата операции', type: 'datetime', value: '32.13.2026', reason: 'x' },
  ],
  replayed: false,
};

describe('formatResult', () => {
  it('summarises counts, errors and warnings', () => {
    const { text, attachment } = formatResult(base);
    expect(text).toContain('Нових: 7 · Оновлено: 2 · Помилок: 1 · Попереджень: 1');
    expect(text).toContain('Рядок 57: число поза допустимим діапазоном (value out of range)');
    expect(text).toContain('Рядок 88, «дата операции»: не вдалося розпізнати дату «32.13.2026»');
    expect(attachment).toBeUndefined();
  });

  it('marks a clean import with ✅ and a replay', () => {
    const { text } = formatResult({ ...base, errors: [], issues: [], replayed: true });
    expect(text.startsWith('✅')).toBe(true);
    expect(text).toContain('уже було імпортовано');
  });

  it('truncates long reports and attaches the full list', () => {
    const errors = Array.from({ length: 500 }, (_, i) => ({ line: i + 3, reason: 'boom '.repeat(5) }));
    const { text, attachment } = formatResult({ ...base, errors });
    expect(text.length).toBeLessThanOrEqual(4096);
    expect(text).toMatch(/… ще \d+/);
    expect(text).toContain('Повний список');
    expect(attachment?.fileName).toBe('disl-report.txt');
    expect(attachment?.content.match(/^Рядок /gm)).toHaveLength(501);
  });
});

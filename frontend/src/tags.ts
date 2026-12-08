import type { TagMode } from './types';

// Two kinds of tag:
//   control tags  [[style: calm]]  [[speed: 1.1]]  <break time="300ms"/>   -> match has no group 1
//   sound tags    [chuckle]                                               -> group 1 is the tag name
export const TAG_RE = /\[\[[^[\]\n]{1,120}\]\]|<break\b[^<>\n]{0,60}>|\[([^[\]\n]{1,40})\]/gi;
const STYLE_TOKEN_RE = /^\[\[\s*style\s*:\s*(.+?)\s*\]\]$/i;
const STYLE_BEFORE_CARET_RE = /\[\[\s*style\s*:\s*([^[\]\n]*?)\s*\]\]\s*$/i;

/** Rewrite tags for one provider. Format options only touch sound tags; [[style]] and <break> pass through. */
export function applyTagMode(text: string, mode: TagMode): string {
  const soundTags = (fn: (name: string) => string) =>
    text.replace(TAG_RE, (m, name?: string) => (name === undefined ? m : fn(name)));
  switch (mode) {
    case 'lower': return soundTags(t => `[${t.toLowerCase()}]`);
    case 'paren': return soundTags(t => `(${t.toLowerCase()})`);
    case 'angle': return soundTags(t => `<${t.toLowerCase()}>`);
    case 'strip': return text.replace(TAG_RE, ' ').replace(/[ \t]{2,}/g, ' ').trim();
    default: return text;
  }
}

export type TextPart = { text: string; tag?: 'control' | 'sound' };

export function splitTags(text: string): TextPart[] {
  const parts: TextPart[] = [];
  let last = 0;
  for (const m of text.matchAll(TAG_RE)) {
    if (m.index! > last) parts.push({ text: text.slice(last, m.index) });
    parts.push({ text: m[0], tag: m[1] === undefined ? 'control' : 'sound' });
    last = m.index! + m[0].length;
  }
  if (last < text.length) parts.push({ text: text.slice(last) });
  return parts;
}

/** Short chip text: "[[style: calm]]" -> "calm", "[[speed: 1.1]]" -> "1.1×", '<break time="300ms"/>' -> "300 ms". */
export function chipLabel(token: string): string {
  const pause = token.match(/^<break\s+time="([\d.]+)(ms|s)"/i);
  if (pause) return `${pause[1]} ${pause[2]}`;
  const m = token.match(/^\[\[\s*(\w+)\s*:\s*(.+?)\s*\]\]$/);
  if (!m) return token;
  return m[1].toLowerCase() === 'speed' ? `${m[2]}×` : m[2];
}

export const tokenFor = (t: string) => (/^[[<]/.test(t) ? t : `[${t}]`);

/**
 * Insert a tag at the caret. A style clicked right after another style tag joins it:
 * [[style: worried]] + urgent -> [[style: worried, urgent]].
 */
export function insertToken(value: string, caret: number, token: string): { value: string; caret: number } {
  let before = value.slice(0, caret);
  const after = value.slice(caret);
  const style = token.match(STYLE_TOKEN_RE);
  const prev = style && before.match(STYLE_BEFORE_CARET_RE);
  if (style && prev) {
    const names = prev[1].split(',').map(s => s.trim()).filter(Boolean);
    if (!names.includes(style[1])) names.push(style[1]);
    before = before.slice(0, prev.index);
    token = `[[style: ${names.join(', ')}]]`;
  }
  const lead = before && !/\s$/.test(before) ? ' ' : '';
  const trail = /^\s/.test(after) ? '' : ' ';
  const head = before + lead + token + trail;
  return { value: head + after, caret: head.length };
}

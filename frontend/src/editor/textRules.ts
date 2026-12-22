import { textStyle } from "../canvas/CanvasSurface";

// The text rules the server enforces (US-008 S2, S3), checked before any
// request so invalid text is never sent. The server stays the authority.

export const textSizeLimits = { min: 12, max: 200 };
export const maxTextCharacters = 500;

export const emptyMessage = "Text cannot be empty or only spaces.";
export const contentMessage = "Text must be at most 500 characters.";
export const sizeMessage = "Size must be a whole number from 12 to 200.";

// The white space Go's strings.TrimSpace removes (unicode.IsSpace): unlike
// JavaScript's \s it includes U+0085 and excludes U+FEFF.
const onlySpace =
  /^[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]*$/u;

export type TextCheck =
  { ok: true; content: string; size: number } | { ok: false; errors: string[] };

// A whole size within the limits, or undefined for anything else (empty,
// fractional, non-numeric, or out of range).
function parseTextSize(text: string): number | undefined {
  const trimmed = text.trim();
  if (!/^\d+$/.test(trimmed)) return undefined;
  const value = Number(trimmed);
  return value >= textSizeLimits.min && value <= textSizeLimits.max
    ? value
    : undefined;
}

// Content is kept as typed, with its newlines and spaces; its length counts
// Unicode code points, as the server does.
export function validateText(content: string, sizeText: string): TextCheck {
  const errors: string[] = [];
  if (onlySpace.test(content)) {
    errors.push(emptyMessage);
  } else if (Array.from(content).length > maxTextCharacters) {
    errors.push(contentMessage);
  }
  const size = parseTextSize(sizeText);
  if (size === undefined) errors.push(sizeMessage);
  return errors.length === 0 && size !== undefined
    ? { ok: true, content, size }
    : { ok: false, errors };
}

// Rough Inter 700 proportions, used when the browser lays nothing out.
const averageAdvance = 0.6;
const lineHeight = 1.21;

// The box new text needs: measured from a hidden element in the fixed text
// style without wrapping, or estimated when nothing could be measured.
export function measureText(
  content: string,
  size: number,
): { width: number; height: number } {
  const probe = document.createElement("div");
  Object.assign(probe.style, textStyle(size), {
    whiteSpace: "pre",
    visibility: "hidden",
    pointerEvents: "none",
  });
  probe.textContent = content;
  document.body.append(probe);
  const { width, height } = probe.getBoundingClientRect();
  probe.remove();
  if (width > 0 && height > 0) {
    return { width: Math.ceil(width), height: Math.ceil(height) };
  }
  const lines = content.split("\n");
  const longest = Math.max(...lines.map((line) => Array.from(line).length));
  return {
    width: Math.max(1, Math.ceil(longest * size * averageAdvance)),
    height: Math.ceil(lines.length * size * lineHeight),
  };
}

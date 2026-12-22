import { afterEach, describe, expect, it, vi } from "vitest";

import {
  contentMessage,
  emptyMessage,
  measureText,
  sizeMessage,
  validateText,
} from "./textRules";

afterEach(() => {
  vi.restoreAllMocks();
});

describe("validateText", () => {
  it.each([
    ["12", 12],
    ["200", 200],
    [" 48 ", 48],
  ])("accepts size %s", (text, size) => {
    expect(validateText("Hello", text)).toEqual({
      ok: true,
      content: "Hello",
      size,
    });
  });

  it.each(["11", "201", "0", "-12", "12.5", "1e2", "", "abc", "48px"])(
    "rejects size %j",
    (text) => {
      expect(validateText("Hello", text)).toEqual({
        ok: false,
        errors: [sizeMessage],
      });
    },
  );

  it("accepts exactly 500 code points, counting astral characters once", () => {
    const content = "😀".repeat(500);
    expect(content.length).toBe(1000);
    expect(validateText(content, "48")).toEqual({
      ok: true,
      content,
      size: 48,
    });
    expect(validateText("a".repeat(500), "48").ok).toBe(true);
  });

  it.each([
    ["501 letters", "a".repeat(501)],
    ["501 emoji", "😀".repeat(501)],
  ])("rejects %s", (_, content) => {
    expect(validateText(content, "48")).toEqual({
      ok: false,
      errors: [contentMessage],
    });
  });

  it.each([
    ["empty", ""],
    ["spaces", "   "],
    ["newlines and tabs", "\n\t\r\n"],
    ["no-break and ideographic spaces", "\u00a0\u3000\u2028"],
  ])("rejects %s content", (_, content) => {
    expect(validateText(content, "48")).toEqual({
      ok: false,
      errors: [emptyMessage],
    });
  });

  // Go's strings.TrimSpace counts U+0085 as space and U+FEFF as text.
  it("follows the server's notion of white space", () => {
    expect(validateText("\u0085 ", "48")).toEqual({
      ok: false,
      errors: [emptyMessage],
    });
    expect(validateText("\ufeff", "48").ok).toBe(true);
  });

  it("keeps newlines and surrounding spaces of the content", () => {
    expect(validateText("  one\n\ntwo  ", "48")).toEqual({
      ok: true,
      content: "  one\n\ntwo  ",
      size: 48,
    });
  });

  it("reports both broken rules", () => {
    expect(validateText("", "300")).toEqual({
      ok: false,
      errors: [emptyMessage, sizeMessage],
    });
  });

  it("states the rules in English", () => {
    expect(emptyMessage).toBe("Text cannot be empty or only spaces.");
    expect(contentMessage).toBe("Text must be at most 500 characters.");
    expect(sizeMessage).toBe("Size must be a whole number from 12 to 200.");
  });
});

describe("measureText", () => {
  it("estimates a box when the browser measures nothing", () => {
    // jsdom lays nothing out, so every rectangle is empty.
    expect(measureText("abcd\nab", 50)).toEqual({ width: 120, height: 121 });
  });

  it("uses the measured box, rounded up", () => {
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue(
      new DOMRect(0, 0, 210.2, 58.1),
    );
    expect(measureText("Hello", 48)).toEqual({ width: 211, height: 59 });
    expect(document.body.childElementCount).toBe(0);
  });
});

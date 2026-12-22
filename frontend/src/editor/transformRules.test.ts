import { describe, expect, it } from "vitest";

import {
  heightFor,
  keepsAspect,
  normalizeRotation,
  validatePlacement,
  widthFor,
} from "./transformRules";

const wide = { width: 1920, height: 1080 };
const tall = { width: 1080, height: 1920 };

// US-009 S8 (D1): the editor derives a side with the server's rule, so a
// resize it sends always keeps the stored aspect.
describe("aspect", () => {
  it.each([
    [1920, 1080],
    [100, 56],
    [101, 57],
    [1, 1],
    [3840, 2160],
  ])("derives the height of width %d as %d", (width, height) => {
    expect(heightFor(wide, width)).toBe(height);
    expect(keepsAspect(wide, width, height)).toBe(true);
  });

  it.each([
    [540, 304],
    [1920, 1080],
    [1, 1],
  ])("derives the width of height %d as %d", (height, width) => {
    expect(widthFor(tall, height)).toBe(width);
    expect(keepsAspect(tall, width, height)).toBe(true);
  });

  it("measures every size against the aspect, so it never drifts", () => {
    expect(keepsAspect(wide, 17, 10)).toBe(true);
    expect(keepsAspect(wide, 1920, 1129)).toBe(false);
    expect(keepsAspect(wide, 100, 100)).toBe(false);
  });

  it("keeps any size without an aspect", () => {
    expect(keepsAspect(undefined, 7, 300)).toBe(true);
  });
});

describe("normalizeRotation", () => {
  it.each([
    [0, 0],
    [359.5, 359.5],
    [360, 0],
    [-90, 270],
    [725, 5],
    [-0, 0],
  ])("turns %d degrees into %d", (degrees, normalized) => {
    expect(normalizeRotation(degrees)).toBe(normalized);
  });
});

describe("validatePlacement", () => {
  const valid = {
    x: "-40",
    y: "70",
    width: "640",
    height: "360",
    rotation: "-90",
  };

  it("accepts whole positions and sizes and normalizes the rotation", () => {
    expect(validatePlacement(valid, undefined)).toEqual({
      ok: true,
      placement: { x: -40, y: 70, width: 640, height: 360, rotation: 270 },
    });
    expect(
      validatePlacement({ ...valid, width: "32768", x: "32768" }, undefined).ok,
    ).toBe(true);
  });

  it.each([
    [
      "a fractional x",
      { x: "1.5" },
      "X must be a whole number from -32768 to 32768.",
    ],
    ["an empty y", { y: "" }, "Y must be a whole number from -32768 to 32768."],
    [
      "x beyond the limit",
      { x: "32769" },
      "X must be a whole number from -32768 to 32768.",
    ],
    [
      "width 0",
      { width: "0" },
      "Width must be a whole number from 1 to 32768.",
    ],
    [
      "height beyond the limit",
      { height: "32769" },
      "Height must be a whole number from 1 to 32768.",
    ],
    [
      "a text rotation",
      { rotation: "a lot" },
      "Rotation must be a number of degrees.",
    ],
  ])("rejects %s", (_, change, message) => {
    expect(validatePlacement({ ...valid, ...change }, undefined)).toEqual({
      ok: false,
      errors: [message],
    });
  });

  it("rejects a size that breaks the aspect", () => {
    expect(
      validatePlacement({ ...valid, height: "361" }, { width: 16, height: 9 }),
    ).toEqual({
      ok: false,
      errors: ["Width and height must keep the object's proportions."],
    });
  });
});

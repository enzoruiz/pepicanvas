// The placement rules the server enforces on a transform (US-009), so the
// editor never sends a placement it would refuse.

// The canvas model bounds (canvas.MaxCoordinate, canvas.MaxObjectSize).
const maxCoordinate = 32768;
const maxSize = 32768;

export interface Aspect {
  width: number;
  height: number;
}

export interface Placement {
  x: number;
  y: number;
  width: number;
  height: number;
  rotation: number;
}

// value * num / den rounded half up, as the server's canvas.Fit rounds.
function scale(value: number, num: number, den: number): number {
  return Math.floor((2 * value * num + den) / (2 * den));
}

// The height that keeps aspect at width, at least 1.
export function heightFor(aspect: Aspect, width: number): number {
  return Math.max(scale(width, aspect.height, aspect.width), 1);
}

// The width that keeps aspect at height, at least 1.
export function widthFor(aspect: Aspect, height: number): number {
  return Math.max(scale(height, aspect.width, aspect.height), 1);
}

// Whether width x height keeps aspect: one side derives the other. Every
// size is measured against the stored aspect, so resizing never drifts.
export function keepsAspect(
  aspect: Aspect | undefined,
  width: number,
  height: number,
): boolean {
  if (aspect === undefined) return true;
  return (
    height === heightFor(aspect, width) || width === widthFor(aspect, height)
  );
}

// Degrees within [0, 360).
export function normalizeRotation(degrees: number): number {
  const turned = ((degrees % 360) + 360) % 360;
  return turned === 360 ? 0 : turned + 0;
}

export type PlacementCheck =
  { ok: true; placement: Placement } | { ok: false; errors: string[] };

function whole(text: string, min: number, max: number): number | undefined {
  const trimmed = text.trim();
  if (!/^-?\d+$/.test(trimmed)) return undefined;
  const value = Number(trimmed);
  return value >= min && value <= max ? value : undefined;
}

const positionMessage = (name: string) =>
  `${name} must be a whole number from -${String(maxCoordinate)} to ${String(maxCoordinate)}.`;
const sizeMessage = (name: string) =>
  `${name} must be a whole number from 1 to ${String(maxSize)}.`;

// validatePlacement reads the typed placement, or the fixed messages of
// every invalid field.
export function validatePlacement(
  input: {
    x: string;
    y: string;
    width: string;
    height: string;
    rotation: string;
  },
  aspect: Aspect | undefined,
): PlacementCheck {
  const x = whole(input.x, -maxCoordinate, maxCoordinate);
  const y = whole(input.y, -maxCoordinate, maxCoordinate);
  const width = whole(input.width, 1, maxSize);
  const height = whole(input.height, 1, maxSize);
  // Plain decimal degrees only: Number() would also read "0x10" or "1e2".
  const rotation = input.rotation.trim();
  const degrees = /^-?\d+(\.\d+)?$/.test(rotation) ? Number(rotation) : NaN;
  const errors = [
    ...(x === undefined ? [positionMessage("X")] : []),
    ...(y === undefined ? [positionMessage("Y")] : []),
    ...(width === undefined ? [sizeMessage("Width")] : []),
    ...(height === undefined ? [sizeMessage("Height")] : []),
    ...(Number.isFinite(degrees)
      ? []
      : ["Rotation must be a number of degrees."]),
  ];
  if (
    x === undefined ||
    y === undefined ||
    width === undefined ||
    height === undefined ||
    errors.length > 0
  ) {
    return { ok: false, errors };
  }
  if (!keepsAspect(aspect, width, height)) {
    return {
      ok: false,
      errors: ["Width and height must keep the object's proportions."],
    };
  }
  return {
    ok: true,
    placement: { x, y, width, height, rotation: normalizeRotation(degrees) },
  };
}

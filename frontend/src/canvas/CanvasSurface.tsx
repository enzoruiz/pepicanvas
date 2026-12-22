import "@fontsource/inter/700.css";

import { type CSSProperties, useState } from "react";

// The DOM canvas shared by the editor and the OBS overlay (US-007). It
// imports no editor or overlay code; its only stylesheet is the bundled
// Inter 700 face, so both entries serve the text font from their own build
// (US-008 S1). Objects keep their absolute position and size; those outside
// the area stay in the DOM and are clipped. An image object is an <img>, so
// a GIF animates natively (US-011); a video object is a muted, paused
// <video> showing its first frame (US-012), whose playback is never stored.
// An audio object is a control of the editor with no visual element here,
// so neither the editor's surface nor the OBS overlay draws it (US-014).
// Media URLs come from the host, which knows how its canvas serves media.

export interface CanvasObject {
  id: string;
  kind: string;
  content: string;
  x: number;
  y: number;
  width: number;
  height: number;
  rotation: number;
  z: number;
  // The font size in CSS pixels of a text object; other kinds have none.
  size?: number;
  // The width to height ratio an image or video object keeps through every
  // resize (US-009); other kinds have none.
  aspect?: { width: number; height: number };
}

interface CanvasSurfaceProps {
  width: number;
  height: number;
  objects: readonly CanvasObject[];
  // The URL of an image or video object's content, or undefined to leave it
  // empty.
  mediaSource?: (content: string) => string | undefined;
  // The editor selects an object by clicking it; the overlay passes none.
  onSelect?: (objectId: string) => void;
  selectedId?: string;
}

// The fixed text style (US-008 S1): Inter 700, white, transparent, left
// aligned, from the box's top-left corner, keeping newlines and spaces.
// Text longer than its box stays visible. The editor measures new text with
// the same style.
export function textStyle(size?: number): CSSProperties {
  return {
    position: "absolute",
    left: 0,
    top: 0,
    margin: 0,
    padding: 0,
    fontFamily: "Inter",
    fontWeight: 700,
    fontSize: size === undefined ? undefined : `${String(size)}px`,
    color: "#ffffff",
    background: "transparent",
    textAlign: "left",
    whiteSpace: "pre-wrap",
    overflow: "visible",
  };
}

// Hidden until it loaded completely, so a box never shows a partial or
// broken image; a failed image leaves the box empty.
function MediaImage({ src }: { src: string }) {
  const [loaded, setLoaded] = useState(false);
  return (
    <img
      src={src}
      alt=""
      draggable={false}
      decoding="async"
      onLoad={() => setLoaded(true)}
      onError={() => setLoaded(false)}
      style={{
        display: "block",
        width: "100%",
        height: "100%",
        objectFit: "contain",
        visibility: loaded ? "visible" : "hidden",
      }}
    />
  );
}

// Hidden until its first frame loaded; a failed video leaves the box empty.
// It never plays on its own, loops, or shows controls.
function MediaVideo({ src }: { src: string }) {
  const [loaded, setLoaded] = useState(false);
  return (
    <video
      src={src}
      muted
      playsInline
      preload="auto"
      onLoadedData={() => setLoaded(true)}
      onError={() => setLoaded(false)}
      style={{
        display: "block",
        width: "100%",
        height: "100%",
        objectFit: "contain",
        visibility: loaded ? "visible" : "hidden",
      }}
    />
  );
}

function ObjectContent({
  object,
  mediaSource,
}: {
  object: CanvasObject;
  mediaSource?: (content: string) => string | undefined;
}) {
  if (object.kind === "text") {
    return (
      <div data-text="" style={{ ...textStyle(object.size), width: "100%" }}>
        {object.content}
      </div>
    );
  }
  if (object.kind === "image") {
    const src = mediaSource?.(object.content);
    // A new URL is a new image, which starts hidden again.
    return src === undefined ? null : <MediaImage key={src} src={src} />;
  }
  if (object.kind === "video") {
    const src = mediaSource?.(object.content);
    // A new URL is a new video, which starts hidden again.
    return src === undefined ? null : <MediaVideo key={src} src={src} />;
  }
  return null;
}

export function CanvasSurface({
  width,
  height,
  objects,
  mediaSource,
  onSelect,
  selectedId,
}: CanvasSurfaceProps) {
  // A stable sort keeps the stored order among objects with the same z.
  const stacked = objects
    .filter((object) => object.kind !== "audio")
    .sort((a, b) => a.z - b.z);
  return (
    <div
      data-canvas-surface=""
      style={{ position: "relative", width, height, overflow: "hidden" }}
    >
      {stacked.map((object) => (
        <div
          key={object.id}
          data-kind={object.kind}
          onClick={onSelect && (() => onSelect(object.id))}
          style={{
            position: "absolute",
            left: object.x,
            top: object.y,
            width: object.width,
            height: object.height,
            transform: `rotate(${object.rotation}deg)`,
            zIndex: object.z,
            outline:
              selectedId === object.id ? "2px dashed #4f8cff" : undefined,
            cursor: onSelect ? "pointer" : undefined,
          }}
        >
          <ObjectContent object={object} mediaSource={mediaSource} />
        </div>
      ))}
    </div>
  );
}

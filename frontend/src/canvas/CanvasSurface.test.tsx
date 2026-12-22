import { cleanup, fireEvent, render } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { type CanvasObject, CanvasSurface } from "./CanvasSurface";

afterEach(() => {
  cleanup();
});

function object(change: Partial<CanvasObject>): CanvasObject {
  return {
    id: "obj",
    kind: "text",
    content: "",
    x: 0,
    y: 0,
    width: 100,
    height: 50,
    rotation: 0,
    z: 0,
    ...change,
  };
}

function surfaceOf(container: HTMLElement): HTMLElement {
  const surface = container.querySelector<HTMLElement>("[data-canvas-surface]");
  if (surface === null) throw new Error("no canvas surface");
  return surface;
}

function objectsOf(container: HTMLElement): HTMLElement[] {
  return Array.from(
    surfaceOf(container).querySelectorAll<HTMLElement>("[data-kind]"),
  );
}

describe("CanvasSurface", () => {
  it.each([
    [1920, 1080],
    [320, 180],
    [3840, 2160],
  ])("is exactly %i × %i CSS pixels and clips", (width, height) => {
    const { container } = render(
      <CanvasSurface width={width} height={height} objects={[]} />,
    );

    const surface = surfaceOf(container);
    expect(surface.style.width).toBe(`${width}px`);
    expect(surface.style.height).toBe(`${height}px`);
    expect(surface.style.overflow).toBe("hidden");
    expect(surface.style.position).toBe("relative");
    expect(objectsOf(container)).toHaveLength(0);
  });

  it("places each object with absolute inline styles", () => {
    const { container } = render(
      <CanvasSurface
        width={1920}
        height={1080}
        objects={[
          object({
            id: "secret-object-id",
            content: "Hello stream",
            x: 40,
            y: -15,
            width: 300,
            height: 60,
            rotation: 12.5,
            z: 4,
          }),
          object({
            id: "img",
            kind: "image",
            content: "asset-key",
            x: 5,
            y: 6,
            z: 1,
          }),
        ]}
      />,
    );

    // Sorted by z: the image (z 1) is drawn below the text (z 4).
    const [image, text] = objectsOf(container);
    expect(text).toHaveAttribute("data-kind", "text");
    expect(text).toHaveTextContent("Hello stream");
    expect(text.style.position).toBe("absolute");
    expect(text.style.left).toBe("40px");
    expect(text.style.top).toBe("-15px");
    expect(text.style.width).toBe("300px");
    expect(text.style.height).toBe("60px");
    expect(text.style.transform).toBe("rotate(12.5deg)");
    expect(text.style.zIndex).toBe("4");

    expect(image).toHaveAttribute("data-kind", "image");
    expect(image).toBeEmptyDOMElement();
    expect(image.style.left).toBe("5px");
    expect(image.style.top).toBe("6px");
    expect(image.style.zIndex).toBe("1");

    expect(container.innerHTML).not.toContain("secret-object-id");
    expect(container.innerHTML).not.toContain("asset-key");
  });

  it("keeps objects partly and fully outside the area in the DOM", () => {
    const { container } = render(
      <CanvasSurface
        width={320}
        height={180}
        objects={[
          object({ id: "in", content: "inside", x: 10, y: 10 }),
          object({ id: "part", content: "partial", x: 300, y: 170 }),
          object({ id: "out", content: "outside", x: 1000, y: 900 }),
        ]}
      />,
    );

    const placed = objectsOf(container);
    expect(placed.map((element) => element.textContent)).toEqual([
      "inside",
      "partial",
      "outside",
    ]);
    expect(placed[2].style.left).toBe("1000px");
    expect(placed[2].style.top).toBe("900px");
    expect(surfaceOf(container).style.overflow).toBe("hidden");
  });

  it("stacks objects by z", () => {
    const { container } = render(
      <CanvasSurface
        width={1920}
        height={1080}
        objects={[
          object({ id: "a", content: "top", z: 9 }),
          object({ id: "b", content: "bottom", z: -2 }),
          object({ id: "c", content: "middle", z: 3 }),
        ]}
      />,
    );

    const placed = objectsOf(container);
    expect(
      placed.map((element) => [element.textContent, element.style.zIndex]),
    ).toEqual([
      ["bottom", "-2"],
      ["middle", "3"],
      ["top", "9"],
    ]);
  });

  // S1: the fixed style, in the box's top-left corner, keeping newlines.
  it("renders text in the fixed style at its size", () => {
    const { container } = render(
      <CanvasSurface
        width={1920}
        height={1080}
        objects={[
          object({
            content: "First line\n  second line\n\nlast",
            size: 72,
            x: 40,
            y: 40,
            width: 300,
            height: 90,
          }),
        ]}
      />,
    );

    const [box] = objectsOf(container);
    const texts = box.querySelectorAll<HTMLElement>("[data-text]");
    expect(texts).toHaveLength(1);
    const text = texts[0];
    expect(text.textContent).toBe("First line\n  second line\n\nlast");
    expect(text.style.fontFamily).toBe("Inter");
    expect(text.style.fontWeight).toBe("700");
    expect(text.style.fontSize).toBe("72px");
    expect(text.style.color).toBe("rgb(255, 255, 255)");
    expect(text.style.background).toBe("transparent");
    expect(text.style.textAlign).toBe("left");
    expect(text.style.whiteSpace).toBe("pre-wrap");
    expect(text.style.overflow).toBe("visible");
    expect(text.style.position).toBe("absolute");
    expect(text.style.left).toBe("0px");
    expect(text.style.top).toBe("0px");
    expect(text.style.margin).toBe("0px");
    expect(text.style.padding).toBe("0px");
    expect(box.style.overflow).toBe("");
  });

  it("selects an object on click and outlines only the selected one", () => {
    const onSelect = vi.fn();
    const { container } = render(
      <CanvasSurface
        width={1920}
        height={1080}
        selectedId="b"
        onSelect={onSelect}
        objects={[
          object({ id: "a", content: "one", size: 20 }),
          object({ id: "b", content: "two", size: 20, z: 1 }),
        ]}
      />,
    );

    const [first, second] = objectsOf(container);
    expect(first.style.outline).toBe("");
    expect(second.style.outline).not.toBe("");
    fireEvent.click(first);
    expect(onSelect).toHaveBeenCalledWith("a");
    expect(container.innerHTML).not.toContain('"a"');
  });

  it("renders an image object as an image filling its box", () => {
    const mediaSource = vi.fn((content: string) => `/media/${content}`);
    const { container } = render(
      <CanvasSurface
        width={1920}
        height={1080}
        mediaSource={mediaSource}
        objects={[
          object({
            id: "img",
            kind: "image",
            content: "reference-1",
            x: 10,
            y: 20,
            width: 400,
            height: 300,
            z: 2,
          }),
        ]}
      />,
    );

    const [box] = objectsOf(container);
    expect(box).toHaveAttribute("data-kind", "image");
    expect(box.style.left).toBe("10px");
    expect(box.style.width).toBe("400px");
    expect(box.style.height).toBe("300px");
    const images = box.querySelectorAll("img");
    expect(images).toHaveLength(1);
    const image = images[0];
    expect(image).toHaveAttribute("src", "/media/reference-1");
    expect(image).toHaveAttribute("alt", "");
    expect(image).toHaveAttribute("draggable", "false");
    expect(image).toHaveAttribute("decoding", "async");
    expect(image.style.width).toBe("100%");
    expect(image.style.height).toBe("100%");
    expect(image.style.objectFit).toBe("contain");
    expect(image.style.display).toBe("block");
    expect(mediaSource).toHaveBeenCalledWith("reference-1");
  });

  it("shows an image only once it loaded completely", () => {
    const { container } = render(
      <CanvasSurface
        width={1920}
        height={1080}
        mediaSource={(content) => `/media/${content}`}
        objects={[object({ kind: "image", content: "reference-1" })]}
      />,
    );

    const image = container.querySelector("img");
    if (image === null) throw new Error("no image");
    expect(image.style.visibility).toBe("hidden");
    fireEvent.load(image);
    expect(image.style.visibility).toBe("visible");
  });

  it("keeps a failed image hidden", () => {
    const { container } = render(
      <CanvasSurface
        width={1920}
        height={1080}
        mediaSource={(content) => `/media/${content}`}
        objects={[object({ kind: "image", content: "reference-1" })]}
      />,
    );

    const image = container.querySelector("img");
    if (image === null) throw new Error("no image");
    fireEvent.error(image);
    expect(image.style.visibility).toBe("hidden");
  });

  it.each([
    ["without a resolver", undefined],
    ["when the resolver has no URL", () => undefined],
  ])("leaves an image box empty %s", (_, mediaSource) => {
    const { container } = render(
      <CanvasSurface
        width={1920}
        height={1080}
        mediaSource={mediaSource}
        objects={[object({ kind: "image", content: "reference-1" })]}
      />,
    );

    const [box] = objectsOf(container);
    expect(box).toBeEmptyDOMElement();
    expect(container.innerHTML).not.toContain("reference-1");
  });

  it("renders a video object as a muted, paused video filling its box", () => {
    const mediaSource = vi.fn((content: string) => `/media/${content}`);
    const { container } = render(
      <CanvasSurface
        width={1920}
        height={1080}
        mediaSource={mediaSource}
        objects={[
          object({
            id: "vid",
            kind: "video",
            content: "reference-3",
            x: 10,
            y: 20,
            width: 640,
            height: 360,
            z: 1,
          }),
        ]}
      />,
    );

    const [box] = objectsOf(container);
    expect(box).toHaveAttribute("data-kind", "video");
    expect(box.style.width).toBe("640px");
    expect(box.style.height).toBe("360px");
    const videos = box.querySelectorAll("video");
    expect(videos).toHaveLength(1);
    const video = videos[0];
    expect(video).toHaveAttribute("src", "/media/reference-3");
    expect(video.muted).toBe(true);
    expect(video).toHaveAttribute("playsinline");
    expect(video).toHaveAttribute("preload", "auto");
    expect(video).not.toHaveAttribute("controls");
    expect(video).not.toHaveAttribute("autoplay");
    expect(video).not.toHaveAttribute("loop");
    expect(video.style.width).toBe("100%");
    expect(video.style.height).toBe("100%");
    expect(video.style.objectFit).toBe("contain");
    expect(video.style.display).toBe("block");
    expect(box.querySelector("img")).toBeNull();
    expect(mediaSource).toHaveBeenCalledWith("reference-3");
  });

  it("shows a video only once its first frame loaded", () => {
    const { container } = render(
      <CanvasSurface
        width={1920}
        height={1080}
        mediaSource={(content) => `/media/${content}`}
        objects={[object({ kind: "video", content: "reference-3" })]}
      />,
    );

    const video = container.querySelector("video");
    if (video === null) throw new Error("no video");
    expect(video.style.visibility).toBe("hidden");
    fireEvent.loadedData(video);
    expect(video.style.visibility).toBe("visible");
  });

  it("keeps a failed video hidden", () => {
    const { container } = render(
      <CanvasSurface
        width={1920}
        height={1080}
        mediaSource={(content) => `/media/${content}`}
        objects={[object({ kind: "video", content: "reference-3" })]}
      />,
    );

    const video = container.querySelector("video");
    if (video === null) throw new Error("no video");
    fireEvent.error(video);
    expect(video.style.visibility).toBe("hidden");
  });

  it("starts a video hidden again when its URL changes", () => {
    const objects = [object({ kind: "video", content: "reference-3" })];
    const { container, rerender } = render(
      <CanvasSurface
        width={1920}
        height={1080}
        mediaSource={(content) => `/media/${content}`}
        objects={objects}
      />,
    );
    const first = container.querySelector("video");
    if (first === null) throw new Error("no video");
    fireEvent.loadedData(first);

    rerender(
      <CanvasSurface
        width={1920}
        height={1080}
        mediaSource={(content) => `/other/${content}`}
        objects={objects}
      />,
    );

    const second = container.querySelector("video");
    if (second === null) throw new Error("no video");
    expect(second).not.toBe(first);
    expect(second).toHaveAttribute("src", "/other/reference-3");
    expect(second.style.visibility).toBe("hidden");
  });

  it.each([
    ["without a resolver", undefined],
    ["when the resolver has no URL", () => undefined],
  ])("leaves a video box empty %s", (_, mediaSource) => {
    const { container } = render(
      <CanvasSurface
        width={1920}
        height={1080}
        mediaSource={mediaSource}
        objects={[object({ kind: "video", content: "reference-3" })]}
      />,
    );

    const [box] = objectsOf(container);
    expect(box).toBeEmptyDOMElement();
    expect(container.innerHTML).not.toContain("reference-3");
  });

  // US-014 S8: an audio control has no visual element on the surface the
  // editor and the OBS overlay share.
  it("draws no element for an audio object", () => {
    const mediaSource = vi.fn(() => "/media/x");
    const { container } = render(
      <CanvasSurface
        width={1920}
        height={1080}
        mediaSource={mediaSource}
        onSelect={vi.fn()}
        objects={[
          object({ id: "a", kind: "audio", content: "reference-2", z: 2 }),
          object({ id: "t", content: "Hello", z: 1 }),
          object({
            id: "b",
            kind: "audio",
            content: "reference-3",
            width: 1,
            height: 1,
            z: 3,
          }),
        ]}
      />,
    );

    const boxes = objectsOf(container);
    expect(boxes).toHaveLength(1);
    expect(boxes[0]).toHaveTextContent("Hello");
    expect(surfaceOf(container).children).toHaveLength(1);
    expect(container.querySelector("audio")).toBeNull();
    expect(container.querySelector("[data-kind=audio]")).toBeNull();
    expect(container.innerHTML).not.toContain("reference-2");
    expect(mediaSource).not.toHaveBeenCalled();
  });

  it("asks the resolver only for image and video objects", () => {
    const mediaSource = vi.fn(() => "/media/x");
    const { container } = render(
      <CanvasSurface
        width={1920}
        height={1080}
        mediaSource={mediaSource}
        objects={[
          object({ id: "t", content: "Hello" }),
          object({ id: "u", kind: "audio", content: "reference-2" }),
        ]}
      />,
    );

    expect(mediaSource).not.toHaveBeenCalled();
    expect(container.querySelector("img")).toBeNull();
    expect(container.querySelector("video")).toBeNull();
    expect(objectsOf(container)[0]).toHaveTextContent("Hello");
  });
});

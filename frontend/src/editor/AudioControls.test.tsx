import {
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { CanvasObject } from "../canvas/CanvasSurface";
import { AudioControls } from "./AudioControls";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function audio(id: string, content: string, z: number): CanvasObject {
  return {
    id,
    kind: "audio",
    content,
    x: 0,
    y: 0,
    width: 1,
    height: 1,
    rotation: 0,
    z,
  };
}

const text: CanvasObject = {
  id: "t",
  kind: "text",
  content: "Hello",
  x: 0,
  y: 0,
  width: 100,
  height: 50,
  rotation: 0,
  z: 1,
  size: 48,
};

describe("AudioControls", () => {
  // US-014 S8: each audio object is a reusable control in the editor.
  it("lists one control per audio object, in z order", () => {
    render(
      <AudioControls
        objects={[
          audio("b", "reference-b", 5),
          text,
          audio("a", "reference-a", 2),
        ]}
        mediaSource={(content) => `/media/${content}`}
      />,
    );

    const list = screen.getByRole("list", { name: "Audio" });
    const items = within(list).getAllByRole("listitem");
    expect(items).toHaveLength(2);
    expect(items[0]).toHaveTextContent("Audio 1");
    expect(items[1]).toHaveTextContent("Audio 2");
    const players = Array.from(list.querySelectorAll("audio"));
    expect(players.map((player) => player.getAttribute("src"))).toEqual([
      "/media/reference-a",
      "/media/reference-b",
    ]);
    expect(list).not.toHaveTextContent("Hello");
  });

  // US-014 S9: a control never starts sound on its own, and loads nothing
  // until it is played.
  it("never plays or preloads on its own", () => {
    const play = vi.spyOn(HTMLMediaElement.prototype, "play");
    const { unmount } = render(
      <AudioControls
        objects={[audio("a", "reference-a", 1)]}
        mediaSource={(content) => `/media/${content}`}
      />,
    );
    unmount();
    // A reload renders the same confirmed objects again.
    render(
      <AudioControls
        objects={[audio("a", "reference-a", 1)]}
        mediaSource={(content) => `/media/${content}`}
      />,
    );

    const player = document.querySelector("audio");
    expect(player).not.toBeNull();
    expect(player).toHaveAttribute("controls");
    expect(player).toHaveAttribute("preload", "none");
    expect(player).not.toHaveAttribute("autoplay");
    expect(player).not.toHaveAttribute("loop");
    expect(player?.paused).toBe(true);
    expect(play).not.toHaveBeenCalled();
  });

  it("shows nothing without audio objects", () => {
    const { container } = render(
      <AudioControls objects={[text]} mediaSource={() => "/media/x"} />,
    );

    expect(container).toBeEmptyDOMElement();
  });

  it("keeps a control without a player when its content has no URL", () => {
    render(
      <AudioControls
        objects={[audio("a", "reference-a", 1)]}
        mediaSource={() => undefined}
      />,
    );

    expect(screen.getByRole("listitem")).toHaveTextContent("Audio 1");
    expect(document.querySelector("audio")).toBeNull();
  });

  // US-014 L16: with a delete action, each listed audio offers its delete;
  // without one (a read-only view), none does.
  it("offers the delete of each audio only when given the action", () => {
    const onDelete = vi.fn();
    const { rerender } = render(
      <AudioControls
        objects={[audio("b", "reference-b", 5), audio("a", "reference-a", 2)]}
        mediaSource={(content) => `/media/${content}`}
      />,
    );
    expect(screen.queryAllByRole("button")).toHaveLength(0);

    rerender(
      <AudioControls
        objects={[audio("b", "reference-b", 5), audio("a", "reference-a", 2)]}
        mediaSource={(content) => `/media/${content}`}
        onDelete={onDelete}
      />,
    );
    const items = within(
      screen.getByRole("list", { name: "Audio" }),
    ).getAllByRole("listitem");
    fireEvent.click(
      within(items[1]).getByRole("button", { name: "Delete Audio 2" }),
    );
    expect(onDelete).toHaveBeenCalledExactlyOnceWith("b");

    rerender(
      <AudioControls
        objects={[audio("a", "reference-a", 2)]}
        mediaSource={(content) => `/media/${content}`}
        onDelete={onDelete}
        deleteDisabled
      />,
    );
    expect(
      screen.getByRole("button", { name: "Delete Audio 1" }),
    ).toBeDisabled();
  });
});

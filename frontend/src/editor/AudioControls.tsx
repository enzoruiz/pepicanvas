import { useId } from "react";

import type { CanvasObject } from "../canvas/CanvasSurface";

interface AudioControlsProps {
  objects: readonly CanvasObject[];
  // The URL of an audio object's content, or undefined to leave its control
  // without a player.
  mediaSource: (content: string) => string | undefined;
  // Starts the delete of an audio object (US-010's DeletePanel flow), or
  // undefined for a view that may not delete.
  onDelete?: (objectId: string) => void;
  // Disables every delete while one is under way.
  deleteDisabled?: boolean;
}

// The reusable audio controls of a canvas (US-014): one entry per audio
// object, in z order, named by its position because the canvas keeps no
// file name. The surface draws no audio, so the OBS overlay shows none. A
// native player lets the editor hear it on demand; it never plays on its
// own and loads nothing until played, so a reload or a reconnection starts
// no sound. Its playback is never stored. An audio object is never drawn,
// so it is never selected on the surface: its delete is offered here.
export function AudioControls({
  objects,
  mediaSource,
  onDelete,
  deleteDisabled = false,
}: AudioControlsProps) {
  // One editor shows the controls of several canvases.
  const heading = useId();
  // A stable sort keeps the stored order among objects with the same z.
  const audio = objects
    .filter((object) => object.kind === "audio")
    .sort((a, b) => a.z - b.z);
  if (audio.length === 0) return null;
  return (
    <section aria-labelledby={heading}>
      <h3 id={heading}>Audio</h3>
      <ul aria-labelledby={heading}>
        {audio.map((object, index) => {
          const src = mediaSource(object.content);
          const label = `Audio ${String(index + 1)}`;
          return (
            <li key={object.id}>
              <span>{label}</span>
              {src !== undefined && (
                <audio aria-label={label} src={src} controls preload="none" />
              )}
              {onDelete && (
                <button
                  type="button"
                  disabled={deleteDisabled}
                  onClick={() => onDelete(object.id)}
                >
                  Delete {label}
                </button>
              )}
            </li>
          );
        })}
      </ul>
    </section>
  );
}

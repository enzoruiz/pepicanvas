import { type FormEvent, useEffect, useRef, useState } from "react";

import {
  type ApiError,
  getOwnCanvas,
  mediaContentUrl,
  type OwnCanvas,
  type Session,
  setDimensions,
} from "../auth/api";
import { CanvasSurface } from "../canvas/CanvasSurface";
import { LockOwners } from "../locks/LockOwners";
import { AudioControls } from "./AudioControls";
import { DeletePanel } from "./DeletePanel";
import { TextPanel } from "./TextPanel";
import { TransformPanel } from "./TransformPanel";

// Safe, fixed messages: the panel shows only the signed-in account's canvas.
const inactiveMessage =
  "Your account is not active yet. Ask an operator to activate it.";
const deactivatedMessage =
  "Your subscription is inactive. Your canvas and files are kept; ask an operator to reactivate it.";
const unavailableMessage =
  "Your canvas is unavailable. Reload the page to try again.";

// The inclusive limits enforced by the server (US-007).
const widthLimits = { min: 320, max: 3840 };
const heightLimits = { min: 180, max: 2160 };
const widthMessage = "Width must be a whole number from 320 to 3840.";
const heightMessage = "Height must be a whole number from 180 to 2160.";

const saveFailedMessage = "The size could not be saved. Try again.";
const saveMessages: Partial<Record<ApiError, string>> = {
  bad_request: "That size is not allowed.",
  forbidden: "Only the canvas owner can change its size.",
  conflict: "That change was already used. Try again.",
};

type State =
  | { kind: "loading" }
  | { kind: "ready"; canvas: OwnCanvas }
  | { kind: "inactive" }
  | { kind: "deactivated" }
  | { kind: "unavailable" };

interface PendingResize {
  width: number;
  height: number;
  operationId: string;
}

interface CanvasPanelProps {
  session: Session;
  newOperationId?: () => string;
  // Called once the own canvas loaded, which means an active owner.
  onLoaded?: (canvas: OwnCanvas) => void;
  // A moderator who owns no canvas sees its moderated canvases instead of
  // the owner's not-active notice.
  hideWhenNotOwner?: boolean;
  // A new value loads the canvas again, for example after an upload.
  refreshKey?: number;
}

// A whole number within the limits, or undefined for anything else
// (empty, fractional, non-numeric, or out of range).
function parseSize(
  text: string,
  limits: { min: number; max: number },
): number | undefined {
  const trimmed = text.trim();
  if (!/^\d+$/.test(trimmed)) return undefined;
  const value = Number(trimmed);
  return value >= limits.min && value <= limits.max ? value : undefined;
}

export function CanvasPanel({
  session,
  newOperationId = () => crypto.randomUUID(),
  onLoaded,
  hideWhenNotOwner = false,
  refreshKey = 0,
}: CanvasPanelProps) {
  const [state, setState] = useState<State>({ kind: "loading" });
  const [width, setWidth] = useState("");
  const [height, setHeight] = useState("");
  const [errors, setErrors] = useState<string[]>([]);
  const [notice, setNotice] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [selectedId, setSelectedId] = useState<string | undefined>();
  // Bumped after a confirmed text or transform mutation, so the canvas is
  // read again.
  const [reloads, setReloads] = useState(0);
  // A resize keeps its operation ID until it gets a definitive answer, so a
  // retry after a network failure is replayed instead of repeated.
  const pending = useRef<PendingResize | null>(null);

  useEffect(() => {
    let active = true;
    void getOwnCanvas().then((result) => {
      if (!active) return;
      if (result.ok) {
        setState({ kind: "ready", canvas: result.value });
        setWidth(String(result.value.width));
        setHeight(String(result.value.height));
        onLoaded?.(result.value);
      } else if (result.error === "forbidden") {
        setState({ kind: "inactive" });
      } else if (result.error === "subscription_inactive") {
        setState({ kind: "deactivated" });
      } else {
        setState({ kind: "unavailable" });
      }
    });
    return () => {
      active = false;
    };
  }, [onLoaded, refreshKey, reloads]);

  async function submit(event: FormEvent<HTMLFormElement>, canvas: OwnCanvas) {
    event.preventDefault();
    setNotice(null);
    const newWidth = parseSize(width, widthLimits);
    const newHeight = parseSize(height, heightLimits);
    if (newWidth === undefined || newHeight === undefined) {
      setErrors([
        ...(newWidth === undefined ? [widthMessage] : []),
        ...(newHeight === undefined ? [heightMessage] : []),
      ]);
      return;
    }
    setErrors([]);
    setBusy(true);
    try {
      if (
        pending.current?.width !== newWidth ||
        pending.current.height !== newHeight
      ) {
        pending.current = {
          width: newWidth,
          height: newHeight,
          operationId: newOperationId(),
        };
      }
      const result = await setDimensions(
        session.csrfToken,
        canvas.tenantId,
        canvas.canvasId,
        pending.current.operationId,
        newWidth,
        newHeight,
      );
      if (result.ok || result.error !== "unavailable") {
        pending.current = null;
      }
      if (result.ok) {
        const {
          width: confirmedWidth,
          height: confirmedHeight,
          revision,
        } = result.value;
        setState({
          kind: "ready",
          canvas: {
            ...canvas,
            width: confirmedWidth,
            height: confirmedHeight,
            revision,
          },
        });
        setWidth(String(confirmedWidth));
        setHeight(String(confirmedHeight));
        setNotice("Canvas size saved.");
      } else {
        setErrors([saveMessages[result.error] ?? saveFailedMessage]);
      }
    } finally {
      setBusy(false);
    }
  }

  if (hideWhenNotOwner && state.kind === "inactive") return null;

  return (
    <section aria-labelledby="canvas-heading">
      <h2 id="canvas-heading">Your canvas</h2>
      {state.kind === "loading" && <p role="status">Loading your canvas…</p>}
      {state.kind === "ready" && (
        <>
          <p>
            {state.canvas.width} × {state.canvas.height}
          </p>
          <div style={{ maxWidth: "100%", overflow: "auto" }}>
            <CanvasSurface
              width={state.canvas.width}
              height={state.canvas.height}
              objects={state.canvas.objects}
              mediaSource={(content) =>
                mediaContentUrl(
                  state.canvas.tenantId,
                  state.canvas.canvasId,
                  content,
                )
              }
              selectedId={selectedId}
              onSelect={setSelectedId}
            />
          </div>
          {/* The audio list deletes through the DeletePanel's lock and
              confirmation (US-014 L16); an audio is never selected, so it
              offers no transform. */}
          <DeletePanel
            session={session}
            canvas={state.canvas}
            selectedId={selectedId}
            onChanged={() => setReloads((count) => count + 1)}
          >
            {({ requestDelete, busy }) => (
              <>
                <AudioControls
                  objects={state.canvas.objects}
                  mediaSource={(content) =>
                    mediaContentUrl(
                      state.canvas.tenantId,
                      state.canvas.canvasId,
                      content,
                    )
                  }
                  onDelete={requestDelete}
                  deleteDisabled={busy}
                />
                <LockOwners
                  tenantId={state.canvas.tenantId}
                  canvasId={state.canvas.canvasId}
                />
                <TextPanel
                  session={session}
                  canvas={state.canvas}
                  selectedId={selectedId}
                  onChanged={() => setReloads((count) => count + 1)}
                />
                <TransformPanel
                  session={session}
                  canvas={state.canvas}
                  selectedId={selectedId}
                  onChanged={() => setReloads((count) => count + 1)}
                />
              </>
            )}
          </DeletePanel>
          <form
            aria-labelledby="canvas-size-heading"
            onSubmit={(event) => void submit(event, state.canvas)}
            noValidate
          >
            <h3 id="canvas-size-heading">Canvas size</h3>
            <label>
              Width
              <input
                type="text"
                inputMode="numeric"
                autoComplete="off"
                value={width}
                onChange={(event) => setWidth(event.target.value)}
                required
              />
            </label>
            <label>
              Height
              <input
                type="text"
                inputMode="numeric"
                autoComplete="off"
                value={height}
                onChange={(event) => setHeight(event.target.value)}
                required
              />
            </label>
            <button type="submit" disabled={busy}>
              Apply size
            </button>
          </form>
          {notice && <p role="status">{notice}</p>}
          {errors.length > 0 && <p role="alert">{errors.join(" ")}</p>}
        </>
      )}
      {state.kind === "inactive" && <p role="status">{inactiveMessage}</p>}
      {state.kind === "deactivated" && (
        <p role="status">{deactivatedMessage}</p>
      )}
      {state.kind === "unavailable" && <p role="alert">{unavailableMessage}</p>}
    </section>
  );
}

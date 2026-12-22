import { type FormEvent, useEffect, useId, useRef, useState } from "react";

import {
  type Canvas,
  type MutationError,
  type Session,
  setTransform,
} from "../auth/api";
import type { LockHolder } from "../locks/api";
import { httpLockClient, LockController } from "../locks/lockController";
import {
  type Aspect,
  heightFor,
  validatePlacement,
  widthFor,
} from "./transformRules";

// Moving, resizing, and rotating the selected object of one canvas
// (US-009), for an account that may edit it (owner or moderator).
// Selecting an object on the surface takes no lock and changes nothing;
// transforming it takes its lock first and releases it once the placement
// is saved or cancelled. The server puts every confirmed transform on top.
// An image or video keeps its aspect: changing one side derives the other.
// Only fixed messages are shown, never server text.

const saveFailedMessage = "The placement could not be saved. Try again.";
const lockFailedMessage = "The object could not be locked. Try again.";
const lockLostMessage =
  "Your lock on this object was lost. Transform it again to continue.";
const mutationMessages: Partial<Record<MutationError, string>> = {
  bad_request: "That placement is not allowed.",
  forbidden: "You are not allowed to edit this canvas.",
  conflict: "That change was already used. Try again.",
  not_lock_holder:
    "You no longer hold the lock on this object. Transform it again to continue.",
  lock_session_gone:
    "Your editing session ended. Transform it again to continue.",
};
// Answers after which the transform can no longer go on under its lock.
const lockEnding = new Set<MutationError>([
  "not_lock_holder",
  "lock_session_gone",
  "forbidden",
]);

function deniedMessage(holder: LockHolder): string {
  if (holder.mine)
    return "You are already changing this object in another window.";
  return holder.name === ""
    ? "Another participant is moving this object."
    : `${holder.name} is moving this object.`;
}

interface Editing {
  objectId: string;
  aspect?: Aspect;
  x: string;
  y: string;
  width: string;
  height: string;
  rotation: string;
}

// A placement keeps its operation ID until it gets a definitive answer, so
// a retry after a lost answer is replayed instead of repeated.
interface Pending {
  key: string;
  operationId: string;
}

interface TransformPanelProps {
  session: Session;
  canvas: Canvas;
  // The object selected on the surface, if any.
  selectedId?: string;
  // Called after a confirmed transform and after a refusal that ended the
  // lock, so the canvas is read again in its confirmed state.
  onChanged?: () => void;
  newOperationId?: () => string;
}

// A typed side as a whole positive number, or undefined.
function side(text: string): number | undefined {
  return /^\d+$/.test(text.trim()) && Number(text) > 0
    ? Number(text)
    : undefined;
}

export function TransformPanel({
  session,
  canvas,
  selectedId,
  onChanged,
  newOperationId = () => crypto.randomUUID(),
}: TransformPanelProps) {
  const { tenantId, canvasId } = canvas;
  const [editing, setEditing] = useState<Editing | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const pending = useRef<Pending | null>(null);
  const locks = useRef<LockController | null>(null);
  const nextOperationId = useRef(newOperationId);
  const editedId = useRef<string | null>(null);
  const heading = useId();

  useEffect(() => {
    nextOperationId.current = newOperationId;
    editedId.current = editing?.objectId ?? null;
  });

  // One lock controller per canvas; ending it frees every lock it holds.
  useEffect(() => {
    const controller = new LockController({
      client: httpLockClient(session.csrfToken, { tenantId, canvasId }),
      newOperationId: () => nextOperationId.current(),
      onLost: (objectId) => {
        if (editedId.current !== objectId) return;
        setEditing(null);
        setError(lockLostMessage);
      },
    });
    locks.current = controller;
    return () => {
      controller.dispose();
      if (locks.current === controller) locks.current = null;
      setEditing(null);
    };
  }, [session.csrfToken, tenantId, canvasId]);

  const selected = canvas.objects.find((object) => object.id === selectedId);

  async function start() {
    const controller = locks.current;
    if (!selected || !controller) return;
    setNotice(null);
    setError(null);
    setBusy(true);
    try {
      const outcome = await controller.acquire(selected.id);
      if (outcome.kind === "granted") {
        pending.current = null;
        setEditing({
          objectId: selected.id,
          aspect: selected.aspect,
          x: String(selected.x),
          y: String(selected.y),
          width: String(selected.width),
          height: String(selected.height),
          rotation: String(selected.rotation),
        });
      } else if (outcome.kind === "denied") {
        setError(deniedMessage(outcome.holder));
      } else {
        setError(lockFailedMessage);
      }
    } finally {
      setBusy(false);
    }
  }

  // Changing one side of an object with an aspect derives the other.
  function resize(edit: Editing, changed: "width" | "height", text: string) {
    const next = { ...edit, [changed]: text };
    const value = side(text);
    if (edit.aspect !== undefined && value !== undefined) {
      if (changed === "width")
        next.height = String(heightFor(edit.aspect, value));
      else next.width = String(widthFor(edit.aspect, value));
    }
    setEditing(next);
  }

  async function save(event: FormEvent<HTMLFormElement>, edit: Editing) {
    event.preventDefault();
    setNotice(null);
    const check = validatePlacement(edit, edit.aspect);
    if (!check.ok) {
      setError(check.errors.join(" "));
      return;
    }
    const controller = locks.current;
    const lockSessionId = controller?.sessionId();
    if (!controller || lockSessionId === undefined) {
      setEditing(null);
      setError(lockLostMessage);
      return;
    }
    setError(null);
    setBusy(true);
    try {
      const placement = {
        lockSessionId,
        objectId: edit.objectId,
        ...check.placement,
      };
      const key = JSON.stringify(placement);
      if (pending.current?.key !== key) {
        pending.current = { key, operationId: nextOperationId.current() };
      }
      const result = await setTransform(session.csrfToken, tenantId, canvasId, {
        ...placement,
        operationId: pending.current.operationId,
      });
      if (result.ok || result.error !== "unavailable") {
        pending.current = null;
      }
      if (result.ok) {
        setEditing(null);
        setNotice("Placement saved.");
        await controller.finish(edit.objectId);
        onChanged?.();
        return;
      }
      setError(mutationMessages[result.error] ?? saveFailedMessage);
      if (lockEnding.has(result.error)) {
        setEditing(null);
        await controller.cancel(edit.objectId);
        onChanged?.();
      }
    } finally {
      setBusy(false);
    }
  }

  async function cancel(edit: Editing) {
    setEditing(null);
    setError(null);
    pending.current = null;
    await locks.current?.cancel(edit.objectId);
  }

  return (
    <>
      {selected && !editing && (
        <button type="button" disabled={busy} onClick={() => void start()}>
          Transform selected object
        </button>
      )}
      {editing && (
        <form
          aria-labelledby={heading}
          onSubmit={(event) => void save(event, editing)}
          noValidate
        >
          <h3 id={heading}>Transform object</h3>
          <label>
            X
            <input
              type="text"
              inputMode="numeric"
              autoComplete="off"
              value={editing.x}
              onChange={(event) =>
                setEditing({ ...editing, x: event.target.value })
              }
            />
          </label>
          <label>
            Y
            <input
              type="text"
              inputMode="numeric"
              autoComplete="off"
              value={editing.y}
              onChange={(event) =>
                setEditing({ ...editing, y: event.target.value })
              }
            />
          </label>
          <label>
            Width
            <input
              type="text"
              inputMode="numeric"
              autoComplete="off"
              value={editing.width}
              onChange={(event) => resize(editing, "width", event.target.value)}
            />
          </label>
          <label>
            Height
            <input
              type="text"
              inputMode="numeric"
              autoComplete="off"
              value={editing.height}
              onChange={(event) =>
                resize(editing, "height", event.target.value)
              }
            />
          </label>
          <label>
            Rotation (degrees)
            <input
              type="text"
              inputMode="decimal"
              autoComplete="off"
              value={editing.rotation}
              onChange={(event) =>
                setEditing({ ...editing, rotation: event.target.value })
              }
            />
          </label>
          {editing.aspect && <p>Keeps its proportions.</p>}
          <button type="submit" disabled={busy}>
            Save placement
          </button>
          <button
            type="button"
            disabled={busy}
            onClick={() => void cancel(editing)}
          >
            Cancel
          </button>
        </form>
      )}
      {notice && <p role="status">{notice}</p>}
      {error && <p role="alert">{error}</p>}
    </>
  );
}

import { type FormEvent, useEffect, useId, useRef, useState } from "react";

import {
  type Canvas,
  createText,
  type MutationError,
  type Session,
  setText,
} from "../auth/api";
import type { LockHolder } from "../locks/api";
import { httpLockClient, LockController } from "../locks/lockController";
import { measureText, validateText } from "./textRules";

// Text objects of one canvas (US-008), for an account that may edit it
// (owner or moderator). Adding text needs no lock. Selecting an object on
// the surface takes no lock either; editing the selected text takes its
// lock first and releases it once saved or cancelled (S7). Only fixed
// messages are shown, never server text.

// Where new text is placed.
const defaultPosition = { x: 40, y: 40 };
const defaultSize = "48";

const addFailedMessage = "The text could not be added. Try again.";
const saveFailedMessage = "The text could not be saved. Try again.";
const lockFailedMessage = "The text could not be locked. Try again.";
const lockLostMessage =
  "Your lock on this text was lost. Edit it again to continue.";
const mutationMessages: Partial<Record<MutationError, string>> = {
  bad_request: "That text is not allowed.",
  forbidden: "You are not allowed to edit this canvas.",
  conflict: "That change was already used. Try again.",
  not_lock_holder:
    "You no longer hold the lock on this text. Edit it again to continue.",
  lock_session_gone: "Your editing session ended. Edit it again to continue.",
};
// Answers after which the edit can no longer go on under its lock.
const lockEnding = new Set<MutationError>([
  "not_lock_holder",
  "lock_session_gone",
  "forbidden",
]);

function deniedMessage(holder: LockHolder): string {
  if (holder.mine)
    return "You are already editing this text in another window.";
  return holder.name === ""
    ? "Another participant is editing this text."
    : `${holder.name} is editing this text.`;
}

interface Editing {
  objectId: string;
  content: string;
  size: string;
}

// A mutation keeps its operation ID until it gets a definitive answer, so a
// retry after a lost answer is replayed instead of repeated.
interface Pending {
  key: string;
  operationId: string;
}

interface TextPanelProps {
  session: Session;
  canvas: Canvas;
  // The object selected on the surface, if any.
  selectedId?: string;
  // Called once per confirmed mutation, so the canvas can be read again.
  onChanged?: () => void;
  newOperationId?: () => string;
}

export function TextPanel({
  session,
  canvas,
  selectedId,
  onChanged,
  newOperationId = () => crypto.randomUUID(),
}: TextPanelProps) {
  const { tenantId, canvasId } = canvas;
  const [content, setContent] = useState("");
  const [size, setSize] = useState(defaultSize);
  const [editing, setEditing] = useState<Editing | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const pendingCreate = useRef<Pending | null>(null);
  const pendingEdit = useRef<Pending | null>(null);
  const locks = useRef<LockController | null>(null);
  // The generator is read at use, so a new one per render does not restart
  // the lock controller.
  const nextOperationId = useRef(newOperationId);
  // The object being edited, read when a lock is lost.
  const editedId = useRef<string | null>(null);
  const addHeading = useId();
  const editHeading = useId();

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

  const selected = canvas.objects.find(
    (object) => object.id === selectedId && object.kind === "text",
  );

  function operationFor(pending: { current: Pending | null }, key: string) {
    if (pending.current?.key !== key) {
      pending.current = { key, operationId: nextOperationId.current() };
    }
    return pending.current.operationId;
  }

  async function add(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setNotice(null);
    const check = validateText(content, size);
    if (!check.ok) {
      setError(check.errors.join(" "));
      return;
    }
    setError(null);
    setBusy(true);
    try {
      const box = measureText(check.content, check.size);
      const text = {
        ...defaultPosition,
        ...box,
        content: check.content,
        size: check.size,
      };
      const result = await createText(session.csrfToken, tenantId, canvasId, {
        ...text,
        operationId: operationFor(pendingCreate, JSON.stringify(text)),
      });
      if (result.ok || result.error !== "unavailable") {
        pendingCreate.current = null;
      }
      if (result.ok) {
        setContent("");
        setNotice("Text added.");
        onChanged?.();
      } else {
        setError(mutationMessages[result.error] ?? addFailedMessage);
      }
    } finally {
      setBusy(false);
    }
  }

  async function startEditing() {
    const controller = locks.current;
    if (!selected || !controller) return;
    setNotice(null);
    setError(null);
    setBusy(true);
    try {
      const outcome = await controller.acquire(selected.id);
      if (outcome.kind === "granted") {
        pendingEdit.current = null;
        setEditing({
          objectId: selected.id,
          content: selected.content,
          size: String(selected.size ?? defaultSize),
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

  async function save(event: FormEvent<HTMLFormElement>, edit: Editing) {
    event.preventDefault();
    setNotice(null);
    const check = validateText(edit.content, edit.size);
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
      const text = {
        lockSessionId,
        objectId: edit.objectId,
        content: check.content,
        size: check.size,
      };
      const result = await setText(session.csrfToken, tenantId, canvasId, {
        ...text,
        operationId: operationFor(pendingEdit, JSON.stringify(text)),
      });
      if (result.ok || result.error !== "unavailable") {
        pendingEdit.current = null;
      }
      if (result.ok) {
        setEditing(null);
        setNotice("Text saved.");
        await controller.finish(edit.objectId);
        onChanged?.();
        return;
      }
      setError(mutationMessages[result.error] ?? saveFailedMessage);
      if (lockEnding.has(result.error)) {
        setEditing(null);
        await controller.cancel(edit.objectId);
      }
    } finally {
      setBusy(false);
    }
  }

  async function cancel(edit: Editing) {
    setEditing(null);
    setError(null);
    pendingEdit.current = null;
    await locks.current?.cancel(edit.objectId);
  }

  return (
    <>
      <form
        aria-labelledby={addHeading}
        onSubmit={(event) => void add(event)}
        noValidate
      >
        <h3 id={addHeading}>Add text</h3>
        <label>
          Text
          <textarea
            value={content}
            onChange={(event) => setContent(event.target.value)}
            rows={3}
            required
          />
        </label>
        <label>
          Size
          <input
            type="number"
            min={12}
            max={200}
            step={1}
            value={size}
            onChange={(event) => setSize(event.target.value)}
            required
          />
        </label>
        <button type="submit" disabled={busy}>
          Add text
        </button>
      </form>
      {selected && !editing && (
        <button
          type="button"
          disabled={busy}
          onClick={() => void startEditing()}
        >
          Edit selected text
        </button>
      )}
      {editing && (
        <form
          aria-labelledby={editHeading}
          onSubmit={(event) => void save(event, editing)}
          noValidate
        >
          <h3 id={editHeading}>Edit text</h3>
          <label>
            Text
            <textarea
              value={editing.content}
              onChange={(event) =>
                setEditing({ ...editing, content: event.target.value })
              }
              rows={3}
              required
            />
          </label>
          <label>
            Size
            <input
              type="number"
              min={12}
              max={200}
              step={1}
              value={editing.size}
              onChange={(event) =>
                setEditing({ ...editing, size: event.target.value })
              }
              required
            />
          </label>
          <button type="submit" disabled={busy}>
            Save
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

import { type ReactNode, useEffect, useId, useRef, useState } from "react";

import {
  type Canvas,
  deleteObject,
  type MutationError,
  type Session,
} from "../auth/api";
import type { LockHolder } from "../locks/api";
import { httpLockClient, LockController } from "../locks/lockController";

// Deleting the selected object of one canvas (US-010), for an account that
// may edit it (owner or moderator). Selecting takes no lock; deleting takes
// the object's lock first, asks for confirmation, and deletes under the lock
// or cancels and releases it at once. A deletion is permanent: there is no
// undo, history, or restore. Only fixed messages are shown, never server
// text.

const deleteFailedMessage = "The object could not be deleted. Try again.";
const lockFailedMessage = "The object could not be locked. Try again.";
const lockLostMessage = "Your lock on this object was lost. Try again.";
const mutationMessages: Partial<Record<MutationError, string>> = {
  forbidden:
    "This object no longer exists, or you can no longer edit this canvas.",
  conflict: "That change was already used. Try again.",
  not_lock_holder: "You no longer hold the lock on this object. Try again.",
  lock_session_gone: "Your editing session ended. Try again.",
};

function deniedMessage(holder: LockHolder): string {
  if (holder.mine) return "You are already using this object.";
  return holder.name === ""
    ? "Another participant is using this object."
    : `${holder.name} is using this object.`;
}

// A delete keeps its operation ID until it gets a definitive answer, so a
// retry after a lost answer is replayed instead of repeated.
interface Pending {
  objectId: string;
  operationId: string;
}

interface DeleteActionsProps {
  requestDelete: (objectId: string) => void;
  busy: boolean;
}

// Renders a DeletePanel's children with its delete actions.
function DeleteActions({
  render,
  ...actions
}: DeleteActionsProps & {
  render: (actions: DeleteActionsProps) => ReactNode;
}) {
  return render(actions);
}

interface DeletePanelProps {
  session: Session;
  canvas: Canvas;
  // The object selected on the surface, if any.
  selectedId?: string;
  // Called once per confirmed delete, so the canvas can be read again.
  onChanged?: () => void;
  newOperationId?: () => string;
  // Renders controls that delete a given object through this panel's lock
  // and confirmation, such as the editor's audio list (US-014), which lists
  // objects the surface never draws. busy is true while a delete is under
  // way or awaiting confirmation.
  children?: (actions: DeleteActionsProps) => ReactNode;
}

export function DeletePanel({
  session,
  canvas,
  selectedId,
  onChanged,
  newOperationId = () => crypto.randomUUID(),
  children,
}: DeletePanelProps) {
  const { tenantId, canvasId } = canvas;
  // The object whose lock is held while the confirmation is open.
  const [confirming, setConfirming] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const pending = useRef<Pending | null>(null);
  const locks = useRef<LockController | null>(null);
  const nextOperationId = useRef(newOperationId);
  const confirmingId = useRef<string | null>(null);
  const heading = useId();
  const description = useId();

  useEffect(() => {
    nextOperationId.current = newOperationId;
    confirmingId.current = confirming;
  });

  // One lock controller per canvas; ending it frees every lock it holds.
  useEffect(() => {
    const controller = new LockController({
      client: httpLockClient(session.csrfToken, { tenantId, canvasId }),
      newOperationId: () => nextOperationId.current(),
      onLost: (objectId) => {
        if (confirmingId.current !== objectId) return;
        setConfirming(null);
        setError(lockLostMessage);
      },
    });
    locks.current = controller;
    return () => {
      controller.dispose();
      if (locks.current === controller) locks.current = null;
      setConfirming(null);
    };
  }, [session.csrfToken, tenantId, canvasId]);

  const selected = canvas.objects.find((object) => object.id === selectedId);

  async function start(objectId: string) {
    const controller = locks.current;
    if (!controller) return;
    setNotice(null);
    setError(null);
    setBusy(true);
    try {
      const outcome = await controller.acquire(objectId);
      if (outcome.kind === "granted") {
        pending.current = null;
        setConfirming(objectId);
      } else if (outcome.kind === "denied") {
        setError(deniedMessage(outcome.holder));
      } else {
        setError(lockFailedMessage);
      }
    } finally {
      setBusy(false);
    }
  }

  async function confirm(objectId: string) {
    setNotice(null);
    const controller = locks.current;
    const lockSessionId = controller?.sessionId();
    if (!controller || lockSessionId === undefined) {
      setConfirming(null);
      setError(lockLostMessage);
      return;
    }
    if (pending.current?.objectId !== objectId) {
      pending.current = { objectId, operationId: nextOperationId.current() };
    }
    setError(null);
    setBusy(true);
    try {
      const result = await deleteObject(session.csrfToken, tenantId, canvasId, {
        operationId: pending.current.operationId,
        lockSessionId,
        objectId,
      });
      if (result.ok) {
        pending.current = null;
        setConfirming(null);
        setNotice("Object deleted.");
        await controller.finish(objectId);
        onChanged?.();
        return;
      }
      if (result.error === "unavailable") {
        setError(deleteFailedMessage);
        return;
      }
      pending.current = null;
      setConfirming(null);
      setError(mutationMessages[result.error] ?? deleteFailedMessage);
      await controller.cancel(objectId);
    } finally {
      setBusy(false);
    }
  }

  async function cancel(objectId: string) {
    setConfirming(null);
    setError(null);
    pending.current = null;
    await locks.current?.cancel(objectId);
  }

  return (
    <>
      {children && (
        <DeleteActions
          render={children}
          requestDelete={(objectId) => void start(objectId)}
          busy={busy || confirming !== null}
        />
      )}
      {selected && !confirming && (
        <button
          type="button"
          disabled={busy}
          onClick={() => void start(selected.id)}
        >
          Delete selected object
        </button>
      )}
      {confirming && (
        <div
          role="alertdialog"
          aria-labelledby={heading}
          aria-describedby={description}
        >
          <h3 id={heading}>Delete object</h3>
          <p id={description}>
            This removes the object permanently from the canvas. It cannot be
            brought back.
          </p>
          <button
            type="button"
            disabled={busy}
            onClick={() => void confirm(confirming)}
          >
            Delete permanently
          </button>
          <button
            type="button"
            disabled={busy}
            onClick={() => void cancel(confirming)}
          >
            Cancel
          </button>
        </div>
      )}
      {notice && <p role="status">{notice}</p>}
      {error && <p role="alert">{error}</p>}
    </>
  );
}

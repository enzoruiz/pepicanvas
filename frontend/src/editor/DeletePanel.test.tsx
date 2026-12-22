import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { Canvas, CanvasObject } from "../auth/api";
import { type Call, json, type Reply, stubFetch } from "../test/fetchStub";
import { AudioControls } from "./AudioControls";
import { DeletePanel } from "./DeletePanel";

let calls: Call[];
let replies: Reply[];

beforeEach(() => {
  ({ calls, replies } = stubFetch());
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const tenantId = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
const canvasId = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
const base = `/api/tenants/${tenantId}/canvases/${canvasId}`;
const mutationsPath = `${base}/objects/mutations`;
const sessionsPath = `${base}/locks/sessions`;
const lockSessionPath = `${sessionsPath}/pls-1`;

const session = {
  accountId: "0123456789abcdef0123456789abcdef",
  email: "alice@example.com",
  csrfToken: "csrf-token-value",
  operator: false,
};

const imageObject: CanvasObject = {
  id: "obj-image",
  kind: "image",
  content: "reference-1",
  x: 40,
  y: 40,
  width: 300,
  height: 160,
  rotation: 0,
  z: 1,
};

const textObject: CanvasObject = {
  ...imageObject,
  id: "obj-text",
  kind: "text",
  content: "Hello",
  size: 48,
  z: 2,
};

const canvas: Canvas = {
  tenantId,
  canvasId,
  width: 1920,
  height: 1080,
  revision: 3,
  objects: [imageObject, textObject],
};

const lockOpened = json(201, {
  lock_session_id: "pls-1",
  heartbeat_interval_ms: 60_000,
  ttl_ms: 5000,
});

function acquired(objectId: string): Reply {
  return json(200, {
    outcome: "granted",
    object_id: objectId,
    holder: { name: "alice@example.com", mine: true },
  });
}

function deleted(objectId: string): Reply {
  return json(200, { revision: 4, object_id: objectId, z: 0 });
}

const released = json(200, { outcome: "released" });
const ended: Reply = { status: 204 };

function renderPanel(selectedId?: string, onChanged = vi.fn()) {
  let operations = 0;
  const view = render(
    <DeletePanel
      session={session}
      canvas={canvas}
      selectedId={selectedId}
      onChanged={onChanged}
      newOperationId={() => `operation-${String(++operations)}`}
    />,
  );
  return { ...view, onChanged };
}

function confirmation() {
  return within(screen.getByRole("alertdialog", { name: "Delete object" }));
}

async function startDeleting(objectId = "obj-image") {
  replies.push(lockOpened, acquired(objectId));
  fireEvent.click(
    screen.getByRole("button", { name: "Delete selected object" }),
  );
  await screen.findByRole("alertdialog", { name: "Delete object" });
}

// No control offers to take a deletion back (US-010 S5).
function expectNoRecovery() {
  for (const button of screen.queryAllByRole("button")) {
    expect(button.textContent).not.toMatch(/undo|redo|restore|recover|trash/i);
  }
  expect(document.body.textContent).not.toMatch(/undo|restore|recover|trash/i);
}

describe("DeletePanel", () => {
  it.each([
    ["nothing", undefined],
    ["a missing object", "obj-gone"],
  ])("offers no delete when %s is selected", (_, selectedId) => {
    renderPanel(selectedId);

    expect(
      screen.queryByRole("button", { name: "Delete selected object" }),
    ).not.toBeInTheDocument();
    expect(calls).toHaveLength(0);
  });

  // S4: selecting needs no lock; deleting takes one first.
  it("takes no lock for a selection", () => {
    renderPanel("obj-image");

    expect(
      screen.getByRole("button", { name: "Delete selected object" }),
    ).toBeInTheDocument();
    expect(calls).toHaveLength(0);
  });

  // S4, S5, S6: the confirmed delete runs under the lock, releases it, and
  // asks the canvas to be read again; no undo or restore is offered.
  it.each([
    ["an image", "obj-image"],
    ["a text", "obj-text"],
  ])("deletes %s under its lock after confirmation", async (_, objectId) => {
    const { onChanged } = renderPanel(objectId);

    await startDeleting(objectId);
    expect(calls.map((call) => [call.method, call.path])).toEqual([
      ["POST", sessionsPath],
      ["POST", `${lockSessionPath}/acquire`],
    ]);
    expect(
      screen.getByRole("alertdialog", { name: "Delete object" }),
    ).toHaveAccessibleDescription(
      "This removes the object permanently from the canvas. It cannot be brought back.",
    );
    expectNoRecovery();
    expect(calls.some((call) => call.path === mutationsPath)).toBe(false);

    replies.push(deleted(objectId), released, ended);
    fireEvent.click(
      confirmation().getByRole("button", { name: "Delete permanently" }),
    );

    expect(await screen.findByRole("status")).toHaveTextContent(
      "Object deleted.",
    );
    await waitFor(() => expect(calls).toHaveLength(5));
    expect(calls[2]).toEqual({
      method: "POST",
      path: mutationsPath,
      headers: {
        "X-CSRF-Token": "csrf-token-value",
        "Content-Type": "application/json",
      },
      body: {
        operation_id: "operation-2",
        lock_session_id: "pls-1",
        type: "delete_object",
        mutation: { object_id: objectId },
      },
      raw: undefined,
    });
    expect(calls[3]).toMatchObject({
      path: `${lockSessionPath}/release`,
      body: { object_id: objectId, reason: "finished" },
    });
    expect(calls[4]).toMatchObject({
      method: "DELETE",
      path: lockSessionPath,
    });
    expect(onChanged).toHaveBeenCalledTimes(1);
    expect(
      screen.queryByRole("alertdialog", { name: "Delete object" }),
    ).not.toBeInTheDocument();
    expectNoRecovery();
  });

  // S9: cancelling keeps the object and releases the lock at once.
  it("releases the lock on cancel without deleting", async () => {
    const { onChanged } = renderPanel("obj-image");

    await startDeleting();
    replies.push(released, ended);
    fireEvent.click(confirmation().getByRole("button", { name: "Cancel" }));

    await waitFor(() => expect(calls).toHaveLength(4));
    expect(calls[2]).toMatchObject({
      path: `${lockSessionPath}/release`,
      body: { object_id: "obj-image", reason: "cancelled" },
    });
    expect(calls[3]).toMatchObject({ method: "DELETE", path: lockSessionPath });
    expect(calls.some((call) => call.path === mutationsPath)).toBe(false);
    expect(onChanged).not.toHaveBeenCalled();
    expect(
      screen.queryByRole("alertdialog", { name: "Delete object" }),
    ).not.toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: "Delete selected object" }),
    ).toBeInTheDocument();
  });

  it.each([
    ["", false, "Another participant is using this object."],
    ["bob@example.com", false, "bob@example.com is using this object."],
    ["alice@example.com", true, "You are already using this object."],
  ])("names the holder %j of a denied lock", async (name, mine, message) => {
    renderPanel("obj-image");

    replies.push(
      lockOpened,
      json(200, {
        outcome: "denied",
        object_id: "obj-image",
        holder: { name, mine },
      }),
      ended,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Delete selected object" }),
    );

    expect(await screen.findByRole("alert")).toHaveTextContent(message);
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    await waitFor(() => expect(calls).toHaveLength(3));
    expect(calls[2]).toMatchObject({ method: "DELETE", path: lockSessionPath });
  });

  it("reports a lock that could not be taken", async () => {
    renderPanel("obj-image");

    replies.push(json(503, { error: "lock_unavailable" }));
    fireEvent.click(
      screen.getByRole("button", { name: "Delete selected object" }),
    );

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The object could not be locked. Try again.",
    );
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
  });

  // S7, S12: a delete refused because the object is gone, or the canvas is
  // no longer editable, shows a fixed message without server text and ends
  // the attempt; S10: so does losing the lock.
  it.each([
    [
      "forbidden",
      403,
      "This object no longer exists, or you can no longer edit this canvas.",
    ],
    [
      "not_lock_holder",
      409,
      "You no longer hold the lock on this object. Try again.",
    ],
    ["lock_session_gone", 410, "Your editing session ended. Try again."],
  ])("ends the attempt after %s", async (code, status, message) => {
    const { onChanged } = renderPanel("obj-image");

    await startDeleting();
    replies.push(
      json(status, { error: code, detail: "assets/key tenant cccc" }),
      released,
      ended,
    );
    fireEvent.click(
      confirmation().getByRole("button", { name: "Delete permanently" }),
    );

    expect(await screen.findByRole("alert")).toHaveTextContent(message);
    expect(document.body.textContent).not.toContain("cccc");
    expect(document.body.textContent).not.toContain("assets/");
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    expect(onChanged).not.toHaveBeenCalled();
    await waitFor(() =>
      expect(calls.at(-1)).toMatchObject({
        method: "DELETE",
        path: lockSessionPath,
      }),
    );
  });

  it("retries a delete with the same operation ID after a lost answer", async () => {
    const { onChanged } = renderPanel("obj-image");

    await startDeleting();
    replies.push("network-error");
    fireEvent.click(
      confirmation().getByRole("button", { name: "Delete permanently" }),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The object could not be deleted. Try again.",
    );
    await waitFor(() =>
      expect(
        confirmation().getByRole("button", { name: "Delete permanently" }),
      ).not.toBeDisabled(),
    );

    replies.push(deleted("obj-image"), released, ended);
    fireEvent.click(
      confirmation().getByRole("button", { name: "Delete permanently" }),
    );
    await screen.findByText("Object deleted.");

    const deletes = calls.filter((call) => call.path === mutationsPath);
    expect(deletes.map((call) => call.body?.operation_id)).toEqual([
      "operation-2",
      "operation-2",
    ]);
    expect(onChanged).toHaveBeenCalledTimes(1);
  });

  it("ends the lock session when it goes away before confirming", async () => {
    const { unmount } = renderPanel("obj-image");

    await startDeleting();
    replies.push(ended);
    unmount();

    await waitFor(() => expect(calls).toHaveLength(3));
    expect(calls[2]).toMatchObject({ method: "DELETE", path: lockSessionPath });
    expect(calls.some((call) => call.path === mutationsPath)).toBe(false);
  });
});

// US-014 L16: each audio in the editor's audio list gets this delete, with
// the same lock, confirmation, no undo, and messages; audio is never drawn,
// so it is never the selected object.
describe("DeletePanel for the audio list", () => {
  const audioObject: CanvasObject = {
    id: "obj-audio",
    kind: "audio",
    content: "reference-3",
    x: 0,
    y: 0,
    width: 1,
    height: 1,
    rotation: 0,
    z: 3,
  };
  const withAudio: Canvas = { ...canvas, objects: [imageObject, audioObject] };

  function renderWithAudio(onChanged = vi.fn()) {
    let operations = 0;
    render(
      <DeletePanel
        session={session}
        canvas={withAudio}
        onChanged={onChanged}
        newOperationId={() => `operation-${String(++operations)}`}
      >
        {({ requestDelete, busy }) => (
          <AudioControls
            objects={withAudio.objects}
            mediaSource={(content) => `/media/${content}`}
            onDelete={requestDelete}
            deleteDisabled={busy}
          />
        )}
      </DeletePanel>,
    );
    return { onChanged };
  }

  async function startDeletingAudio() {
    replies.push(lockOpened, acquired("obj-audio"));
    fireEvent.click(screen.getByRole("button", { name: "Delete Audio 1" }));
    await screen.findByRole("alertdialog", { name: "Delete object" });
  }

  it("deletes a listed audio under its lock after confirming", async () => {
    const { onChanged } = renderWithAudio();
    expect(calls).toHaveLength(0);
    expect(
      screen.queryByRole("button", { name: "Delete selected object" }),
    ).not.toBeInTheDocument();

    await startDeletingAudio();
    expect(calls[1]).toMatchObject({
      path: `${lockSessionPath}/acquire`,
      body: { object_id: "obj-audio" },
    });
    expect(
      screen.getByRole("button", { name: "Delete Audio 1" }),
    ).toBeDisabled();
    expectNoRecovery();

    replies.push(deleted("obj-audio"), released, ended);
    fireEvent.click(
      confirmation().getByRole("button", { name: "Delete permanently" }),
    );
    expect(await screen.findByRole("status")).toHaveTextContent(
      "Object deleted.",
    );
    await waitFor(() => expect(calls).toHaveLength(5));
    expect(calls[2]).toMatchObject({
      path: mutationsPath,
      body: {
        operation_id: "operation-2",
        lock_session_id: "pls-1",
        type: "delete_object",
        mutation: { object_id: "obj-audio" },
      },
    });
    expect(calls[3]).toMatchObject({
      path: `${lockSessionPath}/release`,
      body: { object_id: "obj-audio", reason: "finished" },
    });
    expect(onChanged).toHaveBeenCalledTimes(1);
  });

  it("keeps a listed audio and releases its lock on cancel", async () => {
    const { onChanged } = renderWithAudio();

    await startDeletingAudio();
    replies.push(released, ended);
    fireEvent.click(confirmation().getByRole("button", { name: "Cancel" }));

    await waitFor(() => expect(calls).toHaveLength(4));
    expect(calls[2]).toMatchObject({
      path: `${lockSessionPath}/release`,
      body: { object_id: "obj-audio", reason: "cancelled" },
    });
    expect(calls.some((call) => call.path === mutationsPath)).toBe(false);
    expect(onChanged).not.toHaveBeenCalled();
    expect(
      screen.getByRole("button", { name: "Delete Audio 1" }),
    ).not.toBeDisabled();
  });

  it("shows the delete failure message for a listed audio", async () => {
    const { onChanged } = renderWithAudio();

    await startDeletingAudio();
    replies.push(
      json(403, { error: "forbidden", detail: "media/t2/c1/b3 tenant cccc" }),
      released,
      ended,
    );
    fireEvent.click(
      confirmation().getByRole("button", { name: "Delete permanently" }),
    );

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "This object no longer exists, or you can no longer edit this canvas.",
    );
    expect(document.body.textContent).not.toContain("media/");
    expect(onChanged).not.toHaveBeenCalled();
  });

  it("names the holder of a listed audio's denied lock", async () => {
    renderWithAudio();

    replies.push(
      lockOpened,
      json(200, {
        outcome: "denied",
        object_id: "obj-audio",
        holder: { name: "bob@example.com", mine: false },
      }),
      ended,
    );
    fireEvent.click(screen.getByRole("button", { name: "Delete Audio 1" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "bob@example.com is using this object.",
    );
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
  });
});

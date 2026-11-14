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
import { TextPanel } from "./TextPanel";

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

const textObject: CanvasObject = {
  id: "obj-text",
  kind: "text",
  content: "Hello\nstream",
  size: 64,
  x: 40,
  y: 40,
  width: 300,
  height: 160,
  rotation: 0,
  z: 1,
};

const imageObject: CanvasObject = {
  ...textObject,
  id: "obj-image",
  kind: "image",
  content: "reference-1",
  size: undefined,
};

const canvas: Canvas = {
  tenantId,
  canvasId,
  width: 1920,
  height: 1080,
  revision: 3,
  objects: [textObject, imageObject],
};

function confirmed(objectId = "obj-new"): Reply {
  return json(200, { revision: 4, object_id: objectId, z: 2 });
}

const lockOpened = json(201, {
  lock_session_id: "pls-1",
  heartbeat_interval_ms: 60_000,
  ttl_ms: 5000,
});

function acquired(outcome: "granted" | "denied", name = "alice@example.com") {
  return json(200, {
    outcome,
    object_id: "obj-text",
    holder: { name, mine: outcome === "granted" },
  });
}

const released = json(200, { outcome: "released" });
const ended: Reply = { status: 204 };

function renderPanel(selectedId?: string, onChanged = vi.fn()) {
  let operations = 0;
  const view = render(
    <TextPanel
      session={session}
      canvas={canvas}
      selectedId={selectedId}
      onChanged={onChanged}
      newOperationId={() => `operation-${String(++operations)}`}
    />,
  );
  return { ...view, onChanged };
}

function addForm() {
  return within(screen.getByRole("form", { name: "Add text" }));
}

function editForm() {
  return within(screen.getByRole("form", { name: "Edit text" }));
}

function type(
  form: ReturnType<typeof addForm>,
  content: string,
  size?: string,
) {
  fireEvent.change(form.getByLabelText("Text"), {
    target: { value: content },
  });
  if (size !== undefined) {
    fireEvent.change(form.getByLabelText("Size"), { target: { value: size } });
  }
}

function add() {
  fireEvent.click(screen.getByRole("button", { name: "Add text" }));
}

async function settled() {
  await waitFor(() =>
    expect(screen.getByRole("button", { name: "Add text" })).not.toBeDisabled(),
  );
}

async function startEditing() {
  replies.push(lockOpened, acquired("granted"));
  fireEvent.click(screen.getByRole("button", { name: "Edit selected text" }));
  await screen.findByRole("form", { name: "Edit text" });
}

describe("TextPanel", () => {
  it("adds text at the default place with a box measured from it", async () => {
    const { onChanged } = renderPanel();

    const form = addForm();
    expect(form.getByLabelText("Size")).toHaveValue(48);
    type(form, "Hello");
    replies.push(confirmed());
    add();

    expect(await screen.findByRole("status")).toHaveTextContent("Text added.");
    // jsdom lays nothing out, so the box is the fallback estimate.
    expect(calls).toEqual([
      {
        method: "POST",
        path: mutationsPath,
        headers: {
          "X-CSRF-Token": "csrf-token-value",
          "Content-Type": "application/json",
        },
        body: {
          operation_id: "operation-1",
          type: "create_text",
          mutation: {
            content: "Hello",
            size: 48,
            x: 40,
            y: 40,
            width: 144,
            height: 59,
          },
        },
        raw: undefined,
      },
    ]);
    expect(onChanged).toHaveBeenCalledTimes(1);
    expect(form.getByLabelText("Text")).toHaveValue("");
  });

  it("sends newlines and the chosen size as typed", async () => {
    renderPanel();

    type(addForm(), "  one\n\ntwo", "200");
    replies.push(confirmed());
    add();
    await screen.findByText("Text added.");

    expect(calls[0].body?.mutation).toEqual({
      content: "  one\n\ntwo",
      size: 200,
      x: 40,
      y: 40,
      width: 600,
      height: 726,
    });
  });

  it.each([
    ["empty", "", "48", "Text cannot be empty or only spaces."],
    ["only spaces", " \n\t ", "48", "Text cannot be empty or only spaces."],
    [
      "501 characters",
      "a".repeat(501),
      "48",
      "Text must be at most 500 characters.",
    ],
    ["size 11", "Hi", "11", "Size must be a whole number from 12 to 200."],
    ["size 201", "Hi", "201", "Size must be a whole number from 12 to 200."],
    [
      "a fractional size",
      "Hi",
      "12.5",
      "Size must be a whole number from 12 to 200.",
    ],
  ])("sends nothing for %s", async (_, content, size, message) => {
    const { onChanged } = renderPanel();

    type(addForm(), content, size);
    add();

    expect(await screen.findByRole("alert")).toHaveTextContent(message);
    expect(calls).toHaveLength(0);
    expect(onChanged).not.toHaveBeenCalled();
  });

  it.each([
    ["bad_request", 400, "That text is not allowed."],
    ["forbidden", 403, "You are not allowed to edit this canvas."],
    ["conflict", 409, "That change was already used. Try again."],
    ["internal", 500, "The text could not be added. Try again."],
  ])("maps a %s answer to a fixed message", async (code, status, message) => {
    const { onChanged } = renderPanel();

    type(addForm(), "Hello");
    replies.push(json(status, { error: code, detail: "tenant cccc" }));
    add();

    expect(await screen.findByRole("alert")).toHaveTextContent(message);
    expect(document.body.textContent).not.toContain("cccc");
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
    expect(onChanged).not.toHaveBeenCalled();
    expect(addForm().getByLabelText("Text")).toHaveValue("Hello");
  });

  it("retries a creation with the same operation ID until a definitive answer", async () => {
    const { onChanged } = renderPanel();

    type(addForm(), "Hello");
    replies.push("network-error");
    add();
    await screen.findByRole("alert");
    await settled();
    replies.push(json(500, { error: "internal" }));
    add();
    await waitFor(() => expect(calls).toHaveLength(2));
    await settled();
    replies.push(confirmed());
    add();
    await screen.findByText("Text added.");

    expect(calls.map((call) => call.body?.operation_id)).toEqual([
      "operation-1",
      "operation-1",
      "operation-1",
    ]);
    expect(onChanged).toHaveBeenCalledTimes(1);

    // A new creation gets a new operation ID.
    type(addForm(), "Hello");
    replies.push(confirmed());
    add();
    await waitFor(() => expect(calls).toHaveLength(4));
    expect(calls[3].body?.operation_id).toBe("operation-2");
  });

  it("gives changed text a new operation ID", async () => {
    renderPanel();

    type(addForm(), "Hello");
    replies.push("network-error");
    add();
    await screen.findByRole("alert");
    await settled();
    type(addForm(), "Hello!");
    replies.push(confirmed());
    add();
    await screen.findByText("Text added.");

    expect(calls[1].body?.operation_id).toBe("operation-2");
  });

  it.each([
    ["nothing", undefined],
    ["an image", "obj-image"],
    ["a missing object", "obj-gone"],
  ])("offers no edit when %s is selected", (_, selectedId) => {
    renderPanel(selectedId);

    expect(
      screen.queryByRole("button", { name: "Edit selected text" }),
    ).not.toBeInTheDocument();
    expect(calls).toHaveLength(0);
  });

  // S7: selecting needs no lock; only editing takes one.
  it("takes no lock for a selection", async () => {
    const { rerender } = renderPanel();
    rerender(
      <TextPanel
        session={session}
        canvas={canvas}
        selectedId="obj-text"
        onChanged={vi.fn()}
      />,
    );

    expect(
      await screen.findByRole("button", { name: "Edit selected text" }),
    ).toBeInTheDocument();
    expect(calls).toHaveLength(0);
  });

  // S6, S7: an edit runs under the object lock and releases it once saved.
  it("edits the selected text under its lock and releases it after saving", async () => {
    const { onChanged } = renderPanel("obj-text");

    await startEditing();
    expect(calls.map((call) => [call.method, call.path])).toEqual([
      ["POST", sessionsPath],
      ["POST", `${lockSessionPath}/acquire`],
    ]);
    expect(calls[1].body).toEqual({
      operation_id: "operation-1",
      object_id: "obj-text",
    });
    const form = editForm();
    expect(form.getByLabelText("Text")).toHaveValue("Hello\nstream");
    expect(form.getByLabelText("Size")).toHaveValue(64);

    type(form, "Edited\n\nlines", "12");
    replies.push(confirmed("obj-text"), released, ended);
    fireEvent.click(form.getByRole("button", { name: "Save" }));

    expect(await screen.findByRole("status")).toHaveTextContent("Text saved.");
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
        type: "set_text",
        mutation: {
          object_id: "obj-text",
          content: "Edited\n\nlines",
          size: 12,
        },
      },
      raw: undefined,
    });
    expect(calls[3]).toMatchObject({
      path: `${lockSessionPath}/release`,
      body: { object_id: "obj-text", reason: "finished" },
    });
    expect(calls[4]).toMatchObject({ method: "DELETE", path: lockSessionPath });
    expect(onChanged).toHaveBeenCalledTimes(1);
    expect(
      screen.queryByRole("form", { name: "Edit text" }),
    ).not.toBeInTheDocument();
  });

  it("releases the lock on cancel without saving", async () => {
    const { onChanged } = renderPanel("obj-text");

    await startEditing();
    type(editForm(), "Never saved");
    replies.push(released, ended);
    fireEvent.click(editForm().getByRole("button", { name: "Cancel" }));

    await waitFor(() => expect(calls).toHaveLength(4));
    expect(calls[2]).toMatchObject({
      path: `${lockSessionPath}/release`,
      body: { object_id: "obj-text", reason: "cancelled" },
    });
    expect(calls[3]).toMatchObject({ method: "DELETE", path: lockSessionPath });
    expect(calls.some((call) => call.path === mutationsPath)).toBe(false);
    expect(onChanged).not.toHaveBeenCalled();
    expect(
      screen.queryByRole("form", { name: "Edit text" }),
    ).not.toBeInTheDocument();
  });

  it.each([
    ["", false, "Another participant is editing this text."],
    ["bob@example.com", false, "bob@example.com is editing this text."],
    [
      "alice@example.com",
      true,
      "You are already editing this text in another window.",
    ],
  ])("names the holder %j of a denied lock", async (name, mine, message) => {
    renderPanel("obj-text");

    replies.push(
      lockOpened,
      json(200, {
        outcome: "denied",
        object_id: "obj-text",
        holder: { name, mine },
      }),
      ended,
    );
    fireEvent.click(screen.getByRole("button", { name: "Edit selected text" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(message);
    expect(
      screen.queryByRole("form", { name: "Edit text" }),
    ).not.toBeInTheDocument();
    await waitFor(() => expect(calls).toHaveLength(3));
    expect(calls[2]).toMatchObject({ method: "DELETE", path: lockSessionPath });
  });

  it("reports a lock that could not be taken", async () => {
    renderPanel("obj-text");

    replies.push(json(503, { error: "lock_unavailable" }));
    fireEvent.click(screen.getByRole("button", { name: "Edit selected text" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The text could not be locked. Try again.",
    );
    expect(
      screen.queryByRole("form", { name: "Edit text" }),
    ).not.toBeInTheDocument();
  });

  it("sends no edit for invalid text and keeps the lock", async () => {
    renderPanel("obj-text");

    await startEditing();
    type(editForm(), "   ", "300");
    fireEvent.click(editForm().getByRole("button", { name: "Save" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Text cannot be empty or only spaces. Size must be a whole number from 12 to 200.",
    );
    expect(calls).toHaveLength(2);
    expect(editForm().getByLabelText("Text")).toHaveValue("   ");
  });

  it.each([
    [
      "not_lock_holder",
      409,
      "You no longer hold the lock on this text. Edit it again to continue.",
    ],
    [
      "lock_session_gone",
      410,
      "Your editing session ended. Edit it again to continue.",
    ],
  ])("closes the editor after %s", async (code, status, message) => {
    const { onChanged } = renderPanel("obj-text");

    await startEditing();
    replies.push(json(status, { error: code }), released, ended);
    fireEvent.click(editForm().getByRole("button", { name: "Save" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(message);
    expect(
      screen.queryByRole("form", { name: "Edit text" }),
    ).not.toBeInTheDocument();
    expect(onChanged).not.toHaveBeenCalled();
  });

  it.each([
    ["bad_request", 400, "That text is not allowed."],
    ["conflict", 409, "That change was already used. Try again."],
  ])("keeps editing after %s", async (code, status, message) => {
    renderPanel("obj-text");

    await startEditing();
    replies.push(json(status, { error: code }));
    fireEvent.click(editForm().getByRole("button", { name: "Save" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(message);
    expect(editForm().getByLabelText("Text")).toHaveValue("Hello\nstream");
  });

  it("retries an edit with the same operation ID after a lost answer", async () => {
    const { onChanged } = renderPanel("obj-text");

    await startEditing();
    replies.push("network-error");
    fireEvent.click(editForm().getByRole("button", { name: "Save" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The text could not be saved. Try again.",
    );
    await waitFor(() =>
      expect(
        editForm().getByRole("button", { name: "Save" }),
      ).not.toBeDisabled(),
    );

    replies.push(confirmed("obj-text"), released, ended);
    fireEvent.click(editForm().getByRole("button", { name: "Save" }));
    await screen.findByText("Text saved.");

    const edits = calls.filter((call) => call.path === mutationsPath);
    expect(edits.map((call) => call.body?.operation_id)).toEqual([
      "operation-2",
      "operation-2",
    ]);
    expect(onChanged).toHaveBeenCalledTimes(1);
  });

  // S8: leaving the editor ends the lock session, which frees the lock.
  it("ends the lock session when it goes away mid-edit", async () => {
    const { unmount } = renderPanel("obj-text");

    await startEditing();
    replies.push(ended);
    unmount();

    await waitFor(() => expect(calls).toHaveLength(3));
    expect(calls[2]).toMatchObject({ method: "DELETE", path: lockSessionPath });
  });
});

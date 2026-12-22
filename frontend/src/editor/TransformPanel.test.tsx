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
import { TransformPanel } from "./TransformPanel";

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
const lockSessionPath = `${base}/locks/sessions/pls-1`;

const session = {
  accountId: "0123456789abcdef0123456789abcdef",
  email: "alice@example.com",
  csrfToken: "csrf-token-value",
  operator: false,
};

const textObject: CanvasObject = {
  id: "obj-text",
  kind: "text",
  content: "Hello",
  size: 48,
  x: 40,
  y: 40,
  width: 300,
  height: 160,
  rotation: 0,
  z: 1,
};

const imageObject: CanvasObject = {
  id: "obj-image",
  kind: "image",
  content: "reference-1",
  x: 0,
  y: 0,
  width: 1920,
  height: 1080,
  rotation: 0,
  z: 2,
  aspect: { width: 1920, height: 1080 },
};

const canvas: Canvas = {
  tenantId,
  canvasId,
  width: 1920,
  height: 1080,
  revision: 3,
  objects: [textObject, imageObject],
};

const lockOpened = json(201, {
  lock_session_id: "pls-1",
  heartbeat_interval_ms: 60_000,
  ttl_ms: 5000,
});

function acquired(
  objectId: string,
  outcome: "granted" | "denied" = "granted",
  name = "alice@example.com",
) {
  return json(200, {
    outcome,
    object_id: objectId,
    holder: { name, mine: outcome === "granted" },
  });
}

const released = json(200, { outcome: "released" });
const ended: Reply = { status: 204 };

function confirmed(objectId: string): Reply {
  return json(200, { revision: 4, object_id: objectId, z: 3 });
}

function renderPanel(selectedId?: string, onChanged = vi.fn()) {
  let operations = 0;
  const view = render(
    <TransformPanel
      session={session}
      canvas={canvas}
      selectedId={selectedId}
      onChanged={onChanged}
      newOperationId={() => `operation-${String(++operations)}`}
    />,
  );
  return { ...view, onChanged };
}

function form() {
  return within(screen.getByRole("form", { name: "Transform object" }));
}

function set(label: string, value: string) {
  fireEvent.change(form().getByLabelText(label), { target: { value } });
}

async function startTransforming(objectId: string) {
  replies.push(lockOpened, acquired(objectId));
  fireEvent.click(
    screen.getByRole("button", { name: "Transform selected object" }),
  );
  await screen.findByRole("form", { name: "Transform object" });
}

function save() {
  fireEvent.click(form().getByRole("button", { name: "Save placement" }));
}

function transforms() {
  return calls.filter((call) => call.path === mutationsPath);
}

describe("TransformPanel", () => {
  it("offers nothing without a selection", () => {
    renderPanel();

    expect(
      screen.queryByRole("button", { name: "Transform selected object" }),
    ).not.toBeInTheDocument();
    expect(calls).toHaveLength(0);
  });

  // S6: selecting takes no lock and changes nothing.
  it("takes no lock for a selection", () => {
    renderPanel("obj-image");

    expect(
      screen.getByRole("button", { name: "Transform selected object" }),
    ).toBeInTheDocument();
    expect(calls).toHaveLength(0);
  });

  // S4-S6: moving, resizing, and rotating run under the object lock, which
  // is released once the placement is confirmed.
  it("transforms the selected text under its lock and releases it after saving", async () => {
    const { onChanged } = renderPanel("obj-text");

    await startTransforming("obj-text");
    expect(calls.map((call) => [call.method, call.path])).toEqual([
      ["POST", `${base}/locks/sessions`],
      ["POST", `${lockSessionPath}/acquire`],
    ]);
    expect(form().getByLabelText("X")).toHaveValue("40");
    expect(form().getByLabelText("Y")).toHaveValue("40");
    expect(form().getByLabelText("Width")).toHaveValue("300");
    expect(form().getByLabelText("Height")).toHaveValue("160");
    expect(form().getByLabelText("Rotation (degrees)")).toHaveValue("0");

    set("X", "-20");
    set("Y", "900");
    set("Width", "50");
    set("Height", "400");
    set("Rotation (degrees)", "-90");
    replies.push(confirmed("obj-text"), released, ended);
    save();

    expect(await screen.findByRole("status")).toHaveTextContent(
      "Placement saved.",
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
        type: "set_transform",
        mutation: {
          object_id: "obj-text",
          x: -20,
          y: 900,
          width: 50,
          height: 400,
          rotation: 270,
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
      screen.queryByRole("form", { name: "Transform object" }),
    ).not.toBeInTheDocument();
  });

  // S8: an image keeps its stored aspect: changing one side derives the other.
  it("keeps the aspect of an image while resizing", async () => {
    renderPanel("obj-image");

    await startTransforming("obj-image");
    expect(form().getByText("Keeps its proportions.")).toBeInTheDocument();
    set("Width", "960");
    expect(form().getByLabelText("Height")).toHaveValue("540");
    set("Height", "57");
    expect(form().getByLabelText("Width")).toHaveValue("101");
    set("Width", "100");
    expect(form().getByLabelText("Height")).toHaveValue("56");
    replies.push(confirmed("obj-image"), released, ended);
    save();
    await screen.findByText("Placement saved.");

    expect(transforms()[0].body?.mutation).toEqual({
      object_id: "obj-image",
      x: 0,
      y: 0,
      width: 100,
      height: 56,
      rotation: 0,
    });
  });

  it("sends nothing for an invalid placement and keeps the lock", async () => {
    renderPanel("obj-text");

    await startTransforming("obj-text");
    set("Width", "0");
    set("X", "1.5");
    save();

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "X must be a whole number from -32768 to 32768. Width must be a whole number from 1 to 32768.",
    );
    expect(calls).toHaveLength(2);
    expect(
      screen.getByRole("form", { name: "Transform object" }),
    ).toBeInTheDocument();
  });

  // S9: a lost answer is retried with the same operation ID, so the server
  // replays the confirmed placement instead of applying it twice.
  it("retries a placement with the same operation ID after a lost answer", async () => {
    const { onChanged } = renderPanel("obj-text");

    await startTransforming("obj-text");
    set("X", "10");
    replies.push("network-error");
    save();
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The placement could not be saved. Try again.",
    );
    await waitFor(() =>
      expect(
        form().getByRole("button", { name: "Save placement" }),
      ).not.toBeDisabled(),
    );

    replies.push(confirmed("obj-text"), released, ended);
    save();
    await screen.findByText("Placement saved.");

    expect(transforms().map((call) => call.body?.operation_id)).toEqual([
      "operation-2",
      "operation-2",
    ]);
    expect(onChanged).toHaveBeenCalledTimes(1);
  });

  // S6, S9: a refused transform keeps the order; once the lock is gone the
  // editor reads the confirmed canvas again.
  it.each([
    [
      "not_lock_holder",
      409,
      "You no longer hold the lock on this object. Transform it again to continue.",
    ],
    [
      "lock_session_gone",
      410,
      "Your editing session ended. Transform it again to continue.",
    ],
    ["forbidden", 403, "You are not allowed to edit this canvas."],
  ])(
    "ends the transform after %s and reloads the confirmed canvas",
    async (code, status, message) => {
      const { onChanged } = renderPanel("obj-text");

      await startTransforming("obj-text");
      replies.push(json(status, { error: code }), released, ended);
      save();

      expect(await screen.findByRole("alert")).toHaveTextContent(message);
      expect(
        screen.queryByRole("form", { name: "Transform object" }),
      ).not.toBeInTheDocument();
      expect(onChanged).toHaveBeenCalledTimes(1);
    },
  );

  it("keeps editing after a refused placement", async () => {
    const { onChanged } = renderPanel("obj-image");

    await startTransforming("obj-image");
    replies.push(json(400, { error: "bad_request" }));
    save();

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "That placement is not allowed.",
    );
    expect(
      screen.getByRole("form", { name: "Transform object" }),
    ).toBeInTheDocument();
    expect(onChanged).not.toHaveBeenCalled();
  });

  it("releases the lock on cancel without saving", async () => {
    const { onChanged } = renderPanel("obj-text");

    await startTransforming("obj-text");
    replies.push(released, ended);
    fireEvent.click(form().getByRole("button", { name: "Cancel" }));

    await waitFor(() => expect(calls).toHaveLength(4));
    expect(calls[2]).toMatchObject({
      path: `${lockSessionPath}/release`,
      body: { object_id: "obj-text", reason: "cancelled" },
    });
    expect(transforms()).toHaveLength(0);
    expect(onChanged).not.toHaveBeenCalled();
  });

  // S7: another participant's lock is reported by its holder.
  it("reports the other participant holding the lock", async () => {
    renderPanel("obj-text");

    replies.push(
      lockOpened,
      acquired("obj-text", "denied", "bob@example.com"),
      ended,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Transform selected object" }),
    );

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "bob@example.com is moving this object.",
    );
    expect(
      screen.queryByRole("form", { name: "Transform object" }),
    ).not.toBeInTheDocument();
  });
});

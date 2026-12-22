import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { type Call, json, type Reply, stubFetch } from "../test/fetchStub";
import { deleteObject } from "./api";

// US-010: deleting an object is a protected object mutation.

let calls: Call[];
let replies: Reply[];

beforeEach(() => {
  ({ calls, replies } = stubFetch());
});

afterEach(() => {
  vi.unstubAllGlobals();
});

const tenantId = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
const canvasId = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
const mutationsPath = `/api/tenants/${tenantId}/canvases/${canvasId}/objects/mutations`;

describe("deleteObject", () => {
  const input = {
    operationId: "operation-id-0003",
    lockSessionId: "pls-1",
    objectId: "obj-9",
  };

  it("posts a delete_object mutation under the lock session", async () => {
    replies.push(json(200, { revision: 10, object_id: "obj-9", z: 0 }));

    expect(await deleteObject("csrf", tenantId, canvasId, input)).toEqual({
      ok: true,
      value: { revision: 10, objectId: "obj-9", z: 0 },
    });
    expect(calls).toEqual([
      {
        method: "POST",
        path: mutationsPath,
        headers: { "X-CSRF-Token": "csrf", "Content-Type": "application/json" },
        body: {
          operation_id: "operation-id-0003",
          lock_session_id: "pls-1",
          type: "delete_object",
          mutation: { object_id: "obj-9" },
        },
        raw: undefined,
      },
    ]);
  });

  it("encodes the tenant and canvas IDs", async () => {
    replies.push(json(200, { revision: 10, object_id: "obj-9", z: 0 }));

    await deleteObject("csrf", "a/b", "c?d", input);

    expect(calls[0].path).toBe(
      "/api/tenants/a%2Fb/canvases/c%3Fd/objects/mutations",
    );
  });

  it.each([
    ["bad_request", 400],
    ["forbidden", 403],
    ["conflict", 409],
    ["not_lock_holder", 409],
    ["lock_session_gone", 410],
  ])("knows %s", async (code, status) => {
    replies.push(json(status, { error: code, object_id: "other" }));

    expect(await deleteObject("csrf", tenantId, canvasId, input)).toEqual({
      ok: false,
      error: code,
    });
  });

  it.each([
    json(500, { error: "internal" }),
    json(200, { revision: 10 }),
    "network-error" as const,
  ])("reports %o as unavailable", async (reply) => {
    replies.push(reply);

    expect(await deleteObject("csrf", tenantId, canvasId, input)).toEqual({
      ok: false,
      error: "unavailable",
    });
  });
});

// Client for the account, session, activation, deactivation, invitation,
// membership, member, canvas, object mutation, and media API (US-001,
// US-002, US-003, US-004, US-005, US-006, US-007, US-008, US-016). Responses are reduced to a closed set of outcomes;
// server text never reaches the UI.

import type { CanvasObject } from "../canvas/CanvasSurface";

export type { CanvasObject };

export interface Session {
  accountId: string;
  email: string;
  csrfToken: string;
  operator: boolean;
}

// A canvas read through the own-canvas route or the tenant route.
export interface Canvas {
  tenantId: string;
  canvasId: string;
  width: number;
  height: number;
  revision: number;
  objects: CanvasObject[];
}

export type OwnCanvas = Canvas;

export interface Dimensions {
  canvasId: string;
  width: number;
  height: number;
  revision: number;
}

export interface Activation {
  accountId: string;
  tenantId: string;
  canvasId: string;
  created: boolean;
}

export interface Deactivation {
  accountId: string;
  tenantId: string;
  canvasId: string;
  deactivated: boolean;
}

export interface Invitation {
  invitationId: string;
  createdAt: string;
  expiresAt: string;
}

export interface Revocation {
  invitationId: string;
  status: "revoked" | "accepted";
}

export interface Acceptance {
  tenantId: string;
  canvasId: string;
}

export interface Membership {
  tenantId: string;
  canvasId: string;
  role: "moderator";
}

// A moderator of the owner's tenant (US-006). acceptedAt is null when no
// accepted invitation records the acceptance.
export interface Member {
  accountId: string;
  email: string;
  acceptedAt: Date | null;
}

export interface MemberRevocation {
  tenantId: string;
  accountId: string;
}

// The aggregate storage accounting of a canvas (US-016). It never names an
// asset or the size of one.
export interface MediaUsage {
  quotaBytes: number;
  usedBytes: number;
  reservedBytes: number;
  availableBytes: number;
}

export interface UploadedMedia {
  assetId: string;
  kind: string;
  // The canvas object the upload created, when it created one (US-011).
  objectId?: string;
  usage: MediaUsage;
}

export interface MediaUpload {
  operationId: string;
  referenceId: string;
  file: File;
  replace?: boolean;
}

// The object a confirmed mutation changed or created (US-008).
export interface ObjectMutation {
  revision: number;
  objectId: string;
  z: number;
}

export interface TextCreation {
  operationId: string;
  content: string;
  size: number;
  x: number;
  y: number;
  width: number;
  height: number;
}

export interface TextEdit {
  operationId: string;
  // The lock session that holds the object's lock (US-020).
  lockSessionId: string;
  objectId: string;
  content: string;
  size: number;
}

// A move, resize, or rotation of an object under its lock (US-009).
export interface TransformEdit {
  operationId: string;
  // The lock session that holds the object's lock (US-020).
  lockSessionId: string;
  objectId: string;
  x: number;
  y: number;
  width: number;
  height: number;
  rotation: number;
}

export type ApiError =
  | "bad_request"
  | "unauthorized"
  | "forbidden"
  | "not_found"
  | "conflict"
  | "identity_taken"
  | "rate_limited"
  | "subscription_inactive"
  | "unavailable";

export type Result<T> = { ok: true; value: T } | { ok: false; error: ApiError };

// The media routes add their own closed codes (US-016).
export type MediaError =
  | ApiError
  | "length_required"
  | "quota_exceeded"
  | "media_rejected"
  | "upload_in_progress"
  | "reference_exists"
  | "upload_failed"
  | "media_unavailable";

// The object mutation route adds the lock codes (US-008).
export type MutationError = ApiError | "not_lock_holder" | "lock_session_gone";

export type MutationResult<T> =
  { ok: true; value: T } | { ok: false; error: MutationError };

// The closed rejection categories of media inspection.
export type MediaRejection =
  | "invalid_limits"
  | "unsupported_kind"
  | "invalid_metadata"
  | "input_too_large"
  | "dimensions_exceeded"
  | "duration_exceeded"
  | "frame_count_exceeded"
  | "stream_count_exceeded"
  | "type_mismatch"
  | "decode_failed"
  | "resources_exceeded";

// reason is set only on a media_rejected failure with a known category.
export type MediaResult<T> =
  | { ok: true; value: T }
  | { ok: false; error: MediaError; reason?: MediaRejection };

const knownErrors = new Set<ApiError>([
  "bad_request",
  "unauthorized",
  "forbidden",
  "not_found",
  "conflict",
  "identity_taken",
  "rate_limited",
  "subscription_inactive",
]);

const knownMediaErrors = new Set<MediaError>([
  ...knownErrors,
  "length_required",
  "quota_exceeded",
  "media_rejected",
  "upload_in_progress",
  "reference_exists",
  "upload_failed",
  "media_unavailable",
]);

const knownMutationErrors = new Set<MutationError>([
  ...knownErrors,
  "not_lock_holder",
  "lock_session_gone",
]);

const knownRejections = new Set<MediaRejection>([
  "invalid_limits",
  "unsupported_kind",
  "invalid_metadata",
  "input_too_large",
  "dimensions_exceeded",
  "duration_exceeded",
  "frame_count_exceeded",
  "stream_count_exceeded",
  "type_mismatch",
  "decode_failed",
  "resources_exceeded",
]);

// The image (US-011), video (US-012) and audio (US-014) types an upload may
// declare; any other file is sent undeclared and the server inspects its
// content alone.
const declaredMediaTypes = new Set([
  "image/png",
  "image/jpeg",
  "image/webp",
  "image/gif",
  "video/mp4",
  "audio/mpeg",
  "audio/wav",
]);

// Older names browsers give the approved audio formats, declared under the
// type the server accepts.
const mediaTypeAliases: Record<string, string> = {
  "audio/x-wav": "audio/wav",
  "audio/wave": "audio/wav",
  "audio/vnd.wave": "audio/wav",
  "audio/mp3": "audio/mpeg",
};

// A kind the server inspects by declared type: a file of another declared
// type of it is refused before it is sent.
const declaredKinds = ["image/", "video/", "audio/"];

// A raw answer: the body of a success, or the untrusted error code and
// reason of a failure. A network failure has neither.
type Answer =
  | { ok: true; value: unknown }
  | { ok: false; code?: unknown; reason?: unknown };

async function send(
  method: string,
  path: string,
  headers: Record<string, string>,
  body?: BodyInit,
): Promise<Answer> {
  let response: Response;
  try {
    response = await fetch(path, {
      method,
      credentials: "same-origin",
      cache: "no-store",
      headers,
      body,
    });
  } catch {
    return { ok: false };
  }
  if (response.status === 204) {
    return { ok: true, value: undefined };
  }
  let payload: unknown;
  try {
    payload = await response.json();
  } catch {
    payload = undefined;
  }
  if (response.ok) {
    return { ok: true, value: payload };
  }
  const { error, reason } =
    typeof payload === "object" && payload !== null
      ? (payload as Record<string, unknown>)
      : {};
  return { ok: false, code: error, reason };
}

async function call(
  method: string,
  path: string,
  body?: unknown,
  headers: Record<string, string> = {},
): Promise<Result<unknown>> {
  const answer =
    body === undefined
      ? await send(method, path, headers)
      : await send(
          method,
          path,
          { ...headers, "Content-Type": "application/json" },
          JSON.stringify(body),
        );
  if (answer.ok) return answer;
  return {
    ok: false,
    error: knownErrors.has(answer.code as ApiError)
      ? (answer.code as ApiError)
      : "unavailable",
  };
}

async function mutationCall(
  path: string,
  body: unknown,
  csrfToken: string,
): Promise<MutationResult<unknown>> {
  const answer = await send(
    "POST",
    path,
    { "X-CSRF-Token": csrfToken, "Content-Type": "application/json" },
    JSON.stringify(body),
  );
  if (answer.ok) return answer;
  return {
    ok: false,
    error: knownMutationErrors.has(answer.code as MutationError)
      ? (answer.code as MutationError)
      : "unavailable",
  };
}

async function mediaCall(
  method: string,
  path: string,
  headers: Record<string, string> = {},
  body?: BodyInit,
): Promise<MediaResult<unknown>> {
  const answer = await send(method, path, headers, body);
  if (answer.ok) return answer;
  const error = knownMediaErrors.has(answer.code as MediaError)
    ? (answer.code as MediaError)
    : "unavailable";
  return error === "media_rejected" &&
    knownRejections.has(answer.reason as MediaRejection)
    ? { ok: false, error, reason: answer.reason as MediaRejection }
    : { ok: false, error };
}

function toSession(value: unknown): Result<Session> {
  if (typeof value === "object" && value !== null) {
    const { account_id, email, csrf_token, operator } = value as Record<
      string,
      unknown
    >;
    if (
      typeof account_id === "string" &&
      typeof email === "string" &&
      typeof csrf_token === "string" &&
      typeof operator === "boolean"
    ) {
      return {
        ok: true,
        value: {
          accountId: account_id,
          email,
          csrfToken: csrf_token,
          operator,
        },
      };
    }
  }
  return { ok: false, error: "unavailable" };
}

export async function getSession(): Promise<Result<Session>> {
  const result = await call("GET", "/api/session");
  return result.ok ? toSession(result.value) : result;
}

export async function signIn(
  email: string,
  password: string,
): Promise<Result<Session>> {
  const result = await call("POST", "/api/sessions", { email, password });
  return result.ok ? toSession(result.value) : result;
}

export async function register(
  operationId: string,
  email: string,
  password: string,
): Promise<Result<undefined>> {
  const result = await call("POST", "/api/accounts", {
    operation_id: operationId,
    email,
    password,
  });
  return result.ok ? { ok: true, value: undefined } : result;
}

export async function signOut(csrfToken: string): Promise<Result<undefined>> {
  const result = await call("DELETE", "/api/session", undefined, {
    "X-CSRF-Token": csrfToken,
  });
  return result.ok ? { ok: true, value: undefined } : result;
}

function toCanvasObject(value: unknown): CanvasObject | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const { id, kind, content, x, y, width, height, rotation, z, size, aspect } =
    value as Record<string, unknown>;
  const kept = aspect === undefined ? undefined : toAspect(aspect);
  if (aspect !== undefined && kept === undefined) return undefined;
  if (
    typeof id === "string" &&
    typeof kind === "string" &&
    typeof content === "string" &&
    Number.isInteger(x) &&
    Number.isInteger(y) &&
    Number.isInteger(width) &&
    Number.isInteger(height) &&
    typeof rotation === "number" &&
    Number.isFinite(rotation) &&
    Number.isInteger(z) &&
    // Only a text object has a size (US-008).
    (size === undefined || Number.isInteger(size))
  ) {
    const object: CanvasObject = {
      id,
      kind,
      content,
      x: x as number,
      y: y as number,
      width: width as number,
      height: height as number,
      rotation,
      z: z as number,
    };
    if (size !== undefined) object.size = size as number;
    if (kept !== undefined) object.aspect = kept;
    return object;
  }
  return undefined;
}

// Only an image or video object has an aspect, of positive whole sides.
function toAspect(value: unknown): CanvasObject["aspect"] {
  if (typeof value !== "object" || value === null) return undefined;
  const { width, height } = value as Record<string, unknown>;
  if (
    Number.isInteger(width) &&
    Number.isInteger(height) &&
    (width as number) > 0 &&
    (height as number) > 0
  ) {
    return { width: width as number, height: height as number };
  }
  return undefined;
}

// Reads the canvas fields shared by both canvas routes; the tenant route
// answers no tenant_id, so the caller supplies the tenant it asked for.
function toCanvas(value: unknown, tenantId: string): Canvas | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const { canvas_id, width, height, revision, objects } = value as Record<
    string,
    unknown
  >;
  if (
    typeof canvas_id === "string" &&
    Number.isInteger(width) &&
    Number.isInteger(height) &&
    Number.isInteger(revision) &&
    Array.isArray(objects)
  ) {
    const parsed = objects.map(toCanvasObject);
    if (
      parsed.every((object): object is CanvasObject => object !== undefined)
    ) {
      return {
        tenantId,
        canvasId: canvas_id,
        width: width as number,
        height: height as number,
        revision: revision as number,
        objects: parsed,
      };
    }
  }
  return undefined;
}

export async function getOwnCanvas(): Promise<Result<OwnCanvas>> {
  const result = await call("GET", "/api/canvas");
  if (!result.ok) return result;
  if (typeof result.value === "object" && result.value !== null) {
    const { tenant_id } = result.value as Record<string, unknown>;
    const canvas =
      typeof tenant_id === "string"
        ? toCanvas(result.value, tenant_id)
        : undefined;
    if (canvas) return { ok: true, value: canvas };
  }
  return { ok: false, error: "unavailable" };
}

// Reads a canvas the account may view through its membership (US-005).
export async function getTenantCanvas(
  tenantId: string,
  canvasId: string,
): Promise<Result<Canvas>> {
  const result = await call(
    "GET",
    `/api/tenants/${encodeURIComponent(tenantId)}/canvases/${encodeURIComponent(canvasId)}`,
  );
  if (!result.ok) return result;
  const canvas = toCanvas(result.value, tenantId);
  return canvas?.canvasId === canvasId
    ? { ok: true, value: canvas }
    : { ok: false, error: "unavailable" };
}

export async function setDimensions(
  csrfToken: string,
  tenantId: string,
  canvasId: string,
  operationId: string,
  width: number,
  height: number,
): Promise<Result<Dimensions>> {
  const result = await call(
    "PUT",
    `/api/tenants/${encodeURIComponent(tenantId)}/canvases/${encodeURIComponent(canvasId)}/dimensions`,
    { operation_id: operationId, width, height },
    { "X-CSRF-Token": csrfToken },
  );
  if (!result.ok) return result;
  if (typeof result.value === "object" && result.value !== null) {
    const {
      canvas_id,
      width: confirmedWidth,
      height: confirmedHeight,
      revision,
    } = result.value as Record<string, unknown>;
    if (
      typeof canvas_id === "string" &&
      Number.isInteger(confirmedWidth) &&
      Number.isInteger(confirmedHeight) &&
      Number.isInteger(revision)
    ) {
      return {
        ok: true,
        value: {
          canvasId: canvas_id,
          width: confirmedWidth as number,
          height: confirmedHeight as number,
          revision: revision as number,
        },
      };
    }
  }
  return { ok: false, error: "unavailable" };
}

function mutationsPath(tenantId: string, canvasId: string): string {
  return `/api/tenants/${encodeURIComponent(tenantId)}/canvases/${encodeURIComponent(canvasId)}/objects/mutations`;
}

function toObjectMutation(
  result: MutationResult<unknown>,
): MutationResult<ObjectMutation> {
  if (!result.ok) return result;
  if (typeof result.value === "object" && result.value !== null) {
    const { revision, object_id, z } = result.value as Record<string, unknown>;
    if (
      Number.isInteger(revision) &&
      typeof object_id === "string" &&
      object_id !== "" &&
      Number.isInteger(z)
    ) {
      return {
        ok: true,
        value: {
          revision: revision as number,
          objectId: object_id,
          z: z as number,
        },
      };
    }
  }
  return { ok: false, error: "unavailable" };
}

// Creates a text object above every other object; it needs no lock.
export async function createText(
  csrfToken: string,
  tenantId: string,
  canvasId: string,
  text: TextCreation,
): Promise<MutationResult<ObjectMutation>> {
  const { operationId, content, size, x, y, width, height } = text;
  return toObjectMutation(
    await mutationCall(
      mutationsPath(tenantId, canvasId),
      {
        operation_id: operationId,
        type: "create_text",
        mutation: { content, size, x, y, width, height },
      },
      csrfToken,
    ),
  );
}

// Replaces the content and size of a text object under its lock.
export async function setText(
  csrfToken: string,
  tenantId: string,
  canvasId: string,
  edit: TextEdit,
): Promise<MutationResult<ObjectMutation>> {
  const { operationId, lockSessionId, objectId, content, size } = edit;
  return toObjectMutation(
    await mutationCall(
      mutationsPath(tenantId, canvasId),
      {
        operation_id: operationId,
        lock_session_id: lockSessionId,
        type: "set_text",
        mutation: { object_id: objectId, content, size },
      },
      csrfToken,
    ),
  );
}

// Moves, resizes, and rotates an object under its lock; the server puts it
// on top (US-009).
export async function setTransform(
  csrfToken: string,
  tenantId: string,
  canvasId: string,
  edit: TransformEdit,
): Promise<MutationResult<ObjectMutation>> {
  const {
    operationId,
    lockSessionId,
    objectId,
    x,
    y,
    width,
    height,
    rotation,
  } = edit;
  return toObjectMutation(
    await mutationCall(
      mutationsPath(tenantId, canvasId),
      {
        operation_id: operationId,
        lock_session_id: lockSessionId,
        type: "set_transform",
        mutation: { object_id: objectId, x, y, width, height, rotation },
      },
      csrfToken,
    ),
  );
}

export async function activate(
  csrfToken: string,
  operationId: string,
  email: string,
): Promise<Result<Activation>> {
  const result = await call(
    "POST",
    "/api/activations",
    { operation_id: operationId, email },
    { "X-CSRF-Token": csrfToken },
  );
  if (!result.ok) return result;
  if (typeof result.value === "object" && result.value !== null) {
    const { account_id, tenant_id, canvas_id, created } =
      result.value as Record<string, unknown>;
    if (
      typeof account_id === "string" &&
      typeof tenant_id === "string" &&
      typeof canvas_id === "string" &&
      typeof created === "boolean"
    ) {
      return {
        ok: true,
        value: {
          accountId: account_id,
          tenantId: tenant_id,
          canvasId: canvas_id,
          created,
        },
      };
    }
  }
  return { ok: false, error: "unavailable" };
}

export async function deactivate(
  csrfToken: string,
  operationId: string,
  email: string,
): Promise<Result<Deactivation>> {
  const result = await call(
    "POST",
    "/api/deactivations",
    { operation_id: operationId, email },
    { "X-CSRF-Token": csrfToken },
  );
  if (!result.ok) return result;
  if (typeof result.value === "object" && result.value !== null) {
    const { account_id, tenant_id, canvas_id, deactivated } =
      result.value as Record<string, unknown>;
    if (
      typeof account_id === "string" &&
      typeof tenant_id === "string" &&
      typeof canvas_id === "string" &&
      typeof deactivated === "boolean"
    ) {
      return {
        ok: true,
        value: {
          accountId: account_id,
          tenantId: tenant_id,
          canvasId: canvas_id,
          deactivated,
        },
      };
    }
  }
  return { ok: false, error: "unavailable" };
}

// An invitation token is pci_ followed by 256 random bits in unpadded
// base64url (43 characters). It is generated here so a retried creation
// carries the same token; the server stores only its hash.
export function generateInvitationToken(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(32));
  const base64 = btoa(String.fromCharCode(...bytes));
  return `pci_${base64.replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "")}`;
}

const invitationIdPattern = /^[0-9a-f]{32}$/;

function isTimestamp(value: unknown): value is string {
  return typeof value === "string" && !Number.isNaN(Date.parse(value));
}

function toInvitation(value: unknown): Invitation | undefined {
  if (typeof value === "object" && value !== null) {
    const { invitation_id, created_at, expires_at } = value as Record<
      string,
      unknown
    >;
    if (
      typeof invitation_id === "string" &&
      invitationIdPattern.test(invitation_id) &&
      isTimestamp(created_at) &&
      isTimestamp(expires_at)
    ) {
      return {
        invitationId: invitation_id,
        createdAt: created_at,
        expiresAt: expires_at,
      };
    }
  }
  return undefined;
}

// The token travels only in the JSON body, never in the URL.
export async function createInvitation(
  csrfToken: string,
  operationId: string,
  token: string,
): Promise<Result<Invitation>> {
  const result = await call(
    "POST",
    "/api/invitations",
    { operation_id: operationId, token },
    { "X-CSRF-Token": csrfToken },
  );
  if (!result.ok) return result;
  const invitation = toInvitation(result.value);
  return invitation
    ? { ok: true, value: invitation }
    : { ok: false, error: "unavailable" };
}

export async function listInvitations(): Promise<Result<Invitation[]>> {
  const result = await call("GET", "/api/invitations");
  if (!result.ok) return result;
  if (typeof result.value === "object" && result.value !== null) {
    const { invitations } = result.value as Record<string, unknown>;
    if (Array.isArray(invitations)) {
      const parsed = invitations.map(toInvitation);
      if (parsed.every((invitation) => invitation !== undefined)) {
        return { ok: true, value: parsed };
      }
    }
  }
  return { ok: false, error: "unavailable" };
}

export async function revokeInvitation(
  csrfToken: string,
  operationId: string,
  invitationId: string,
): Promise<Result<Revocation>> {
  const result = await call(
    "POST",
    `/api/invitations/${encodeURIComponent(invitationId)}/revoke`,
    { operation_id: operationId },
    { "X-CSRF-Token": csrfToken },
  );
  if (!result.ok) return result;
  if (typeof result.value === "object" && result.value !== null) {
    const { invitation_id, status } = result.value as Record<string, unknown>;
    if (
      typeof invitation_id === "string" &&
      invitationIdPattern.test(invitation_id) &&
      (status === "revoked" || status === "accepted")
    ) {
      return { ok: true, value: { invitationId: invitation_id, status } };
    }
  }
  return { ok: false, error: "unavailable" };
}

// Tenant and canvas IDs are 128-bit hex values; anything else is rejected
// before it can reach a URL path.
const resourceIdPattern = /^[0-9a-f]{32}$/;

function isResourceId(value: unknown): value is string {
  return typeof value === "string" && resourceIdPattern.test(value);
}

// The token travels only in the JSON body, never in the URL.
export async function acceptInvitation(
  csrfToken: string,
  operationId: string,
  token: string,
): Promise<Result<Acceptance>> {
  const result = await call(
    "POST",
    "/api/invitations/accept",
    { operation_id: operationId, token },
    { "X-CSRF-Token": csrfToken },
  );
  if (!result.ok) return result;
  if (typeof result.value === "object" && result.value !== null) {
    const { tenant_id, canvas_id } = result.value as Record<string, unknown>;
    if (isResourceId(tenant_id) && isResourceId(canvas_id)) {
      return { ok: true, value: { tenantId: tenant_id, canvasId: canvas_id } };
    }
  }
  return { ok: false, error: "unavailable" };
}

function toMembership(value: unknown): Membership | undefined {
  if (typeof value === "object" && value !== null) {
    const { tenant_id, canvas_id, role } = value as Record<string, unknown>;
    if (
      isResourceId(tenant_id) &&
      isResourceId(canvas_id) &&
      role === "moderator"
    ) {
      return { tenantId: tenant_id, canvasId: canvas_id, role };
    }
  }
  return undefined;
}

const rfc3339Pattern =
  /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/;

function toInstant(value: unknown): Date | undefined {
  if (typeof value !== "string" || !rfc3339Pattern.test(value)) {
    return undefined;
  }
  const instant = new Date(value);
  return Number.isNaN(instant.getTime()) ? undefined : instant;
}

function toMember(value: unknown): Member | undefined {
  if (typeof value === "object" && value !== null) {
    const { account_id, email, accepted_at } = value as Record<string, unknown>;
    const acceptedAt = accepted_at === null ? null : toInstant(accepted_at);
    if (
      isResourceId(account_id) &&
      typeof email === "string" &&
      email !== "" &&
      acceptedAt !== undefined
    ) {
      return { accountId: account_id, email, acceptedAt };
    }
  }
  return undefined;
}

// The moderators of the signed-in owner's tenant, with their email.
export async function listMembers(): Promise<Result<Member[]>> {
  const result = await call("GET", "/api/members");
  if (!result.ok) return result;
  if (typeof result.value === "object" && result.value !== null) {
    const { members } = result.value as Record<string, unknown>;
    if (Array.isArray(members)) {
      const parsed = members.map(toMember);
      if (parsed.every((member) => member !== undefined)) {
        return { ok: true, value: parsed };
      }
    }
  }
  return { ok: false, error: "unavailable" };
}

export async function revokeMember(
  csrfToken: string,
  operationId: string,
  accountId: string,
): Promise<Result<MemberRevocation>> {
  if (!isResourceId(accountId)) return { ok: false, error: "bad_request" };
  const result = await call(
    "POST",
    `/api/members/${accountId}/revoke`,
    { operation_id: operationId },
    { "X-CSRF-Token": csrfToken },
  );
  if (!result.ok) return result;
  if (typeof result.value === "object" && result.value !== null) {
    const { tenant_id, account_id } = result.value as Record<string, unknown>;
    if (isResourceId(tenant_id) && account_id === accountId) {
      return { ok: true, value: { tenantId: tenant_id, accountId } };
    }
  }
  return { ok: false, error: "unavailable" };
}

function isByteCount(value: unknown): value is number {
  return Number.isSafeInteger(value) && (value as number) >= 0;
}

function toMediaUsage(value: unknown): MediaUsage | undefined {
  if (typeof value === "object" && value !== null) {
    const { quota_bytes, used_bytes, reserved_bytes, available_bytes } =
      value as Record<string, unknown>;
    if (
      isByteCount(quota_bytes) &&
      isByteCount(used_bytes) &&
      isByteCount(reserved_bytes) &&
      isByteCount(available_bytes)
    ) {
      return {
        quotaBytes: quota_bytes,
        usedBytes: used_bytes,
        reservedBytes: reserved_bytes,
        availableBytes: available_bytes,
      };
    }
  }
  return undefined;
}

export async function listMemberships(): Promise<Result<Membership[]>> {
  const result = await call("GET", "/api/memberships");
  if (!result.ok) return result;
  if (typeof result.value === "object" && result.value !== null) {
    const { memberships } = result.value as Record<string, unknown>;
    if (Array.isArray(memberships)) {
      const parsed = memberships.map(toMembership);
      if (parsed.every((membership) => membership !== undefined)) {
        return { ok: true, value: parsed };
      }
    }
  }
  return { ok: false, error: "unavailable" };
}

function mediaPath(tenantId: string, canvasId: string, route: string): string {
  return `/api/tenants/${encodeURIComponent(tenantId)}/canvases/${encodeURIComponent(canvasId)}/media/${route}`;
}

export async function getMediaUsage(
  tenantId: string,
  canvasId: string,
): Promise<MediaResult<MediaUsage>> {
  const result = await mediaCall("GET", mediaPath(tenantId, canvasId, "usage"));
  if (!result.ok) return result;
  const usage = toMediaUsage(result.value);
  return usage
    ? { ok: true, value: usage }
    : { ok: false, error: "unavailable" };
}

// The URL that serves the content of a media reference of a canvas, or
// undefined for a reference that cannot name one path segment.
export function mediaContentUrl(
  tenantId: string,
  canvasId: string,
  referenceId: string,
): string | undefined {
  if (referenceId === "" || referenceId === "." || referenceId === "..") {
    return undefined;
  }
  return mediaPath(
    tenantId,
    canvasId,
    `references/${encodeURIComponent(referenceId)}/content`,
  );
}

// The file travels as the raw request body; the browser sets its exact
// Content-Length, which the server reserves as the declared size. A
// supported image, MP4 video, or MP3 or WAV audio declares its type, which
// the server checks against the inspected content; another image (SVG),
// video (WebM) or audio (FLAC) type is refused here with the reason the
// server would give, and the server stays the authority.
export async function uploadMedia(
  csrfToken: string,
  tenantId: string,
  canvasId: string,
  upload: MediaUpload,
): Promise<MediaResult<UploadedMedia>> {
  const given = upload.file.type.toLowerCase();
  const type = mediaTypeAliases[given] ?? given;
  const declared = declaredMediaTypes.has(type);
  if (!declared && declaredKinds.some((kind) => type.startsWith(kind))) {
    return { ok: false, error: "media_rejected", reason: "unsupported_kind" };
  }
  const query = new URLSearchParams({
    operation_id: upload.operationId,
    reference_id: upload.referenceId,
  });
  if (upload.replace) query.set("replace", "true");
  const result = await mediaCall(
    "POST",
    `${mediaPath(tenantId, canvasId, "uploads")}?${query.toString()}`,
    {
      "X-CSRF-Token": csrfToken,
      "Content-Type": declared ? type : "application/octet-stream",
    },
    upload.file,
  );
  if (!result.ok) return result;
  if (typeof result.value === "object" && result.value !== null) {
    const { asset_id, kind, object_id, usage } = result.value as Record<
      string,
      unknown
    >;
    const parsed = toMediaUsage(usage);
    // An upload that created no object answers without an object ID.
    const noObject =
      object_id === undefined || object_id === null || object_id === "";
    if (
      typeof asset_id === "string" &&
      typeof kind === "string" &&
      parsed &&
      (noObject || typeof object_id === "string")
    ) {
      const value: UploadedMedia = { assetId: asset_id, kind, usage: parsed };
      if (typeof object_id === "string" && object_id !== "") {
        value.objectId = object_id;
      }
      return { ok: true, value };
    }
  }
  return { ok: false, error: "unavailable" };
}

// The object a delete removes, under the lock session that holds its lock
// (US-010).
export interface ObjectDeletion {
  operationId: string;
  lockSessionId: string;
  objectId: string;
}

// Deletes an object permanently under its lock; nothing restores it.
export async function deleteObject(
  csrfToken: string,
  tenantId: string,
  canvasId: string,
  deletion: ObjectDeletion,
): Promise<MutationResult<ObjectMutation>> {
  const { operationId, lockSessionId, objectId } = deletion;
  return toObjectMutation(
    await mutationCall(
      mutationsPath(tenantId, canvasId),
      {
        operation_id: operationId,
        lock_session_id: lockSessionId,
        type: "delete_object",
        mutation: { object_id: objectId },
      },
      csrfToken,
    ),
  );
}

// US-008 end to end: text objects over the real server and PostgreSQL. The
// owner creates text at the inclusive limits with the fixed style, invalid
// text is refused before any request, a selection takes no lock while an
// edit does, edits persist across a reload, a moderator is denied while the
// owner edits, a closed session's lock ends with its lease (US-020), and
// another streamer can neither read nor edit the canvas. The private OBS
// URL is US-021, so the overlay side of S11 is not covered here.

import { spawnSync } from "node:child_process";
import { randomBytes } from "node:crypto";
import path from "node:path";

import { expect, test } from "@playwright/test";

const password = `e2e-password-${randomBytes(6).toString("hex")}`;
const backendRoot = path.resolve(import.meta.dirname, "../../../backend");
const editorOrigin = "http://localhost:4176";

const emptyMessage = "Text cannot be empty or only spaces.";
const contentMessage = "Text must be at most 500 characters.";
const sizeMessage = "Size must be a whole number from 12 to 200.";

function uniqueEmail(label) {
  return `${label}-${randomBytes(6).toString("hex")}@example.com`;
}

// Grants the operator role from the host, as an administrator would.
function grantOperator(email) {
  const result = spawnSync(
    "go",
    ["run", "./cmd/server", "grant-operator", email],
    {
      cwd: backendRoot,
      encoding: "utf8",
      env: {
        ...process.env,
        PEPICANVAS_DATABASE_URL: process.env.PEPICANVAS_E2E_DATABASE_URL,
      },
    },
  );
  expect(result.status, result.stderr).toBe(0);
}

// Records the origin of every request a context sends, so the test can
// prove the font and everything else come from the server's own origin.
function recordOrigins(context, origins) {
  context.on("request", (request) => {
    const url = new URL(request.url());
    if (url.protocol === "http:" || url.protocol === "https:") {
      origins.add(url.origin);
    }
  });
}

// Records the method and path of every request a page sends.
function recordRequests(page, sent) {
  page.on("request", (request) => {
    sent.push({
      method: request.method(),
      pathname: new URL(request.url()).pathname,
    });
  });
}

function mutations(sent) {
  return sent.filter(
    ({ method, pathname }) =>
      method === "POST" && pathname.endsWith("/objects/mutations"),
  );
}

// Lock requests other than the holders' list, which the editor polls.
function lockChanges(sent) {
  return sent.filter(
    ({ method, pathname }) => method !== "GET" && pathname.includes("/locks"),
  );
}

async function openEditor(page) {
  await page.goto("/editor/");
  await expect(
    page.getByRole("heading", { level: 1, name: "PepiCanvas editor" }),
  ).toBeVisible();
}

async function register(page, email) {
  await page.getByRole("button", { name: "Create an account" }).click();
  await page.getByLabel("Email", { exact: true }).fill(email);
  await page.getByLabel("Password").fill(password);
  await page.getByRole("button", { name: "Create account" }).click();
  await expect(page.getByRole("status")).toHaveText(
    "Account created. You can sign in now.",
  );
}

async function signIn(page, email) {
  await page.getByLabel("Email", { exact: true }).fill(email);
  await page.getByLabel("Password").fill(password);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByText(`Signed in as ${email}`)).toBeVisible();
}

// Signs in an account in its own browser context, so sessions stay apart.
async function signedIn(browser, email, origins, sent = []) {
  const context = await browser.newContext();
  recordOrigins(context, origins);
  const page = await context.newPage();
  recordRequests(page, sent);
  await openEditor(page);
  await signIn(page, email);
  return { context, page, sent };
}

async function activate(page, email) {
  const panel = page.getByRole("region", { name: "Manage streamers" });
  await panel.getByLabel("Streamer email").fill(email);
  await panel.getByRole("button", { name: "Activate", exact: true }).click();
  await expect(panel.getByRole("status")).toHaveText("Streamer activated.");
}

function ownRegion(page) {
  return page.getByRole("region", { name: "Your canvas" });
}

function moderatedArticle(page) {
  return page
    .getByRole("region", { name: "Canvases you moderate" })
    .getByRole("article", { name: "Moderated canvas" });
}

async function ownCanvas(page) {
  const response = await page.request.get("/api/canvas");
  expect(response.status()).toBe(200);
  return response.json();
}

function textObjects(canvas) {
  return canvas.objects.filter(({ kind }) => kind === "text");
}

async function renderedTexts(scope) {
  return scope.locator("[data-text]").evaluateAll((elements) =>
    elements.map((element) => {
      const style = getComputedStyle(element);
      return {
        content: element.textContent,
        fontFamily: style.fontFamily,
        fontWeight: style.fontWeight,
        color: style.color,
        backgroundColor: style.backgroundColor,
        textAlign: style.textAlign,
        fontSize: style.fontSize,
        whiteSpace: style.whiteSpace,
      };
    }),
  );
}

// The style of the one rendered text showing exactly content, waiting for
// it to appear.
async function renderedText(scope, content) {
  let found = [];
  await expect
    .poll(
      async () => {
        found = (await renderedTexts(scope)).filter(
          (text) => text.content === content,
        );
        return found.length;
      },
      { message: `one rendered text with ${JSON.stringify(content)}` },
    )
    .toBe(1);
  return found[0];
}

function expectFixedStyle(rendered, size) {
  expect(rendered.fontFamily).toContain("Inter");
  expect(rendered.fontWeight).toBe("700");
  expect(rendered.color).toBe("rgb(255, 255, 255)");
  expect(rendered.backgroundColor).toBe("rgba(0, 0, 0, 0)");
  expect(rendered.textAlign).toBe("left");
  expect(rendered.fontSize).toBe(`${size}px`);
  expect(rendered.whiteSpace).toBe("pre-wrap");
}

// Selects the text object showing content by clicking its box. Text boxes
// may overlap, so the click is dispatched on the box itself.
async function select(scope, content) {
  const boxes = scope.locator("[data-kind='text']");
  const count = await boxes.count();
  for (let index = 0; index < count; index++) {
    const box = boxes.nth(index);
    if ((await box.locator("[data-text]").textContent()) === content) {
      await box.dispatchEvent("click");
      return;
    }
  }
  throw new Error(`no text object shows ${JSON.stringify(content)}`);
}

async function addText(scope, content, size) {
  const form = scope.getByRole("form", { name: "Add text" });
  await form.getByLabel("Text").fill(content);
  await form.getByLabel("Size").fill(String(size));
  await form.getByRole("button", { name: "Add text" }).click();
}

function editForm(scope) {
  return scope.getByRole("form", { name: "Edit text" });
}

async function lockList(page, canvas) {
  const response = await page.request.get(
    `/api/tenants/${canvas.tenant_id}/canvases/${canvas.canvas_id}/locks`,
  );
  expect(response.status()).toBe(200);
  return (await response.json()).locks;
}

test("text objects keep their fixed style, rules, lock, and tenant", async ({
  browser,
  page,
}) => {
  test.setTimeout(120_000);
  const operator = uniqueEmail("olga");
  const alice = uniqueEmail("alice");
  const bob = uniqueEmail("bob");
  const carol = uniqueEmail("carol");
  const origins = new Set();
  recordOrigins(page.context(), origins);

  await openEditor(page);
  for (const email of [operator, alice, bob, carol]) {
    await register(page, email);
  }
  grantOperator(operator);
  const op = await signedIn(browser, operator, origins);
  await activate(op.page, alice);
  await activate(op.page, carol);

  const a = await signedIn(browser, alice, origins);
  const own = ownRegion(a.page);
  await expect(own.locator("[data-canvas-surface]")).toHaveCount(1);

  // S1, S4: multiline text at size 12 and 500 characters at size 200 are
  // created with the fixed style.
  const small = "First line\n  indented second line\n\nfourth line";
  const long = `${"x".repeat(49)}\n`.repeat(9) + "y".repeat(50);
  expect(Array.from(long)).toHaveLength(500);
  await addText(own, small, 12);
  await expect(own.getByRole("status")).toHaveText("Text added.");
  await expect(own.locator("[data-text]")).toHaveCount(1);
  await addText(own, long, 200);
  await expect(own.getByRole("status")).toHaveText("Text added.");
  await expect(own.locator("[data-text]")).toHaveCount(2);
  expectFixedStyle(await renderedText(own, small), 12);
  expectFixedStyle(await renderedText(own, long), 200);
  const created = await ownCanvas(a.page);
  expect(
    textObjects(created).map(({ content, size }) => ({ content, size })),
  ).toEqual([
    { content: small, size: 12 },
    { content: long, size: 200 },
  ]);

  // S1: Inter 700 is loaded from the editor's own build.
  const font = await a.page.evaluate(async () => {
    await document.fonts.ready;
    const loaded = await document.fonts.load("700 16px Inter");
    return {
      check: document.fonts.check("700 16px Inter"),
      loaded: loaded.length,
      faces: [...document.fonts]
        .filter(
          (face) =>
            face.family.replaceAll('"', "") === "Inter" &&
            face.status === "loaded",
        )
        .map((face) => face.weight),
    };
  });
  expect(font.check).toBe(true);
  expect(font.loaded).toBeGreaterThan(0);
  expect(font.faces.length).toBeGreaterThan(0);
  expect(new Set(font.faces)).toEqual(new Set(["700"]));

  // S5: invalid text sends no mutation and changes nothing.
  const before = mutations(a.sent).length;
  const addForm = own.getByRole("form", { name: "Add text" });
  const cases = [
    { content: "z".repeat(501), size: 48, message: contentMessage },
    { content: "", size: 48, message: emptyMessage },
    { content: "   ", size: 48, message: emptyMessage },
    { content: " \n\n \t\n", size: 48, message: emptyMessage },
    { content: "valid", size: 11, message: sizeMessage },
    { content: "valid", size: 201, message: sizeMessage },
    { content: "valid", size: "12.5", message: sizeMessage },
  ];
  for (const { content, size, message } of cases) {
    await addText(own, content, size);
    await expect(own.getByRole("alert")).toHaveText(message);
    await expect(addForm.getByLabel("Text")).toHaveValue(content);
  }
  expect(mutations(a.sent).length).toBe(before);
  await expect(own.locator("[data-text]")).toHaveCount(2);
  expect(await ownCanvas(a.page)).toEqual(created);
  await addForm.getByLabel("Text").fill("");

  // S7: selecting a text object takes no lock.
  const selectedLocks = lockChanges(a.sent).length;
  await select(own, small);
  const editButton = own.getByRole("button", { name: "Edit selected text" });
  await expect(editButton).toBeVisible();
  // Longer than the holders' poll, so a lock request would have been sent.
  await a.page.waitForTimeout(2500);
  expect(lockChanges(a.sent).length).toBe(selectedLocks);
  expect(await lockList(a.page, created)).toEqual([]);

  // S6, S7: editing takes the lock; the saved content, line breaks, and
  // size persist across a reload.
  await editButton.click();
  await expect(editForm(own)).toBeVisible();
  const acquired = lockChanges(a.sent).map(({ pathname }) =>
    pathname.split("/").pop(),
  );
  expect(acquired).toContain("sessions");
  expect(acquired).toContain("acquire");
  await expect(own.getByRole("list", { name: "Locked objects" })).toHaveText(
    "Locked by you",
  );
  const edited = "Edited line\n\n   third line kept\nlast";
  await editForm(own).getByLabel("Text").fill(edited);
  await editForm(own).getByLabel("Size").fill("64");
  await editForm(own).getByRole("button", { name: "Save" }).click();
  await expect(own.getByRole("status")).toHaveText("Text saved.");
  await expect(editForm(own)).toHaveCount(0);
  await a.page.reload();
  await expect(own.locator("[data-text]")).toHaveCount(2);
  expectFixedStyle(await renderedText(own, edited), 64);
  const textId = textObjects(created).find(
    ({ content }) => content === small,
  ).id;
  const saved = await ownCanvas(a.page);
  expect(saved.objects.find(({ id }) => id === textId)).toMatchObject({
    content: edited,
    size: 64,
  });
  await expect.poll(() => lockList(a.page, saved)).toEqual([]);

  // A moderator joins through an invitation link.
  const invitations = a.page.getByRole("region", { name: "Invite moderators" });
  await invitations
    .getByRole("button", { name: "Create invitation link" })
    .click();
  const link = await invitations.getByLabel("Invitation link").inputValue();
  const bContext = await browser.newContext();
  recordOrigins(bContext, origins);
  const b = { context: bContext, page: await bContext.newPage(), sent: [] };
  recordRequests(b.page, b.sent);
  await b.page.goto(link);
  await signIn(b.page, bob);
  await b.page.getByRole("button", { name: "Accept invitation" }).click();
  await expect(
    b.page.getByText("You are now a moderator of this canvas."),
  ).toBeVisible();
  const moderated = moderatedArticle(b.page);
  await expect(moderated.locator("[data-text]")).toHaveCount(2);
  await renderedText(moderated, edited);

  // S7: while the owner edits, the moderator is denied, naming the owner.
  await select(own, edited);
  await own.getByRole("button", { name: "Edit selected text" }).click();
  await expect(editForm(own)).toBeVisible();
  await select(moderated, edited);
  await moderated.getByRole("button", { name: "Edit selected text" }).click();
  await expect(moderated.getByRole("alert")).toHaveText(
    `${alice} is editing this text.`,
  );
  await expect(editForm(moderated)).toHaveCount(0);
  const ownerSaved = "Owner saved\nwhile holding";
  await editForm(own).getByLabel("Text").fill(ownerSaved);
  await editForm(own).getByRole("button", { name: "Save" }).click();
  await expect(own.getByRole("status")).toHaveText("Text saved.");
  await expect.poll(() => lockList(a.page, saved)).toEqual([]);

  // Once the owner saved, the moderator edits the confirmed text.
  await moderated.getByRole("button", { name: "Refresh canvas" }).click();
  await renderedText(moderated, ownerSaved);
  await select(moderated, ownerSaved);
  await moderated.getByRole("button", { name: "Edit selected text" }).click();
  await expect(editForm(moderated)).toBeVisible();
  await expect(editForm(moderated).getByLabel("Text")).toHaveValue(ownerSaved);
  const moderatorSaved = "Moderator saved\nthis";
  await editForm(moderated).getByLabel("Text").fill(moderatorSaved);
  await editForm(moderated).getByLabel("Size").fill("30");
  await editForm(moderated).getByRole("button", { name: "Save" }).click();
  await expect(moderated.getByRole("status")).toHaveText("Text saved.");
  await expect.poll(() => lockList(a.page, saved)).toEqual([]);

  // S8: the moderator starts editing and disconnects without saving. The
  // lock is held until its lease ends, then the owner can take it, and the
  // last confirmed value is kept.
  await select(moderated, moderatorSaved);
  await moderated.getByRole("button", { name: "Edit selected text" }).click();
  await expect(editForm(moderated)).toBeVisible();
  await editForm(moderated).getByLabel("Text").fill("never saved");
  await b.context.close();
  expect(await lockList(a.page, saved)).toEqual([
    { object_id: textId, holder: { name: bob, mine: false } },
  ]);
  await expect
    .poll(() => lockList(a.page, saved), { timeout: 15_000 })
    .toEqual([]);
  await a.page.reload();
  expectFixedStyle(await renderedText(own, moderatorSaved), 30);
  await expect(
    own.locator("[data-text]").filter({ hasText: "never saved" }),
  ).toHaveCount(0);
  await select(own, moderatorSaved);
  await own.getByRole("button", { name: "Edit selected text" }).click();
  await expect(editForm(own)).toBeVisible();
  await expect(editForm(own).getByLabel("Text")).toHaveValue(moderatorSaved);
  await editForm(own).getByRole("button", { name: "Cancel" }).click();
  await expect(editForm(own)).toHaveCount(0);
  await expect.poll(() => lockList(a.page, saved)).toEqual([]);
  const confirmed = await ownCanvas(a.page);
  expect(confirmed.objects.find(({ id }) => id === textId)).toMatchObject({
    content: moderatorSaved,
    size: 30,
  });

  // S9: another streamer, with a valid session and CSRF token, can neither
  // read nor edit the canvas, and learns none of its content.
  const c = await signedIn(browser, carol, origins);
  await expect(ownRegion(c.page).locator("[data-canvas-surface]")).toHaveCount(
    1,
  );
  const cross = await c.page.evaluate(
    async ({ tenantId, canvasId, objectId }) => {
      const session = await (
        await fetch("/api/session", { credentials: "same-origin" })
      ).json();
      const base = `/api/tenants/${tenantId}/canvases/${canvasId}`;
      const read = await fetch(base, { credentials: "same-origin" });
      const mutate = (type, mutation) =>
        fetch(`${base}/objects/mutations`, {
          method: "POST",
          credentials: "same-origin",
          headers: {
            "Content-Type": "application/json",
            "X-CSRF-Token": session.csrf_token,
          },
          body: JSON.stringify({
            operation_id: crypto.randomUUID(),
            type,
            mutation,
          }),
        });
      const create = await mutate("create_text", {
        content: "intruder",
        size: 48,
        x: 0,
        y: 0,
        width: 100,
        height: 60,
      });
      const edit = await mutate("set_text", {
        object_id: objectId,
        content: "intruder",
        size: 48,
      });
      const answer = async (response) => ({
        status: response.status,
        body: await response.text(),
      });
      return {
        read: await answer(read),
        create: await answer(create),
        edit: await answer(edit),
      };
    },
    {
      tenantId: confirmed.tenant_id,
      canvasId: confirmed.canvas_id,
      objectId: textId,
    },
  );
  for (const answer of [cross.read, cross.create, cross.edit]) {
    expect(answer.status).toBe(403);
    expect(JSON.parse(answer.body)).toMatchObject({ error: "forbidden" });
    for (const secret of [
      confirmed.canvas_id,
      textId,
      alice,
      "Moderator saved",
      long.slice(0, 20),
    ]) {
      expect(answer.body).not.toContain(secret);
    }
  }
  expect(await ownCanvas(a.page)).toEqual(confirmed);
  expect(textObjects(await ownCanvas(c.page))).toEqual([]);

  // S1: no request left the server's origin.
  expect([...origins]).toEqual([editorOrigin]);

  for (const session of [op, a, c]) {
    await session.context.close();
  }
});

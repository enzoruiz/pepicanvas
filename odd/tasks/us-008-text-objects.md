# US-008 text objects

Issue #21 (US-008). Branch `feat/us-008-text-objects`, worktree `/home/enzo/projects/pepicanvas-us-008`, base `40c9505`.
Scope: create and edit text objects with a fixed style through one HTTP object-mutation route that confirms every object mutation with `locking.ApplyLocked`, designed so US-009 and US-010 register their mutation in stage 8; Inter bundled in the frontend (the only stage-7 dependency slot).

## Specs

- **S1 — Fixed style.** Business rule: "Inter incluida, peso 700, color blanco, fondo transparente y alineación izquierda." Criterion: "Texto de 1–500 caracteres con tamaño 12–200 se crea con el estilo fijo exacto." DoD: "Inter se entrega incluida; no depende de una solicitud a terceros."
- **S2 — Size.** Business rule: "Tamaño entero de 12 a 200 px inclusive."
- **S3 — Content.** Business rules: "Máximo 500 caracteres; saltos de línea se preservan." "Contenido vacío o compuesto solo por espacios se rechaza."
- **S4 — Inclusive limits.** Criterion: "Texto de 500 caracteres y tamaños 12 y 200 se aceptan."
- **S5 — Rejection without effect.** Criterion: "Texto de 501 caracteres, vacío, solo espacios o tamaño fuera del rango se rechaza sin crear ni alterar objeto."
- **S6 — Persistence.** Criterion: "Una edición válida persiste contenido, saltos y tamaño tras recarga."
- **S7 — Locking.** Criterion: "Editar requiere bloqueo; selección no lo requiere."
- **S8 — Disconnection.** Criterion: "Una desconexión durante edición conserva el último valor confirmado y libera el bloqueo según US-020."
- **S9 — Authorization.** Criterion: "Usuario revocado, suscripción inactiva o tenant ajeno no puede leer ni editar."
- **S10 — Isolation.** "Los errores no incluyen contenido de otro objeto o tenant. Se prueba edición simultánea en dos canvas sin mezcla."
- **S11 — Definition of Done.** "Cada límite, multilínea, espacios en blanco, estilo, persistencia, bloqueo y autorización tiene prueba." "Editor y OBS muestran el mismo contenido confirmado."
- **S12 — CTRL-CONS-01 (owner TE-012 closed: full).** "prueba de integración de US-008 (#21) confirma dominio y outbox en una transacción, fuerza una caída antes de publicar y verifica entrega posterior sin pérdida ni confirmación WebSocket fantasma."
- **S13 — CTRL-IDEM-01 (owner TE-007 closed: full).** "reintentos de US-008 (#21) antes y después de timeout o reconexión producen un único efecto y la misma respuesta; un payload distinto con el mismo operation ID se rechaza y la retención acotada se prueba en su vencimiento."
- **S14 — CTRL-WEB-01 (owner TE-014 closed: full).** "pruebas de US-008 (#21) cubren CSRF válido, faltante e inválido y Origin permitido, ausente y hostil, con rechazo antes del dominio, almacenamiento o upgrade WebSocket."
- **S15 — CTRL-TRACE-01 (owner TE-015 closed: full).** "recorrido instrumentado de US-008 (#21) conserva una correlación consultable desde aceptación por HTTP/WebSocket hasta dominio, PostgreSQL, outbox, actor, S3 o subproceso aplicable, con redacción verificada."
- **S16 — CTRL-RESTORE-01 (deferred to TE-017, open).** "una restauración de copias reales vinculadas a US-008 (#21) en entorno aislado verifica integridad PostgreSQL/assets, reconciliación y RPO/RTO observados sin exponer secretos." Own part: text content and size live only in the PostgreSQL `canvas_objects` row.
- **S17 — CTRL-READY-01 (deferred to TE-016, open).** "pruebas de proceso de US-008 (#21) distinguen vida y preparación durante inicio, caída de dependencias y cierre, y confirman que no se acepta trabajo cuando no está preparado." Own part: with PostgreSQL down a text mutation answers 500 and changes nothing.
- **S18 — CTRL-SHUTDOWN-01 (deferred to TE-016, open).** "una prueba de señal con trabajo de US-008 (#21) en curso mide el drenaje, rechaza trabajo nuevo y demuestra ausencia de commits parciales, conexiones tardías, temporizadores o procesos huérfanos." Own part: each text mutation is one transaction, so an interrupted request commits all or nothing.
- **S19 — Object-mutation route (L1).** "Crea la ruta HTTP de mutaciones de objetos del canvas con locking.ApplyLocked; diseñala para que US-009 y US-010 le agreguen su mutación en la etapa 8."
- **S20 — Dependency slot (L1).** "Este issue es el camino crítico y el único de la etapa con cupo para agregar dependencias (frontend/package.json, para incluir la fuente Inter)."

### Design decisions

- Text objects carry a required `TextSize` (domain `Object.TextSize`, `CreateObject.TextSize`, column `canvas_objects.text_size`, migration `00013`); every other kind has none.
- The edit is a new protected mutation `canvas.SetText{ObjectID, Content, Size}`; it applies only to text objects. `SetContent` stays as is.
- 500 characters are counted as Unicode code points; "only spaces" means `strings.TrimSpace` leaves nothing.
- Route: `POST /api/tenants/{tenantID}/canvases/{canvasID}/objects/mutations` with `{operation_id, lock_session_id?, type, mutation}`; each `type` has one registered decoder (`create_text`, `set_text`; US-009 adds `set_transform`, US-010 `delete_object`).
- The text box is the object transform; text renders inside it top-left, `white-space: pre-wrap`, overflow visible.

### API contract (T3 implements, T4 consumes)

- `POST /api/tenants/{tenantID}/canvases/{canvasID}/objects/mutations`, ingress class `Session` (Origin + `X-CSRF-Token`), `edit` permission (owner and moderator), body `{"operation_id": string, "lock_session_id"?: string, "type": string, "mutation": object}`, unknown fields rejected.
- `type: "create_text"`, `mutation: {"content", "size", "x", "y", "width", "height", "rotation"?}` (rotation defaults to 0); no lock needed.
- `type: "set_text"`, `mutation: {"object_id", "content", "size"}`; needs `lock_session_id` of a lock session holding the object lease.
- `200 {"revision", "object_id", "z"}`; a retry with the same `operation_id` and payload returns the same body.
- Errors: `400 bad_request` (invalid body or text rule), `403 forbidden` (other tenant, revoked, inactive, missing object), `409 conflict` (operation ID reused with another payload), `409 not_lock_holder`, `410 lock_session_gone`.
- The canvas snapshot `objects[]` gains `"size"` on text objects (absent on other kinds).

### Non-goals

Issue: "Fuentes elegibles, color, fondo, peso, alineación alternativa y texto enriquecido." Also: moving/resizing text (US-009), deletion (US-010), WebSocket transport (US-017), OBS private URL (US-021).

## Tasks

| ID | Specs | Route | Status | Commit |
|---|---|---|---|---|
| T1 | S2-S5, S7 | inline, test-first: domain text rules, `TextSize`, `SetText` (validate, fingerprint, fold, outbox codec, locking protection) | done | `582c52b` |
| T2 | S5, S6, S12, S16 | gentle-ai-worker (context backstop), test-first: migration `00013`, `CanvasStore` create/edit text, load with size | done | `399a822` |
| T3 | S5-S10, S12-S15, S17-S19 | gentle-ai-worker, test-first: object-mutation route with decoder registry, snapshot `size`, fake and PostgreSQL tests | done | `5799819` |
| T4 | S1, S6, S7, S11, S20 | gentle-ai-worker (parallel with T2), test-first: `@fontsource/inter`, fixed text style in `CanvasSurface`, API client, editor text panel with lock, Vitest | done | `e7a905c`, `8f53e6a` |
| T5 | S1, S4-S9, S11 | gentle-ai-worker: Playwright end-to-end over the real server | done | `627d30b` |
| T6 | all | docs (`docs/stack.md`), review assess, per-S verdicts | done (L7) | `b453a42` |

## Log

- **L1 (user request, verbatim).** "Empezá el desarrollo del issue US-008 (gh issue view 21). Trabajá solo en este worktree y en esta rama, que ya está creada desde origin/main (40c9505). Leé docs/roadmap.md (etapa 7, «Dependencias por etapa» y las reglas) y docs/stack.md antes de empezar, y seguí ODD: abrí el tracker en odd/tasks/ y desarrollá con test-first y commits de work-unit en esta rama. Nunca mergees ni pushees a main; el merge lo decido yo. El orden de merge de la etapa es US-008 → TE-016 → US-012 → TE-017. Este issue es el camino crítico y el único de la etapa con cupo para agregar dependencias (frontend/package.json, para incluir la fuente Inter). Crea la ruta HTTP de mutaciones de objetos del canvas con locking.ApplyLocked; diseñala para que US-009 y US-010 le agreguen su mutación en la etapa 8."
- **L2 (controls, roadmap rule 2).** TE-012, TE-007, TE-014 and TE-015 are closed, so CONS-01, IDEM-01, WEB-01 and TRACE-01 are demonstrated in full. TE-016 and TE-017 are open in stage 7, so READY-01, SHUTDOWN-01 and RESTORE-01 are deferred.
- **L3 (T2, T4).** Parallel workers. T2: migration 00013 also adds `set_text` to `canvas_outbox_kind_check`; Down refuses while `set_text` records exist and resets sizes to 48 on re-apply. The parent fixed the raw text seed in `cmd/server/main_test.go`. T4: `@fontsource/inter` 5.3.0, weight 700, imported by `CanvasSurface`; dist carries `inter-*-700-normal-*.woff2` and no googleapis URL. The white-space set mirrors Go `unicode.IsSpace` (U+0085 is space, U+FEFF is not). The overlay does not render `CanvasSurface` yet (US-021), so it gets the font when it does. Vitest 615 passed; lint, prettier, tsc and build clean.
- **L4 (T3).** Route checks in order: authenticate, edit permission, decode, `canvas.Validate` (400), lock session ID format, `GuardMutation`, `Directory.Use`, `ApplyLocked`. A `set_text` retry needs the lease again (the gate checks it before the store replays). The span `route` attribute is cut to 64 bytes by TE-015. Full `go test ./... -count=1` exit 0.
- **L5 (delivery strategy).** The branch passed the ~400-line slice (3924 authored lines in 5 commits, mostly tests). Delivery is one PR for #21 reviewed commit by commit; each commit is one work unit. Push and PR stay the user's decision.
- **L6 (T5, T6).** E2E `canvas-text.auth.mjs` passed on chrome-current, chrome-previous, edge-current and edge-previous, online and offline. Docs in `docs/stack.md` (`b453a42`); `scripts/check-control-contract.sh` OK. Review assess: native risk high, review due. START on the whole branch (40c9505..b453a42, 4464 lines) stopped with `lens_context_budget_exceeded`: no authority was created. Reviewing smaller candidates needs one detached worktree per commit (for example 399a822 migration and store, 5799819 route), which is a decision for the user. Per-S verdicts: S1-S10, S12-S15, S19, S20 PASS by the tests in T1-T5; S11 PASS on the editor side, the OBS side waits for US-021 (the overlay does not render `CanvasSurface` yet); S16-S18 deferred (own parts shown).
- **L7 (user decision, verbatim).** "2" — RDD disabled for this clone (`gentle-ai review mode disable --scope clone`); no native review of the branch. Delivery follows ordinary repository policy; push, PR and merge stay the user's decision.

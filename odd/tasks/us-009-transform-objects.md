# US-009: [US-009] Transformar objetos visuales y actualizar su orden (#22)

Stage 8 of docs/roadmap.md. Branch `feat/us-009-transform-objects` from origin/main 8e060a0. Merge order: US-009 → US-010 (C2, resolve the object-route registration by hand) → US-014 (independent).

## Specs

- S1 Issue #22 body (verbatim, authoritative; later S# quote from it):

    > ### ID estable
    > 
    > US-009
    > 
    > ### Épica
    > 
    > EP-02 — Canvas y contenido persistente
    > 
    > ### Persona principal
    > 
    > Streamer y moderador
    > 
    > ### Narrativa de resultado
    > 
    > Como participante autorizado, quiero mover, redimensionar y rotar objetos para componer el canvas.
    > 
    > ### Reglas de negocio
    > 
    > - Persisten posición, dimensiones, rotación y orden.
    > - La última manipulación confirmada coloca el objeto arriba.
    > - Seleccionar no cambia orden; mover, redimensionar o rotar requiere bloqueo.
    > - Imágenes y videos conservan relación de aspecto.
    > 
    > ### Criterios de aceptación Dado/Cuando/Entonces
    > 
    > - Cada transformación confirmada aparece en editores y OBS y persiste tras recarga.
    > - Terminar una transformación coloca ese objeto por encima de los demás.
    > - Seleccionar o intentar una transformación rechazada no cambia el orden.
    > - Transformaciones sobre objetos distintos avanzan en paralelo.
    > - Dos transformaciones del mismo objeto no se confirman bajo titulares de bloqueo distintos.
    > - Imágenes y videos preservan su proporción en todos los redimensionamientos.
    > - Un fallo de entrega seguido de reconexión converge al último estado confirmado.
    > - Un actor revocado, tenant ajeno o suscripción inactiva no confirma transformaciones.
    > 
    > ### Acceso, autorización y aislamiento
    > 
    > La autorización se comprueba antes de confirmar cada transformación; las pruebas paralelas de dos tenants no mezclan objetos ni órdenes de apilamiento.
    > 
    > ### Errores, reconexión y concurrencia
    > 
    > La autorización se comprueba antes de confirmar cada transformación; las pruebas paralelas de dos tenants no mezclan objetos ni órdenes de apilamiento.
    > 
    > ### Fuera de alcance
    > 
    > Capas explícitas, recorte y deformación libre.
    > 
    > ### Dependencias exactas
    > 
    > US-008, US-020, TE-001, TE-004, TE-007, TE-008.
    > 
    > ### Prioridad
    > 
    > P1 — Flujo principal del MVP
    > 
    > ### Tamaño esperado
    > 
    > M — Corte vertical medio
    > 
    > ### Definición de Terminado
    > 
    > - Movimiento, tamaño, rotación, orden de apilamiento, selección, aspecto, reconexión y dos tenants tienen pruebas.
    > - Una demostración usa al menos tres objetos y dos participantes.
    > - El estado remoto y el persistente convergen al mismo resultado.
    > 
    > ### Trazabilidad
    > 
    > R09, R10, R12, R13, R16, R18, R23; X08, X09.
    > 
    > #### Etiquetas de clasificación conservadas como metadatos del cuerpo
    > 
    > `type:user-story`, `status:proposed`, `priority:p1`, `epic:canvas`
    > 
    > #### Milestone de publicación
    > 
    > MVP piloto (#1)
    > 
    > ### Confirmaciones obligatorias
    > 
    > - [x] La historia entrega un resultado vertical demostrable de extremo a extremo.
    > - [x] Todos los criterios tienen resultados deterministas y observables.
    > - [x] Los controles de autorización y aislamiento entre streamers están explícitos.
    > - [x] Los casos de error, reconexión y concurrencia están cubiertos o justificados como no aplicables.
    > - [x] El trabajo técnico no observable está separado en habilitadores técnicos.
    > 
    > ## Controles técnicos transversales
    > 
    > CTRL-CONS-01 — prueba de integración de US-009 (#22) confirma dominio y outbox en una transacción, fuerza una caída antes de publicar y verifica entrega posterior sin pérdida ni confirmación WebSocket fantasma.
    > CTRL-IDEM-01 — reintentos de US-009 (#22) antes y después de timeout o reconexión producen un único efecto y la misma respuesta; un payload distinto con el mismo operation ID se rechaza y la retención acotada se prueba en su vencimiento.
    > CTRL-WEB-01 — pruebas de US-009 (#22) cubren CSRF válido, faltante e inválido y Origin permitido, ausente y hostil, con rechazo antes del dominio, almacenamiento o upgrade WebSocket.
    > CTRL-TRACE-01 — recorrido instrumentado de US-009 (#22) conserva una correlación consultable desde aceptación por HTTP/WebSocket hasta dominio, PostgreSQL, outbox, actor, S3 o subproceso aplicable, con redacción verificada.
    > CTRL-RESTORE-01 — una restauración de copias reales vinculadas a US-009 (#22) en entorno aislado verifica integridad PostgreSQL/assets, reconciliación y RPO/RTO observados sin exponer secretos.
    > CTRL-READY-01 — pruebas de proceso de US-009 (#22) distinguen vida y preparación durante inicio, caída de dependencias y cierre, y confirman que no se acepta trabajo cuando no está preparado.
    > CTRL-SHUTDOWN-01 — una prueba de señal con trabajo de US-009 (#22) en curso mide el drenaje, rechaza trabajo nuevo y demuestra ausencia de commits parciales, conexiones tardías, temporizadores o procesos huérfanos.
    > 

- S2 Roadmap rule 2 / docs/stack.md rules 6-8 (parent): controls whose owner already closed (CTRL-RESTORE-01 TE-017, CTRL-READY-01 / CTRL-SHUTDOWN-01 TE-016, and every other owner already merged) must be demonstrated complete, not deferred; only controls whose owner is still open (e.g. US-021 for OBS) may be `Diferido a`.
- S3 Constraints (parent): no new dependencies in backend/go.mod or frontend/package.json (stage 8 declares none).

- S4 Persistence (S1). Business rule: "Persisten posición, dimensiones, rotación y orden." Criterion: "Cada transformación confirmada aparece en editores y OBS y persiste tras recarga."
- S5 Top on finish (S1). Business rule: "La última manipulación confirmada coloca el objeto arriba." Criterion: "Terminar una transformación coloca ese objeto por encima de los demás."
- S6 Selection and rejection (S1). Business rule: "Seleccionar no cambia orden; mover, redimensionar o rotar requiere bloqueo." Criterion: "Seleccionar o intentar una transformación rechazada no cambia el orden."
- S7 Concurrency (S1). Criteria: "Transformaciones sobre objetos distintos avanzan en paralelo." / "Dos transformaciones del mismo objeto no se confirman bajo titulares de bloqueo distintos."
- S8 Aspect (S1). Business rule: "Imágenes y videos conservan relación de aspecto." Criterion: "Imágenes y videos preservan su proporción en todos los redimensionamientos."
- S9 Reconnection (S1). Criterion: "Un fallo de entrega seguido de reconexión converge al último estado confirmado."
- S10 Authorization and isolation (S1). Criterion: "Un actor revocado, tenant ajeno o suscripción inactiva no confirma transformaciones." Access: "La autorización se comprueba antes de confirmar cada transformación; las pruebas paralelas de dos tenants no mezclan objetos ni órdenes de apilamiento."
- S11 Definition of Done (S1). "Movimiento, tamaño, rotación, orden de apilamiento, selección, aspecto, reconexión y dos tenants tienen pruebas." / "Una demostración usa al menos tres objetos y dos participantes." / "El estado remoto y el persistente convergen al mismo resultado."
- S12 Out of scope (S1). "Capas explícitas, recorte y deformación libre."
- S13 CTRL-CONS-01 (owner TE-012 closed: full). "CTRL-CONS-01 — prueba de integración de US-009 (#22) confirma dominio y outbox en una transacción, fuerza una caída antes de publicar y verifica entrega posterior sin pérdida ni confirmación WebSocket fantasma."
- S14 CTRL-IDEM-01 (owner TE-007 closed: full). "CTRL-IDEM-01 — reintentos de US-009 (#22) antes y después de timeout o reconexión producen un único efecto y la misma respuesta; un payload distinto con el mismo operation ID se rechaza y la retención acotada se prueba en su vencimiento."
- S15 CTRL-WEB-01 (owner TE-014 closed: full). "CTRL-WEB-01 — pruebas de US-009 (#22) cubren CSRF válido, faltante e inválido y Origin permitido, ausente y hostil, con rechazo antes del dominio, almacenamiento o upgrade WebSocket."
- S16 CTRL-TRACE-01 (owner TE-015 closed: full). "CTRL-TRACE-01 — recorrido instrumentado de US-009 (#22) conserva una correlación consultable desde aceptación por HTTP/WebSocket hasta dominio, PostgreSQL, outbox, actor, S3 o subproceso aplicable, con redacción verificada."
- S17 CTRL-RESTORE-01 (owner TE-017 closed: full). "CTRL-RESTORE-01 — una restauración de copias reales vinculadas a US-009 (#22) en entorno aislado verifica integridad PostgreSQL/assets, reconciliación y RPO/RTO observados sin exponer secretos."
- S18 CTRL-READY-01 (owner TE-016 closed: full). "CTRL-READY-01 — pruebas de proceso de US-009 (#22) distinguen vida y preparación durante inicio, caída de dependencias y cierre, y confirman que no se acepta trabajo cuando no está preparado."
- S19 CTRL-SHUTDOWN-01 (owner TE-016 closed: full). "CTRL-SHUTDOWN-01 — una prueba de señal con trabajo de US-009 (#22) en curso mide el drenaje, rechaza trabajo nuevo y demuestra ausencia de commits parciales, conexiones tardías, temporizadores o procesos huérfanos."

### Design decisions (T1)

- D1 Aspect (S8, S12). Each image and video object stores the aspect it must keep (`canvas.Object.Aspect`, columns `canvas_objects.aspect_width`/`aspect_height`, migration `00014_object_aspect.sql`; number reserved by the parent): the decoded natural size for objects created by an upload, the creation size otherwise; existing rows are backfilled from their current size, and Down drops the columns. A size `w x h` keeps aspect `a` when `h = max(1, round(w * a.h / a.w))` or `w = max(1, round(h * a.w / a.h))` (half up, the rounding of `canvas.Fit`), so every resize is measured against the stored aspect and never drifts. A `set_transform` of an image or video that breaks it is `400 bad_request` without effect; the editor derives the other side, so it never sends one. Text and audio boxes resize freely.
- D2 Route (S4-S7). `set_transform` is one more entry in `objectMutations` (`{object_id, x, y, width, height, rotation}`, all required), committed through `locking.ApplyLocked` with the lock session that holds the object's lease; the existing store moves the object to the top z. The snapshot adds `aspect` `{width, height}` to image and video objects.
- D3 Remote state (S4, S9, S11). No WebSocket route exists until US-017 and the overlay renders no canvas until US-021, so "remote" is proven as the outbox delivery to the realtime actor, which converges with the persisted snapshot; the editor shows the confirmed state after each transformation and on reload. Live push to other editors and the OBS rendering stay with US-017 and US-021 (open owners of those surfaces).
- D4 Demonstration (S11). The DoD demonstration is a PostgreSQL route test with three objects (text, image, video) and two participants (owner and moderator); Playwright specs live outside this task's edit surfaces.

## Tasks

- [x] T1 S1-S3 — decompose S1 into T2..T7 in this document (each with linked S#, quoting S1 verbatim), then implement them test-first with work-unit commits. Route: worker. Commit: c0a6b61 (decomposition); T2-T7 below
- [x] T2 S5,S6,S8,S12 — domain `canvas.Aspect` with the D1 rule (`CreateObject`, `Object`, `Fold`, outbox codec), migration `00014` with backfill and Down, `CanvasStore` persists, loads and enforces the aspect without effect on refusal, upload-created objects keep their decoded size. Route: worker. Commit: d66a888
- [x] T3 S4-S11,S13-S16 — `set_transform` decoder and snapshot `aspect`; fake and PostgreSQL route tests: persistence, top z, refusals without order change, parallel objects, two holders, aspect, reconnection convergence, revoked/inactive/foreign, two tenants in parallel, three objects and two participants, CONS-01, IDEM-01, WEB-01, TRACE-01. Route: worker. Commit: 12a5a42 (route, fake tests), 6d472f1 (PostgreSQL tests)
- [x] T4 S18,S19 — process tests in `cmd/server`: a transform refused while starting and closing, liveness apart from readiness, and a signal with a transform in flight (drain, refusal of new work, no partial commit, no lock or timer left after restart). Route: worker. Commit: 8955b17
- [x] T5 S17 — `cmd/backup` E2E seeds a transformed image and video with their aspect and order and asserts them after restore. Route: worker. Commit: d9c9d40
- [x] T6 S4-S9,S11 — editor: `setTransform` client, `aspect` in `CanvasObject`, transform panel that selects without a lock, transforms under the lock, keeps image/video aspect, retries with the same operation ID and reloads the confirmed state; Vitest. Route: worker. Commit: bd032ba (client, rules), 42fadda (panel)
- [x] T7 all — `docs/stack.md` US-009 bullet, per-S verdicts. Route: worker. Commit: this docs commit (L9)

- [x] T8 S8, S10, S14, L10 — regression tests from the independent verify (403 before 400 for missing/foreign objects with a stretched size; refused-then-valid same op; Fit vs Aspect property; shared Go/TS rounding table; old create_object record without aspect decodes and folds). Route: worker. Commit: 02c3864

## Log

- L1 (user, verbatim): "empieza con la etapa 8, ya sabes, tu eres el orquestador y encargate de delegar subagentes y luego te informen su avance, te autorizo a que puedas mergear, dale con todo"
- L2 (T1, worker, 2026-12-22): decomposition D1-D4 under "Design decisions". Parent approved running `scripts/sqlc.sh generate` and `diff` and reserved migration numbers per stage-8 branch: US-009 = 00014, US-010 = 00015, US-014 = 00016; the 00014 backfill must be deterministic, reversible and covered on pre-existing rows. D1 (refuse a stretching transform with `400`; the editor derives the other side) is a worker decision the parent may overrule.
- L3 (T2 evidence, `d66a888`): RED `go test ./internal/canvas/` "undefined: canvas.Aspect"; codec "round trip … Aspect:{Width:0 Height:0}, want … {1920 1080}"; PostgreSQL `TestObjectsKeepTheirAspectAfterRestart` "objects after restart", `TestTransformKeepsTheAspectOrChangesNothing` "stretched image: error = <nil>, want ErrInvalid", `TestObjectAspectMigrationBackfillsMediaAndRollsBack` "image without an aspect: error = <nil>, want check_violation" (a `CASE … BETWEEN` on NULL passed the check; fixed with explicit `IS NOT NULL`). GREEN those three; media, resync, outbox, s3, httpapi, cmd/... green. PRESERVE: expected media objects in media, postgres, outbox, s3 tests now carry their natural aspect; `TestBoundariesRoundTrip` uses an audio object for the two extreme sizes (a video now keeps its aspect); the resync fuzz writer derives the height of its media objects; `cmd/backup` seed gives its image and video rows their aspect. `scripts/sqlc.sh diff` clean. One reaper timeout (`TestMediaEqualRetryReplaysTheSameResultWithOneEffect`) passed on rerun.
- L4 (T3 evidence, `12a5a42`, `6d472f1`): RED fake route tests "no lock session: status = 400, want 409", "object mutation status = 400, want 200", snapshot "object 1 … want …aspect…". GREEN `go test -run 'SetTransform|SnapshotCarries' ./internal/platform/httpapi/`. The PostgreSQL tests were written after the decoder; RED re-observed by commenting out the `set_transform` entry: all 7 fail ("without a lock session: status = 400, want 409", "status = 400, want 500", …), entry restored. Full `PEPICANVAS_REQUIRE_POSTGRES=1 go test -race ./internal/platform/httpapi/` ok (295.8 s).
- L5 (T4 evidence, `8955b17`): test-only over existing TE-016 machinery. RED by removing the decoder: "transform while ready = 400". A row lock taken from another connection holds the in-flight transform inside its transaction (`pg_stat_activity` wait on `FOR UPDATE`). GREEN `TestTransformShutdownDrainsWithoutPartialCommits` (in process), `TestTransformFollowsReadinessThroughAnOutageAndTheShutdown` (binary with the TCP proxy), `TestReadinessStaysNegativeWhileStartingWithoutPostgres` (one set_transform row). One container start timeout passed on rerun.
- L6 (T5 evidence, `d9c9d40`): RED "unsettled outbox rows = [op-t1-2:create_object op-t1-3:media_usage]; want … op-t1-4". GREEN `go test -race ./cmd/backup/` ok after seeding the transformed image (400x225 of 1920x1080, z5) and video (304x540 of 1080x1920, z6), a pending and a delivered `set_transform` record, and `PendingOutbox` 3. `docs/backup-restore.md` (retroactive table) is outside this task's edit surfaces: the US-009 row there is pending for the parent.
- L7 (T6 evidence, `bd032ba`, `42fadda`): `npm ci` (node_modules was missing). RED vitest: TransformPanel and transformRules unresolved, api "setTransform is not a function", aspect parsing 5 failures. GREEN `npm run lint` 0, `npm run format:check` 0, `npx tsc -b` 0, `npx vitest run` 32 files, 684 tests. The panel keeps its own lock controller, like TextPanel: transforming a text being edited in the same tab is denied as "another window".
- L8 (final focused checks): `gofmt -l .` empty, `go vet ./...` 0. `PEPICANVAS_REQUIRE_POSTGRES=1 go test -race -count=1 -timeout 20m` canvas, outbox, media, resync, s3, cmd/backup ok; postgres ok (676 s); cmd/server: TE-016 `TestShutdownUnderLoadCancelsPastTheBudgetAndRecoversOnRestart` failed once in the combined run under parallel load ("inspection cancelled = true, closed = false", shutdown 4.01 s) and passed alone twice (22 s, 37 s); the rest of cmd/server ok. Not caused by US-009 code paths (upload inspection), reported as a load-sensitive timing flake.
- L9 (T7, per-S verdicts): `docs/stack.md` US-009 bullet. S4 PASS for persistence and editors (reload after each confirmation); the OBS rendering waits for US-021 and live push to other editors for US-017 (D3). S5, S6, S7, S8, S10, S12 PASS (T2, T3, T6 tests). S9, S11 PASS: lost answer replayed, crash before publish delivered and folded equal to the store, three objects with two participants. S13-S19 PASS as listed in the stack bullet; none deferred.

- L10 (independent verify at a17a171, 2026-12-22): no blockers; S1-S19 met (OBS part of S4 deferred to US-021, live push to US-017). Go suite canvas/postgres/httpapi/outbox/resync ok (754 s); vitest editor/auth/canvas 557 passed; 56 561 Go/TS rounding cases agree. Advisories: Down then re-Up re-backfills from the current size (doc sentence corrected in stack.md); a pre-US-009 binary rejects `create_object` with `aspect` (documented: no version rollback with undelivered records); rotation field accepts `0x10`/`1e2` via Number(). Opened T8 for its suggested regression tests.
- L11 (T8 evidence, `02c3864`): tests added after the code, so RED was shown by breaking each rule temporarily and restoring it (diffs checked empty). `HeightFor` with floor rounding: `TestFitKeepsTheNaturalAspect` "Fit({1920 1080}, 17072, 6718) = 1920x756 breaks the aspect", `TestAspectRoundingTable` "Keeps(3, 1) = true, want false". `wireAspect.aspect()` returning 16x9 for a missing aspect: `TestMutationCodecDecodesARecordWithoutAnAspect` "decoded … Aspect:{16 9}, want … {0 0}". The route mapping `ErrNotFound` to bad request: `TestPostgresStretchedTransformOfAMissingObjectIsForbidden` "missing object under alice's lease: status = 400, want 403". Editor `scale` with floor: 4 transformRules cases fail (the shared table included). The refused-then-valid part (S14) could not be broken inside this task's surfaces: refused operations are not retained by `postgres.CanvasStore`, which is outside them, so it passes but its RED was not shown. Real defect found and fixed: the rotation field read `0x10` and `1e2` through `Number()`; RED "rejects a hexadecimal rotation", "rejects a exponent rotation"; now only plain decimals (`-?\d+(\.\d+)?`) are accepted. GREEN: `gofmt -l` empty, `go vet ./...` 0, `PEPICANVAS_REQUIRE_POSTGRES=1 go test -race -count=1 -timeout 20m` canvas, outbox, httpapi ok; frontend lint, format:check, tsc -b 0, vitest 32 files, 699 tests.

- L12 (parent, 2026-12-22): merged origin/main (f5f8393) as de215c2; full checks alone: gofmt empty, vet 0, control contract OK, `PEPICANVAS_REQUIRE_POSTGRES=1 go test -race -count=1 -timeout 30m ./...` exit 0; frontend lint, format, tsc, vitest 699/699. S14 refused-then-valid test has no demonstrated RED (behavior in postgres.CanvasStore).

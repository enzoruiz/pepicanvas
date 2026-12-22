# US-010: [US-010] Eliminar permanentemente un objeto (#23)

Stage 8 of docs/roadmap.md. Branch `feat/us-010-delete-object` from origin/main 8e060a0. Merge order: US-009 → US-010 (C2, resolve the object-route registration by hand) → US-014 (independent).

## Specs

- S1 Issue #23 body (verbatim, authoritative; later S# quote from it):

    > ### ID estable
    > 
    > US-010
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
    > Como participante autorizado, quiero eliminar un objeto para retirarlo permanentemente del editor y OBS.
    > 
    > ### Reglas de negocio
    > 
    > - Eliminar requiere bloqueo.
    > - No existe deshacer, rehacer, historial ni recuperación.
    > - Eliminación concurrente gana frente a comandos posteriores del objeto.
    > 
    > ### Criterios de aceptación Dado/Cuando/Entonces
    > 
    > - Una eliminación confirmada retira el objeto de todos los editores y conexiones OBS y permanece tras reconexión.
    > - Un comando aceptado antes de eliminar puede aplicarse; cualquier comando aceptado después se rechaza porque el objeto ya no existe.
    > - Dos eliminaciones concurrentes producen un único resultado eliminado.
    > - Cancelar antes de confirmar conserva el objeto y libera el bloqueo inmediatamente.
    > - Si el actor pierde autorización antes de confirmarse, la eliminación se rechaza.
    > - Eliminar la última referencia de un medio libera cuota lógicamente de inmediato según US-016.
    > - No existe acción de restauración ni estado recuperable visible.
    > 
    > ### Acceso, autorización y aislamiento
    > 
    > Un tenant ajeno no puede confirmar existencia ni eliminación. El error posterior a eliminación no expone metadatos ni rutas del archivo.
    > 
    > ### Errores, reconexión y concurrencia
    > 
    > Un tenant ajeno no puede confirmar existencia ni eliminación. El error posterior a eliminación no expone metadatos ni rutas del archivo.
    > 
    > ### Fuera de alcance
    > 
    > Papelera, recuperación, historial y eliminación programada.
    > 
    > ### Dependencias exactas
    > 
    > US-020, TE-001, TE-004, TE-006, TE-007.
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
    > - Eliminación, cancelación, concurrencia, carrera de autorización, reconexión y cuota tienen pruebas.
    > - No se expone ninguna recuperación en la interfaz de usuario.
    > - Dos tenants mantienen estados independientes.
    > 
    > ### Trazabilidad
    > 
    > R09, R15, R16, R18, R23, R29; X04.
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
    > CTRL-CONS-01 — prueba de integración de US-010 (#23) confirma dominio y outbox en una transacción, fuerza una caída antes de publicar y verifica entrega posterior sin pérdida ni confirmación WebSocket fantasma.
    > CTRL-S3-01 — pruebas de US-010 (#23) interrumpen cada transición PostgreSQL/S3 y verifican que la reconciliación converge sin servir assets incompletos ni borrar contenido válido.
    > CTRL-IDEM-01 — reintentos de US-010 (#23) antes y después de timeout o reconexión producen un único efecto y la misma respuesta; un payload distinto con el mismo operation ID se rechaza y la retención acotada se prueba en su vencimiento.
    > CTRL-WEB-01 — pruebas de US-010 (#23) cubren CSRF válido, faltante e inválido y Origin permitido, ausente y hostil, con rechazo antes del dominio, almacenamiento o upgrade WebSocket.
    > CTRL-TRACE-01 — recorrido instrumentado de US-010 (#23) conserva una correlación consultable desde aceptación por HTTP/WebSocket hasta dominio, PostgreSQL, outbox, actor, S3 o subproceso aplicable, con redacción verificada.
    > CTRL-RESTORE-01 — una restauración de copias reales vinculadas a US-010 (#23) en entorno aislado verifica integridad PostgreSQL/assets, reconciliación y RPO/RTO observados sin exponer secretos.
    > CTRL-READY-01 — pruebas de proceso de US-010 (#23) distinguen vida y preparación durante inicio, caída de dependencias y cierre, y confirman que no se acepta trabajo cuando no está preparado.
    > CTRL-SHUTDOWN-01 — una prueba de señal con trabajo de US-010 (#23) en curso mide el drenaje, rechaza trabajo nuevo y demuestra ausencia de commits parciales, conexiones tardías, temporizadores o procesos huérfanos.
    > 

- S2 Roadmap rule 2 / docs/stack.md rules 6-8 (parent): controls whose owner already closed (CTRL-RESTORE-01 TE-017, CTRL-READY-01 / CTRL-SHUTDOWN-01 TE-016, and every other owner already merged) must be demonstrated complete, not deferred; only controls whose owner is still open (e.g. US-021 for OBS) may be `Diferido a`.
- S3 Constraints (parent): no new dependencies in backend/go.mod or frontend/package.json (stage 8 declares none).

- S4 Locking: "Eliminar requiere bloqueo."
- S5 Permanence: "No existe deshacer, rehacer, historial ni recuperación." / "No existe acción de restauración ni estado recuperable visible." / DoD: "No se expone ninguna recuperación en la interfaz de usuario."
- S6 Confirmed deletion: "Una eliminación confirmada retira el objeto de todos los editores y conexiones OBS y permanece tras reconexión."
- S7 Ordering: "Eliminación concurrente gana frente a comandos posteriores del objeto." / "Un comando aceptado antes de eliminar puede aplicarse; cualquier comando aceptado después se rechaza porque el objeto ya no existe."
- S8 Concurrent deletions: "Dos eliminaciones concurrentes producen un único resultado eliminado."
- S9 Cancel: "Cancelar antes de confirmar conserva el objeto y libera el bloqueo inmediatamente."
- S10 Authorization race: "Si el actor pierde autorización antes de confirmarse, la eliminación se rechaza."
- S11 Quota: "Eliminar la última referencia de un medio libera cuota lógicamente de inmediato según US-016."
- S12 Isolation: "Un tenant ajeno no puede confirmar existencia ni eliminación. El error posterior a eliminación no expone metadatos ni rutas del archivo." / DoD: "Dos tenants mantienen estados independientes."
- S13 Definition of Done: "Eliminación, cancelación, concurrencia, carrera de autorización, reconexión y cuota tienen pruebas."
- S14 CTRL-CONS-01 (owner TE-012 closed: full): "CTRL-CONS-01 — prueba de integración de US-010 (#23) confirma dominio y outbox en una transacción, fuerza una caída antes de publicar y verifica entrega posterior sin pérdida ni confirmación WebSocket fantasma."
- S15 CTRL-S3-01 (owner TE-013 closed: full): "CTRL-S3-01 — pruebas de US-010 (#23) interrumpen cada transición PostgreSQL/S3 y verifican que la reconciliación converge sin servir assets incompletos ni borrar contenido válido."
- S16 CTRL-IDEM-01 (owner TE-007 closed: full): "CTRL-IDEM-01 — reintentos de US-010 (#23) antes y después de timeout o reconexión producen un único efecto y la misma respuesta; un payload distinto con el mismo operation ID se rechaza y la retención acotada se prueba en su vencimiento."
- S17 CTRL-WEB-01 (owner TE-014 closed: full): "CTRL-WEB-01 — pruebas de US-010 (#23) cubren CSRF válido, faltante e inválido y Origin permitido, ausente y hostil, con rechazo antes del dominio, almacenamiento o upgrade WebSocket."
- S18 CTRL-TRACE-01 (owner TE-015 closed: full): "CTRL-TRACE-01 — recorrido instrumentado de US-010 (#23) conserva una correlación consultable desde aceptación por HTTP/WebSocket hasta dominio, PostgreSQL, outbox, actor, S3 o subproceso aplicable, con redacción verificada."
- S19 CTRL-RESTORE-01 (owner TE-017 closed: full): "CTRL-RESTORE-01 — una restauración de copias reales vinculadas a US-010 (#23) en entorno aislado verifica integridad PostgreSQL/assets, reconciliación y RPO/RTO observados sin exponer secretos."
- S20 CTRL-READY-01 (owner TE-016 closed: full): "CTRL-READY-01 — pruebas de proceso de US-010 (#23) distinguen vida y preparación durante inicio, caída de dependencias y cierre, y confirman que no se acepta trabajo cuando no está preparado."
- S21 CTRL-SHUTDOWN-01 (owner TE-016 closed: full): "CTRL-SHUTDOWN-01 — una prueba de señal con trabajo de US-010 (#23) en curso mide el drenaje, rechaza trabajo nuevo y demuestra ausencia de commits parciales, conexiones tardías, temporizadores o procesos huérfanos."

Out of scope (S1): "Papelera, recuperación, historial y eliminación programada." The editor WebSocket is US-017 and the OBS overlay access US-021 (both open), so S6 is proven up to the committed state, every snapshot read and the outbox delivery to the canvas actor.

### Design

- Route: US-008's object-mutation route gets one `objectMutations` entry, `"delete_object"` decoding `{object_id}` into `canvas.DeleteObject`; the handler is untouched (C2: one map line plus its decoder).
- A missing object keeps US-008's answer, `403 forbidden` with no detail, the same as another tenant's object (S12).
- Media: an image, video or audio object's content is its media reference. `CanvasStore.Apply` of a `DeleteObject` removes that reference in the same transaction and, if it was the asset's last one, marks the asset `deleting` and releases its used bytes, bumping the usage version and writing a `media_usage` outbox record, reusing `releaseIfUnreferenced` and `commitUsage`. TE-013's reconciler deletes the bytes. A delete locks the canvas `FOR NO KEY UPDATE` (`LockCanvasArea`), then the quota row, then the tenant, which is the media order canvas -> quota -> tenant (US-011 L5 deadlock).
- Editor: a delete action for the selected object takes its lock, asks for confirmation, deletes under the lock or cancels and releases it; there is no undo or restore control.

## Tasks

- [x] T1 S1-S3 — decompose S1 into T2..T7 in this document (each with linked S#, quoting S1 verbatim), then implement them test-first with work-unit commits. Route: worker. Commit: `936872f`
- [x] T2 S8, S11, S14, S15 — `CanvasStore` delete of a media object releases its reference and quota with a `media_usage` record in the same transaction; lock order canvas -> quota -> tenant. Route: worker, test-first. Commit: `3be4d4f`
- [x] T3 S4-S10, S12, S13, S16, S17 — `delete_object` on the object-mutation route; fake and PostgreSQL route tests (lock, cancel, order, concurrency, authorization race, reconnection, isolation, retries, CSRF/Origin). Route: worker, test-first. Commit: `4405df6`
- [x] T4 S11, S14, S15, S18 — media journeys over PostgreSQL and MinIO: quota freed by deleting the last reference, each interrupted PostgreSQL/S3 transition converging, crash before publish, trace. Route: worker, test-first. Commit: `477da53`
- [x] T5 S19-S21 — process tests in `cmd/server` (readiness gate, shutdown with a delete in flight) and the `cmd/backup` restore E2E (a deleted object and its released asset do not come back). Route: worker, test-first. Commit: `4822e6b`
- [x] T6 S4, S5, S9, S13 — editor delete action with lock, confirmation and cancel; no restore control; Vitest. Route: worker, test-first. Commit: `cf3119e`
- [x] T7 S1-S21 — `docs/stack.md` US-010 bullet, per-S verdicts. Route: worker. Commit: this commit (docs(us-010))

- [x ] T8 S1, L9 — C2 hand-merge of US-009 (feat/us-009-transform-objects, PR #92): resolve object route registration, editor panels, backup E2E seed and retroactive table so delete and transform both hold. Route: worker. Commit: `52fa0cb` (merge), `abe85d9` (origin/main b8cee5f, no tree change)

## Log

- L1 (user, verbatim): "empieza con la etapa 8, ya sabes, tu eres el orquestador y encargate de delegar subagentes y luego te informen su avance, te autorizo a que puedas mergear, dale con todo"
- L2 (T2 evidence, `3be4d4f`): `DeleteObject` query now `RETURNING kind, content` (`scripts/sqlc.sh generate`; `diff` exit 0); no migration needed (`delete_object` already in `canvas_outbox_kind_check`). RED `PEPICANVAS_REQUIRE_POSTGRES=1 go test -race -count=1 -run '...' ./internal/platform/postgres/`: `TestDeletingTheLastReferenceOfAMediaObjectReleasesItsQuota/{image,gif,video,audio}` "released asset state = ready, want deleting"; `TestDeletingAnObjectKeepsTheQuotaOfAssetsStillReferenced` "ReadyReference(first) = <nil>, want ErrNotFound"; `TestConcurrentDeletesUploadsAndDetachesCommit` "UsedBytes:240 ... want UsedBytes:0". `TestAFailedDeleteKeepsTheObjectItsReferenceAndItsQuota` passed before and after (preservation). GREEN: same tests plus `TestDeleteLeavesNoRecoverableState`, `TestEveryMutationKindSurvivesRestart`, `TestConcurrentObjectCompletions...` ok; whole package `./internal/platform/postgres/` ok (739s). Deletes lock the canvas `FOR NO KEY UPDATE` (`lockCanvasArea`), then the quota row, then the tenant; every other mutation keeps `LockCanvas`.
- L3 (T3 evidence, `4405df6`): RED `go test -race -count=1 -run TestDeleteObject ./internal/platform/httpapi/`: `TestDeleteObjectCommitsOnlyForTheLockHolder` "no lock: status = 400, want 409"; `TestDeleteObjectChecksOriginAndCSRFBeforeTheDomain` "object mutation status = 400, want 200" (unknown type). `TestDeleteObjectRejectsMalformedMutations` passed before too (unknown types were already 400). GREEN: one `objectMutations` entry plus `decodeDeleteObject`, the handler untouched; whole `./internal/platform/httpapi/` with `PEPICANVAS_REQUIRE_POSTGRES=1` ok (497s), including the PostgreSQL route tests (lock, cancel, order, 8 concurrent deletes -> one 200, authorization race for a revoked moderator and a deactivated tenant, tenant isolation, replay across a restart and retention).
- L4 (T4 evidence, `477da53`): GREEN first (T2 already in), so RED was taken in a scratch copy (`mktemp -d`, `git archive HEAD` with `canvas_store.go` and `db/canvas.sql.go` from `936872f`): `TestMediaObjectDeleteReleasesTheLastReferenceAtOnce` "UsedBytes:256 ... want UsedBytes:101"; `.../delete_fails_at_its_commit` "want a complete pass that purges 1"; `TestMediaObjectDeleteIsDeliveredAfterACrashBeforePublish` "media_usage records of the delete = 0, want 1"; `TestMediaObjectDeleteIsTracedToTheActor` "timed out waiting for the delete's records to be delivered". GREEN in the worktree: `-run TestMediaObjectDelete` ok. The four S3 transitions: commit failure (nothing changes), committed with a lost answer before the bytes are deleted (retry replays, reconciler purges), bytes deleted before the row purge, failing storage delete then recovery.
- L5 (T5 evidence, `4822e6b`): RED in scratch copies of `936872f`: `TestDeleteFollowsReadinessAndDrainsOnShutdown` "delete = {code:400 ...}"; `TestBackupAndRestoreEndToEnd` "create ... committed: 4 assets, 330 bytes" (the deleted object's asset was still ready and copied). GREEN: `PEPICANVAS_REQUIRE_POSTGRES=1 go test -race -count=1 -timeout 20m ./cmd/server/ ./cmd/backup/` ok (91.7s, 12.4s). The process test holds the canvas row from a test connection so the delete is in flight at the signal, then releases it during the drain window. `docs/backup-restore.md` has a per-consumer table without a US-010 row; that file is outside this task's edit surfaces (proposed row in the handoff).
- L6 (T6 evidence, `cf3119e`): `npm ci` first (no `node_modules`). RED `npx vitest run src/auth/deleteObject.test.ts src/editor/DeletePanel.test.tsx`: 10x "deleteObject is not a function", "Failed to resolve import ./DeletePanel"; with the wiring removed, `CanvasPanel` "deletes a selected object and shows the reloaded canvas" and `ModeratedCanvases` "offers a moderator the delete of a selected object" failed. GREEN: `npm run lint` 0, `npm run format:check` 0 (after `prettier --write` on the new test), `npx tsc -b` 0, `npx vitest run` 32 files / 662 tests passed. `deleteObject` is appended at the end of `src/auth/api.ts` and tested in its own file, and each editor gets one `DeletePanel` element, to keep the C2 merge with US-009 small. No Playwright run (not requested).
- L7 (T7, checks): `docs/stack.md` gets the US-010 bullet after US-020's, and US-011's "Borrar el objeto junto con su medio corresponde a las historias de objetos" now says US-010 does it; `scripts/check-control-contract.sh` OK. `gofmt -l` empty, `go vet ./...` 0. No change to `backend/go.mod`, `frontend/package.json` or `backend/migrations` (S3). Per-S verdicts: S4, S5, S7-S21 PASS by the T2-T6 tests; S6 PASS for every editor read, reconnection and the outbox delivery to the canvas actor; live delivery to open editors (WebSocket, US-017) and to OBS (US-021) waits for those open owners, the same as US-008 S11. S2: every control owner is closed, so nothing is deferred. Open follow-up outside this task's edit surfaces: `docs/backup-restore.md` per-consumer table needs a US-010 row.

- L8 (independent verify, 2026-12-22, at 82cc376): no blockers; S1-S21 met (S6 up to committed state; live push US-017, OBS US-021). Advisories accepted: media_usage outbox row precedes delete_object row; CanvasStore.Apply does not lock membership (pre-existing US-008 pattern). Added its four regression probes in media_delete_probe_test.go (delete vs detach race releases once, same-op conflict changes nothing, cross-tenant delete changes nothing, mixed-load lock order): 4/4 pass (100 s).
- L9 (parent, 2026-12-22): started `git merge origin/feat/us-009-transform-objects` (C2). Conflicts: backend/cmd/backup/main_test.go, backend/internal/platform/httpapi/objects.go, docs/backup-restore.md, frontend/src/editor/CanvasPanel.tsx, frontend/src/editor/CanvasPanel.test.tsx.
- L10 (T8 evidence, `52fa0cb`, then `abe85d9` merging origin/main b8cee5f with no tree change): resolutions: `objects.go` keeps `set_transform` and `delete_object` entries and both decoders; `CanvasPanel.tsx` renders `TransformPanel` then `DeletePanel` (the order of `ModeratedCanvases`), and its test keeps both the transform and the delete tests; `docs/backup-restore.md` keeps the US-009 and US-010 rows; `cmd/backup` E2E seeds US-009's transformed image/video with aspect columns and US-010's t2 o3/b2/r3 (aspect 50x50, t2 next_z 4) deleted before the backup: PendingOutbox 5 (op-t1-2, op-t1-3, op-t1-4 set_transform, op-t2-delete delete_object and media_usage), Purged 2 (a4 quarantined, b2 deleting), 3 assets / 310 bytes, placed objects with "t2 revision 2 next_z 4". `canvas_store.go` auto-merged: deletes use `lockForMutation` (canvas FOR NO KEY UPDATE -> quota -> tenant), `set_transform` uses `LockCanvas` then `requireAspect`, so both serialize on the canvas row; `DeleteObject` still `RETURNING kind, content` (aspect columns not needed); `scripts/sqlc.sh generate` + `diff` exit 0, no change. New interplay tests in `objects_delete_transform_postgres_test.go`: a transform before the delete applies and a valid or stretched transform after it is `403 forbidden` without naming the object, also after a fresh process; six transforms racing one delete under one lock: the delete commits once at the last revision and only transforms before it commit (both pass on the merged code; they pin merge interplay, so no RED).

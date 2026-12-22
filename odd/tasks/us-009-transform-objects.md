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

- [x] T1 S1-S3 — decompose S1 into T2..T7 in this document (each with linked S#, quoting S1 verbatim), then implement them test-first with work-unit commits. Route: worker. Commit: see T2-T7
- [ ] T2 S5,S6,S8,S12 — domain `canvas.Aspect` with the D1 rule (`CreateObject`, `Object`, `Fold`, outbox codec), migration `00014` with backfill and Down, `CanvasStore` persists, loads and enforces the aspect without effect on refusal, upload-created objects keep their decoded size. Route: worker. Commit:
- [ ] T3 S4-S11,S13-S16 — `set_transform` decoder and snapshot `aspect`; fake and PostgreSQL route tests: persistence, top z, refusals without order change, parallel objects, two holders, aspect, reconnection convergence, revoked/inactive/foreign, two tenants in parallel, three objects and two participants, CONS-01, IDEM-01, WEB-01, TRACE-01. Route: worker. Commit:
- [ ] T4 S18,S19 — process tests in `cmd/server`: a transform refused while starting and closing, liveness apart from readiness, and a signal with a transform in flight (drain, refusal of new work, no partial commit, no lock or timer left after restart). Route: worker. Commit:
- [ ] T5 S17 — `cmd/backup` E2E seeds a transformed image and video with their aspect and order and asserts them after restore. Route: worker. Commit:
- [ ] T6 S4-S9,S11 — editor: `setTransform` client, `aspect` in `CanvasObject`, transform panel that selects without a lock, transforms under the lock, keeps image/video aspect, retries with the same operation ID and reloads the confirmed state; Vitest. Route: worker. Commit:
- [ ] T7 all — `docs/stack.md` US-009 bullet, per-S verdicts. Route: worker. Commit:

## Log

- L1 (user, verbatim): "empieza con la etapa 8, ya sabes, tu eres el orquestador y encargate de delegar subagentes y luego te informen su avance, te autorizo a que puedas mergear, dale con todo"

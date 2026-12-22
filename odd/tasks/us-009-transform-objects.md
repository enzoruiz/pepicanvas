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

## Tasks

- [ ] T1 S1-S3 — decompose S1 into T2..Tn in this document (each with linked S#, quoting S1 verbatim), then implement them test-first with work-unit commits. Route: worker. Commit:

## Log

- L1 (user, verbatim): "empieza con la etapa 8, ya sabes, tu eres el orquestador y encargate de delegar subagentes y luego te informen su avance, te autorizo a que puedas mergear, dale con todo"

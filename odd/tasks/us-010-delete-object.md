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

## Tasks

- [ ] T1 S1-S3 — decompose S1 into T2..Tn in this document (each with linked S#, quoting S1 verbatim), then implement them test-first with work-unit commits. Route: worker. Commit:

## Log

- L1 (user, verbatim): "empieza con la etapa 8, ya sabes, tu eres el orquestador y encargate de delegar subagentes y luego te informen su avance, te autorizo a que puedas mergear, dale con todo"

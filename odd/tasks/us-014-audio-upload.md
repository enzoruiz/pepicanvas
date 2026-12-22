# US-014: [US-014] Cargar un audio reutilizable válido (#26)

Stage 8 of docs/roadmap.md. Branch `feat/us-014-audio-upload` from origin/main 8e060a0. Merge order: US-009 → US-010 (C2, resolve the object-route registration by hand) → US-014 (independent).

## Specs

- S1 Issue #26 body (verbatim, authoritative; later S# quote from it):

    > ### ID estable
    > 
    > US-014
    > 
    > ### Épica
    > 
    > EP-03 — Medios y almacenamiento
    > 
    > ### Persona principal
    > 
    > Streamer y moderador
    > 
    > ### Narrativa de resultado
    > 
    > Como participante autorizado, quiero cargar audio compatible para conservarlo como objeto reutilizable del editor.
    > 
    > ### Reglas de negocio
    > 
    > - MP3 y WAV.
    > - Máximo inclusivo 15 000 000 bytes y 60,000 segundos.
    > - Se inspecciona contenido real; el objeto de control persiste solo en editor.
    > 
    > ### Criterios de aceptación Dado/Cuando/Entonces
    > 
    > - Archivos válidos exactamente en ambos límites se aceptan.
    > - Exceder un byte o 0,001 segundos se rechaza.
    > - Se rechaza con una razón segura específica cualquier tipo real distinto, fallo de decodificación completa, duración que no pueda establecerse o contradicción entre propiedades declaradas y decodificadas que impida establecer formato o duración compatibles.
    > - Fallo o cancelación libera reserva y no deja archivo u objeto recuperable.
    > - Una carga exitosa crea un control persistente reutilizable en editor y ningún elemento visual en OBS.
    > - Recarga o reconexión conserva el objeto pero no inicia sonido.
    > - Solo actores autorizados cargan u obtienen el archivo; referencias cruzadas se rechazan.
    > 
    > ### Acceso, autorización y aislamiento
    > 
    > No se exponen archivos, metadatos, tokens ni URLs de audio mediante errores, a terceros ni en registros accesibles.
    > 
    > ### Errores, reconexión y concurrencia
    > 
    > No se exponen archivos, metadatos, tokens ni URLs de audio mediante errores, a terceros ni en registros accesibles.
    > 
    > ### Fuera de alcance
    > 
    > Mezcla, volumen por objeto, forma de onda y visualización en OBS.
    > 
    > ### Dependencias exactas
    > 
    > US-016, TE-001, TE-003, TE-005, TE-006.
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
    > - Formatos, límites, inspección, corrupción, cancelación, reconexión y dos tenants tienen pruebas.
    > - Ningún fallo deja contenido recuperable.
    > - OBS no muestra representación visual.
    > 
    > ### Trazabilidad
    > 
    > R14, R15, R23, R30, R31; X03.
    > 
    > #### Etiquetas de clasificación conservadas como metadatos del cuerpo
    > 
    > `type:user-story`, `status:proposed`, `priority:p1`, `epic:media`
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
    > CTRL-CONS-01 — prueba de integración de US-014 (#26) confirma dominio y outbox en una transacción, fuerza una caída antes de publicar y verifica entrega posterior sin pérdida ni confirmación WebSocket fantasma.
    > CTRL-S3-01 — pruebas de US-014 (#26) interrumpen cada transición PostgreSQL/S3 y verifican que la reconciliación converge sin servir assets incompletos ni borrar contenido válido.
    > CTRL-IDEM-01 — reintentos de US-014 (#26) antes y después de timeout o reconexión producen un único efecto y la misma respuesta; un payload distinto con el mismo operation ID se rechaza y la retención acotada se prueba en su vencimiento.
    > CTRL-WEB-01 — pruebas de US-014 (#26) cubren CSRF válido, faltante e inválido y Origin permitido, ausente y hostil, con rechazo antes del dominio, almacenamiento o upgrade WebSocket.
    > CTRL-RATE-01 — pruebas deterministas de US-014 (#26) alcanzan el límite por cuenta, sesión, streamer o IP aplicable, observan 429 o cierre documentado, verifican recuperación e independencia entre streamers.
    > CTRL-MEDIA-01 — muestras válidas, truncadas, sobredimensionadas, lentas y maliciosas de US-014 (#26) verifican límites de bytes, resolución, duración, streams, CPU, memoria, tiempo, procesos, salida y concurrencia, además de terminación de descendientes y limpieza temporal.
    > CTRL-TRACE-01 — recorrido instrumentado de US-014 (#26) conserva una correlación consultable desde aceptación por HTTP/WebSocket hasta dominio, PostgreSQL, outbox, actor, S3 o subproceso aplicable, con redacción verificada.
    > CTRL-RESTORE-01 — una restauración de copias reales vinculadas a US-014 (#26) en entorno aislado verifica integridad PostgreSQL/assets, reconciliación y RPO/RTO observados sin exponer secretos.
    > 

- S2 Roadmap rule 2 / docs/stack.md rules 6-8 (parent): controls whose owner already closed (CTRL-RESTORE-01 TE-017, CTRL-READY-01 / CTRL-SHUTDOWN-01 TE-016, and every other owner already merged) must be demonstrated complete, not deferred; only controls whose owner is still open (e.g. US-021 for OBS) may be `Diferido a`.
- S3 Constraints (parent): no new dependencies in backend/go.mod or frontend/package.json (stage 8 declares none).

## Tasks

- [ ] T1 S1-S3 — decompose S1 into T2..Tn in this document (each with linked S#, quoting S1 verbatim), then implement them test-first with work-unit commits. Route: worker. Commit:

## Log

- L1 (user, verbatim): "empieza con la etapa 8, ya sabes, tu eres el orquestador y encargate de delegar subagentes y luego te informen su avance, te autorizo a que puedas mergear, dale con todo"

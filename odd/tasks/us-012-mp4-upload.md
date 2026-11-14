# US-012 MP4 video upload (issue #25)

Worktree /home/enzo/projects/pepicanvas-us-012, branch feat/us-012-mp4-upload, base 40c9505 (origin/main).
Vertical slice over TE-005 (inspection), TE-006/US-016 (quota, uploads, S3, routes), TE-013 (reconciliation) and US-011 (object creation, content route, CanvasSurface): MP4/H.264 limits, safe rejection reasons, a persistent video object created atomically with the upload, authorized serving, and DOM rendering. Stage 7, in parallel with US-008 (#21), TE-016 (#44) and TE-017 (#45); merge order US-008 → TE-016 → US-012 → TE-017. No new dependencies in backend/go.mod or frontend/package.json.

## Specs

- **S1 — Formats.** "MP4 con H.264; audio opcional, exclusivamente AAC si está presente." / "Código de video distinto, contenedor distinto o audio presente no AAC se rechaza." / "MP4 sin audio se acepta."
- **S2 — Byte and duration limits.** "Máximo inclusivo 100 000 000 bytes y 60,000 segundos."
- **S3 — Frame limits.** "Cada fotograma tiene ≤2 073 600 píxeles; lado largo ≤1920 y lado corto ≤1080 en orientación vertical u horizontal."
- **S4 — Boundaries.** "Un video exactamente en todos los límites se acepta." / "Exceder un byte, 0,001 segundos, píxeles por fotograma o cualquiera de los lados se rechaza."
- **S5 — Real content.** "Se inspecciona contenido real."
- **S6 — Specific safe rejection.** "Se rechaza con una razón segura específica cualquier fallo de decodificación completa, propiedad compatible que no pueda establecerse o contradicción entre propiedades declaradas y decodificadas que impida establecer códec, duración, dimensiones o resolución compatibles."
- **S7 — Failure leaves nothing.** "Fallo o cancelación libera reserva y no deja archivo u objeto recuperable." / "Ningún archivo fallido es recuperable."
- **S8 — Persistent object.** "Una carga exitosa crea un objeto persistente con aspecto preservado; la reproducción no persiste entre sesiones."
- **S9 — Reconnection.** "Reconexión obtiene éxito confirmado o ausencia limpia."
- **S10 — Access.** "Acceso al archivo queda limitado al canvas y a su credencial OBS vigente." / "Se prueban descargas y renderizado de dos tenants; referencias intercambiadas se rechazan sin filtrar metadatos. No se registran URLs firmadas ni credenciales."
- **S11 — Definition of Done.** "Límites, orientaciones, códecs, audio opcional, corrupción, cancelación, reconexión y aislamiento tienen pruebas." / "Ningún archivo fallido es recuperable." / "Editor y OBS cargan el mismo objeto confirmado."
- **S12 — CTRL-CONS-01 (owner TE-012 closed: full).** "CTRL-CONS-01 — prueba de integración de US-012 (#25) confirma dominio y outbox en una transacción, fuerza una caída antes de publicar y verifica entrega posterior sin pérdida ni confirmación WebSocket fantasma."
- **S13 — CTRL-S3-01 (owner TE-013 closed: full).** "CTRL-S3-01 — pruebas de US-012 (#25) interrumpen cada transición PostgreSQL/S3 y verifican que la reconciliación converge sin servir assets incompletos ni borrar contenido válido."
- **S14 — CTRL-IDEM-01 (owner TE-007 closed: full).** "CTRL-IDEM-01 — reintentos de US-012 (#25) antes y después de timeout o reconexión producen un único efecto y la misma respuesta; un payload distinto con el mismo operation ID se rechaza y la retención acotada se prueba en su vencimiento."
- **S15 — CTRL-WEB-01 (owner TE-014 closed: full).** "CTRL-WEB-01 — pruebas de US-012 (#25) cubren CSRF válido, faltante e inválido y Origin permitido, ausente y hostil, con rechazo antes del dominio, almacenamiento o upgrade WebSocket."
- **S16 — CTRL-RATE-01 (owner TE-014 closed: full).** "CTRL-RATE-01 — pruebas deterministas de US-012 (#25) alcanzan el límite por cuenta, sesión, streamer o IP aplicable, observan 429 o cierre documentado, verifican recuperación e independencia entre streamers."
- **S17 — CTRL-MEDIA-01 (owner TE-005 closed: full).** "CTRL-MEDIA-01 — muestras válidas, truncadas, sobredimensionadas, lentas y maliciosas de US-012 (#25) verifican límites de bytes, resolución, duración, streams, CPU, memoria, tiempo, procesos, salida y concurrencia, además de terminación de descendientes y limpieza temporal."
- **S18 — CTRL-TRACE-01 (owner TE-015 closed: full).** "CTRL-TRACE-01 — recorrido instrumentado de US-012 (#25) conserva una correlación consultable desde aceptación por HTTP/WebSocket hasta dominio, PostgreSQL, outbox, actor, S3 o subproceso aplicable, con redacción verificada."
- **S19 — CTRL-RESTORE-01 (owner TE-017 open, same stage).** "CTRL-RESTORE-01 — una restauración de copias reales vinculadas a US-012 (#25) en entorno aislado verifica integridad PostgreSQL/assets, reconciliación y RPO/RTO observados sin exponer secretos." Declared `Diferido a TE-017` while #45 is open.
- **S20 — Stage rules.** "Trabajá solo en este worktree y en esta rama" / "Nunca mergees ni pushees a main; el merge lo decido yo." / "No agregues dependencias a backend/go.mod ni a frontend/package.json: alcanza con pgx, minio-go y mediaexec, que ya están en main."

Out of scope (issue): "Recorte, deformación, recuperación de posición y formatos distintos de MP4/H.264." Synchronized playback belongs to US-013; OBS overlay access with its credential to US-021; the editor WebSocket to US-017.

## Design

- Limits: `MaxVideoBytes` 100 000 000, `MaxVideoDuration` 60 s; `MaxWidth`/`MaxHeight`/`MaxPixels` become `MaxVideoLongSide` 1920, `MaxVideoShortSide` 1080 and `MaxVideoPixels` 2 073 600, checked on max/min of the sides so both orientations share them.
- Container: ffprobe's ISO family alone admits MOV and 3GP, so a video is MP4 only when the staged file's first 512 bytes sniff as `video/mp4` with `http.DetectContentType` (an `ftyp` box with an `mp4*` brand), the same rule the content route applies; else `unsupported_kind`. WebM/VP9 is no longer classified (`unsupported_kind`). Audio-only ISO media keeps its current classification (US-014).
- Declared vs decoded: video validates its declared metadata first, then a frame probe decodes the video stream; every decoded frame must measure exactly the declared size and the decoded count must equal the declared `nb_frames` (required), else `invalid_metadata`. Then the full `ffmpeg -f null` decode with the stderr rule. Durations must keep agreeing across format and streams (TE-005 rule).
- Object: a non-replacing video upload completes with `Complete.Object` and its decoded size; `MediaStore` creates a `canvas.KindVideo` object (ID = asset ID, content = reference, `canvas.Fit`), as for images. Playback is not stored; resync already reports video objects stopped.
- HTTP: upload accepts declared `video/mp4`; another `video/*` → `422 unsupported_kind`, a declared video above 100 000 000 bytes → `422 input_too_large`, both before reserving. The upload handler extends its own read and write deadlines so a 100 000 000-byte body is not cut by the server's 30 s timeouts (cmd/server untouched, TE-016 edits it). The content route serves ready video whose bytes sniff `video/mp4`, full body, no ranges.
- UI: MediaPanel declares `video/mp4` and explains video limits; CanvasSurface renders `video` objects as a muted, paused `<video>` hidden until its first frame loads.

## Tasks

| ID | Specs | Route | Status | Commit |
|---|---|---|---|---|
| T1 | S1-S6, S17 | test-first: video limits, MP4 sniff, WebM rejection, video frame probe, real-tool samples at the boundaries | pending | |
| T2 | S7-S9, S12-S14 | test-first: video `Complete.Object`, `canvas.KindVideo` object in `MediaStore`, outbox, replay, reconciliation | pending | |
| T3 | S6, S7, S10, S14-S16, S18 | test-first: upload content types, size gate, deadlines, content route for video, two tenants, trace | pending | |
| T4 | S8, S9, S11 | test-first: MediaPanel video type and reasons, CanvasSurface `<video>`, e2e | pending | |
| T5 | S11-S20 | docs/stack.md, issue control lines, full checks, review assess | pending | |

## Log

- **L1** (user, 2026-11-14): "Empezá el desarrollo del issue US-012 (gh issue view 25). Trabajá solo en este worktree y en esta rama, que ya está creada desde origin/main (40c9505). Leé docs/roadmap.md (etapa 7, «Dependencias por etapa» y las reglas) y docs/stack.md antes de empezar, y seguí ODD: abrí el tracker en odd/tasks/ y desarrollá con test-first y commits de work-unit en esta rama. Nunca mergees ni pushees a main; el merge lo decido yo. El orden de merge de la etapa es US-008 → TE-016 → US-012 → TE-017. No agregues dependencias a backend/go.mod ni a frontend/package.json: alcanza con pgx, minio-go y mediaexec, que ya están en main."
- **L2** (evidence, exploration): video plumbing exists from TE-005: `classifyISOBaseMedia`/`classifyVideo` (h264 + optional aac, durations must agree), `canvas.KindVideo`, migrations already allow `video` objects (00001), resync reports video playback stopped. Gaps: limits 250 MiB/3840/600 s, WebM accepted, MOV/3GP share ffprobe's ISO family, no video frame probe, `createsObject` image-only, upload route accepts only image types, content route 404s video, CanvasSurface renders only text/image, server `ReadTimeout`/`WriteTimeout` 30 s. Owners: TE-012, TE-013, TE-007, TE-014, TE-005, TE-015 closed; TE-017 #45 open. ffmpeg 6.1.1 with libx264/aac, Docker available. Measured: 1080p30 60 s ultrafast 89 MB decodes in 6.8 s CPU (multi-thread) and the frame probe in 2.6 s, output 135 KB.

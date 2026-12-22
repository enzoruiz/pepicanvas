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
- S4 Formats and limits (from S1): "MP3 y WAV." / "Máximo inclusivo 15 000 000 bytes y 60,000 segundos."
- S5 Boundaries (from S1): "Archivos válidos exactamente en ambos límites se aceptan." / "Exceder un byte o 0,001 segundos se rechaza."
- S6 Real content and specific rejection (from S1): "Se inspecciona contenido real" / "Se rechaza con una razón segura específica cualquier tipo real distinto, fallo de decodificación completa, duración que no pueda establecerse o contradicción entre propiedades declaradas y decodificadas que impida establecer formato o duración compatibles."
- S7 Failure leaves nothing (from S1): "Fallo o cancelación libera reserva y no deja archivo u objeto recuperable." / "Ningún fallo deja contenido recuperable."
- S8 Editor-only control (from S1): "el objeto de control persiste solo en editor." / "Una carga exitosa crea un control persistente reutilizable en editor y ningún elemento visual en OBS." / "OBS no muestra representación visual."
- S9 Reload and reconnection (from S1): "Recarga o reconexión conserva el objeto pero no inicia sonido."
- S10 Access (from S1): "Solo actores autorizados cargan u obtienen el archivo; referencias cruzadas se rechazan." / "No se exponen archivos, metadatos, tokens ni URLs de audio mediante errores, a terceros ni en registros accesibles."
- S11 Definition of Done (from S1): "Formatos, límites, inspección, corrupción, cancelación, reconexión y dos tenants tienen pruebas."
- S12 CTRL-CONS-01 (owner TE-012 closed: full), S1 line verbatim.
- S13 CTRL-S3-01 (owner TE-013 closed: full), S1 line verbatim.
- S14 CTRL-IDEM-01 (owner TE-007 closed: full), S1 line verbatim.
- S15 CTRL-WEB-01 (owner TE-014 closed: full), S1 line verbatim.
- S16 CTRL-RATE-01 (owner TE-014 closed: full), S1 line verbatim.
- S17 CTRL-MEDIA-01 (owner TE-005 closed: full), S1 line verbatim.
- S18 CTRL-TRACE-01 (owner TE-015 closed: full), S1 line verbatim.
- S19 CTRL-RESTORE-01 (owner TE-017 closed: full, per S2), S1 line verbatim.

Out of scope (S1): "Mezcla, volumen por objeto, forma de onda y visualización en OBS." Synchronized playback belongs to US-013/US-015; OBS overlay access with its credential to US-021.

## Design

- Limits: `MaxAudioBytes` 15 000 000, `MaxAudioDuration` 60 s. Only MP3 (`mp3` demuxer, `mp3` codec) and WAV (`wav` demuxer, PCM codecs) are audio; FLAC, Ogg and M4A become `unsupported_kind`. The staged bytes must also sniff as the content route will serve them (`media.SniffAudio`: an `ID3` tag or an MPEG Layer III frame header for MP3, `RIFF....WAVE` for WAV), else `unsupported_kind`.
- Duration from the decoded content: the probe reads the stream `sample_rate` and `time_base`; an audio sample probe (`ffprobe -show_frames`, `frame=duration,nb_samples`) decodes every frame; each frame's duration must be its samples at the declared rate, and the decoded duration is the sum of samples over the rate. The declared (container) duration may exceed it by at most the MP3 gapless trim the LAME tag can declare (4095 + 4095 samples; none for WAV), with 1 ms slack either way; otherwise `invalid_metadata` (truncated MP3, lying Xing header). The limits apply to the decoded duration, so an MP3 encoded at exactly 60.000 s is accepted although ffprobe declares 60.024 s. A declared duration whose lower bound already exceeds the limit is rejected before decoding. A sample probe that overflows the output budget lists more frames than any audio within the limits has: `invalid_metadata`. Then the full decode with the stderr rule.
- Object: a non-replacing audio upload completes with `Complete.Object` and no size; `MediaStore` creates a `canvas.KindAudio` object (ID = asset ID, content = reference) at a fixed 1x1 transform at the origin, on top, with its `create_object` outbox record. The surface never draws it; playback is not stored (resync already reports audio stopped).
- HTTP: upload accepts declared `audio/mpeg` and `audio/wav`; another `audio/*` -> `422 unsupported_kind`, a declared audio above 15 000 000 bytes -> `422 input_too_large`, both before reserving. The content route serves ready audio whose bytes sniff as MP3 or WAV, full body.
- UI: MediaPanel declares `audio/mpeg` and `audio/wav` (WAV aliases `audio/x-wav`, `audio/wave`, `audio/vnd.wave` normalized), refuses other `audio/*` as `unsupported_kind`, explains audio limits. `CanvasSurface` renders no element for audio (editor and OBS alike); the editor lists each audio object as a control with a native `<audio controls preload="none">` that never autoplays.

## Tasks

- [x] T1 S1-S3 — decompose S1 into T2..Tn in this document (each with linked S#, quoting S1 verbatim), then implement them test-first with work-unit commits. Route: worker. Commit: T2-T7
- [x] T2 S4-S6, S11, S17 — inspection: audio limits, MP3/WAV only, staged sniff, decoded-duration sample probe, contradiction rule, real-tool samples (valid at both limits, over by one byte / 1 ms, other formats, truncated, corrupt, lying header, slow) under a delegated cgroup. Route: worker, test-first. Commit: `964dd3f`
- [x] T3 S7-S9, S12-S14 — audio `Complete.Object`, `canvas.KindAudio` object in `MediaStore`, outbox, replay, reconciliation. Route: worker, test-first. Commit: `c54f4ba`
- [x] T4 S6, S7, S10, S14-S16, S18 — upload content types and declared limit, content route for audio, two tenants, CSRF/Origin, rate, trace. Route: worker, test-first. Commit: `75120ea`
- [x] T5 S8, S9, S11 — MediaPanel audio types and reasons, CanvasSurface draws no audio, editor audio controls. Route: worker, test-first. Commit: `ea1d3f6`
- [x] T6 S19 — cmd/backup restore E2E with a ready audio asset and its object restored byte for byte. Route: worker, test-first. Commit: `5aadf09`
- [x] T7 S11-S19 — docs/stack.md US-014 bullet and the content-route sentence, focused checks. Route: worker. Commit: `7aa1382`

- [x] T8 S1, L8 — accept MP3 whose only extra stream is an attached picture (`disposition.attached_pic=1`), ignoring it; any other extra stream still rejected. Route: worker. Commit: `743f10d`

- [x] T9 S6, S17, L10 — WAV structure: walk the RIFF chunks; exactly one `fmt ` and one `data` chunk, every chunk inside the file and the walk ending exactly at EOF (pad byte allowed); otherwise `invalid_metadata`. Route: worker. Commit: `cc8996f`

- [x] T10 S6, S17, L12 — regression rows from the re-verify (real tools: RIFF size 0xFFFFFFFF, WAV id3 cover, 8 PNG covers, cover + lying Xing, cover at 60.001 s; chunk walk: JUNK 0xFFFFFFFF after data, data one byte past EOF, odd unknown chunk with pad). Route: worker. Commit: `fc67229`

- [x] T11 S1-S3, L14 — merge origin/main (US-009 #92 transforms + aspect/migration 00014, US-010 #93 delete, CI timeout #94) into US-014: resolve conflicts so audio upload, transform and delete all hold. Route: worker. Commit: `7a1706a`

- [x] T12 S1, L16 — editor: each audio in the audio list gets US-010's delete action (same lock + confirmation + no undo, DeletePanel flow), on the own canvas and moderated canvases; transform stays hidden for audio. Route: worker. Commit: `6a29e40`

## Log

- L1 (user, verbatim): "empieza con la etapa 8, ya sabes, tu eres el orquestador y encargate de delegar subagentes y luego te informen su avance, te autorizo a que puedas mergear, dale con todo"
- L2 (T2 evidence, worker): RED unit (stubs for `SniffAudio`, `sampleCommand`, `gapless`): `TestDefaultLimitsMatchApprovedMVPMatrix` "audio/video byte limits = 52428800/100000000, want 15000000/100000000"; `TestSniffAudioNamesOnlyMP3AndWAV` 6 rows `= "", want "audio/mpeg"|"audio/wav"`; mediaexec 49 failing cases, e.g. `TestNormalizeProbeRejectsDisallowedAndContradictoryStreams/FLAC` "error = nil, want unsupported_media", `.../audio_without_a_sample_rate` "want invalid_probe", `TestInspectAudioEstablishesTheDecodedDurationWithinTheLimits/MP3_decoding_to_exactly_60.000_s` "media duration exceeds the allowed limit", `/truncated_MP3_decodes_shorter_than_declared` "rejection code = duration_exceeded, want invalid_metadata", `/WAV_probe_over_MP3_bytes` "error = <nil>, want unsupported_kind". RED real tools (new `TestRealToolsAudioLimits` against a `git archive HEAD` copy): 12 failures, e.g. 15 000 001-byte MP3, 60.001 s MP3/WAV, FLAC, Ogg, M4A, leading junk, truncated MP3 and lying Xing header all accepted (`error = <nil>`), at-limit MP3 reported 60.024 s. GREEN: `PEPICANVAS_REQUIRE_POSTGRES=1 go test -race -count=1 -timeout 20m ./internal/media/ ./internal/platform/mediaexec/` ok; real tools under a delegated cgroup (`systemd-run --user --scope -p Delegate=yes` + helper that moves the shell to a leaf and enables `cpu memory pids` on a sibling root, compiled `mediaexec.test` run from its package dir): `TestRealToolsAudioLimits` 22/22, `TestRealToolsAudioInspectionThatRunsOutOfTimeLeavesNothing` (timeout, no staging, no owned cgroup), `TestPinnedRealMediaFixtures` (FLAC/Ogg/M4A fixtures now `unsupported_kind`), image/video real-tool tests and `TestCgroupRunnerIntegration` PASS. Measured: an LAME MP3 of exactly 60.000 s declares 60.024 s and decodes 2 880 000 samples; a truncated Xing MP3 decodes with exit 0 and no stderr, so only the decoded samples reveal it. An MP3 with cover art (attached picture = video stream) stays `unsupported_kind` (TE-005 behaviour, pinned by a real sample; see open question).
- L3 (T3 evidence, worker): RED (no production change yet) 16 failing cases: `TestValidateCommandAcceptsWellFormedCommands` "Complete{Kind:audio, Object:true} = only an image, GIF or video completion has an object, want nil"; `TestUploadCreatesItsAudioControl/*` "Upload = {... ObjectID: Kind:audio ...}, want ObjectID = AssetID"; `TestReconcilerConvergesAfterEveryAudioUploadInterruption/*` (5 transitions) "retry after the crash/cleanup ... ObjectID: , want a new asset and object"; `TestMediaCompleteWithAudioObjectCreatesAnAudioControlAndRecord`, `TestMediaCompleteWithObjectAfterRetentionCreatesNothing/audio`, outbox `TestImageObjectCommittedBeforeACrashIsDeliveredOnceAfterRestart/audio_control` and `TestImageObjectFailedAtCommitNeverReachesTheHub/audio` "invalid command: only an image, GIF or video completion has an object"; s3 `TestReconcileConvergesAfterEveryAudioUploadInterruption` "canvas objects = [], want one audio object", `TestAudioUploadsOverS3LeaveNothingRecoverable` "with canvas objects [], want the asset's object". GREEN: `PEPICANVAS_REQUIRE_POSTGRES=1 go test -race -count=1 -timeout 20m ./internal/media/ ./internal/canvas/ ./internal/platform/postgres/ ./internal/outbox/ ./internal/platform/s3/` ok (postgres 705 s); `TestUploadsOverS3WithRealInspector` under the delegated cgroup 7/7 incl. "MP3 creates its audio control" (and a truncated MP3 leaves nothing) and "WAV creates its audio control". Test-only refactor: the US-012 video reconcile tests (media and s3) became one helper run for video and audio; `video_reconcile_test.go` renamed `object_reconcile_test.go`.
- L4 (T4 evidence, worker): RED 9 failing tests: the 7 new `media_audio_postgres_test.go` tests (declared types, byte limit at 15 000 000 over TCP, failures, two-tenant serving, retries/reconnection, Origin/CSRF, rate) "status = 400, want 201: bad_request" for a declared `audio/mpeg`/`audio/wav`; `TestMediaServesOnlyReadyImages/audio` "content = 404, want 200"; `TestMediaAudioUploadIsTracedAcrossEveryBoundary` "status = 400, want 201". GREEN: `PEPICANVAS_REQUIRE_POSTGRES=1 go test -race -count=1 -timeout 20m ./internal/platform/httpapi/ ./cmd/server/` ok. Test-only refactor: the US-012 trace test became `traceUploadAcrossEveryBoundary` run for video and audio (`media_video_trace_postgres_test.go` renamed `media_trace_postgres_test.go`); the audio trace has the ffprobe metadata and sample probes and the ffmpeg decode as subprocess spans and delivers the usage records and the audio control. Refused declared types include `audio/x-wav`, `audio/wave` and `audio/mp3`: the editor normalizes those aliases (T5).
- L5 (T5 evidence, worker): `npm ci` first (node_modules absent). RED 34 failing Vitest cases (`uploadMedia` declares `audio/mpeg`/`audio/wav`, normalizes `audio/x-wav`, `audio/wave`, `audio/vnd.wave`, `audio/mp3` and refuses FLAC/Ogg/MP4/AAC/WebM/M4A audio before any request; MediaPanel audio limit messages for MP3 and WAV, FLAC refused unsent, the general unsupported message names MP3 or WAV; `CanvasSurface` "draws no element for an audio object"; `CanvasPanel` lists an audio object as a control) and `AudioControls.test.tsx` failing to import; the moderated-canvas audio test, written after the change, failed against the HEAD `ModeratedCanvases.tsx` (1 failed, 19 passed). GREEN: `npm run lint` 0, `npm run format:check` 0, `npx tsc -b` 0, `npx vitest run` 31 files / 671 tests passed. Changed behaviour pinned in existing tests: `audio/mpeg` is no longer sent undeclared, and the "general message" case now uses an undeclared file. No e2e: the browser runner has no object storage or cgroup (as US-011/US-012).
- L6 (T6 evidence, worker): RED: `TestBackupAndRestoreEndToEnd` with the US-014 assertions and the old seed failed "restored asset states = [a1=ready a2=ready a3=pending b1=ready]" (no audio asset). The seed gains, in tenant t2, a ready `audio` asset `b2` (40 bytes starting with an ID3 tag), its reference `r2` and the audio control `o3` at 0,0 1x1; t2 usage 50 bytes; the create line becomes 4 assets / 350 bytes. GREEN: `PEPICANVAS_REQUIRE_POSTGRES=1 go test -race -count=1 -timeout 20m ./cmd/backup/` ok: the restore is `PASS`, every table matches the backup point, no integrity check reports violations, `t2/o3=r2>b2:audio:media/t2/c1/b2` resolves to the ready audio, its transform stays `0,0:1x1`, and `b2` is restored byte for byte with its owner. `docs/backup-restore.md` (its consumer table) is outside this task's edit surfaces: proposed row returned to the parent.
- L7 (T7, worker): `docs/stack.md` gains the US-014 bullet after US-012 (formats, limits, sniff rule, decoded duration and contradiction rule, declared types, audio control and its transform, content route, editor controls, out of scope, every control demonstrated); the US-011 sentence now reads "de un asset no listo o liberado responde el mismo `404`; desde US-014 la ruta sirve también el audio `ready`", and the DOM renderer line says an `audio` object has no visual element. `sh scripts/check-control-contract.sh` "OK: contrato de controles válido"; `git diff --check` clean; backend `gofmt -l .` empty, `go vet ./...` 0. The full suite is left to the parent.
- L8 (user decisions, 2026-12-22, via question): MP3 with embedded cover art -> "Aceptarlos e ignorar la carátula (Recomendado)". Native editor player -> "Mantener el reproductor nativo (Recomendado)".
- L9 (T8 evidence, worker): RED (with an `audioDecodeCommand` stub that returned the old decode): 3 accepted-matrix rows "NormalizeProbe() error = media format is unsupported, want nil" (MP3 with a JPEG cover, a PNG cover before the audio, two covers); `.../attached_picture_as_an_audio_stream` "error = nil, want unsupported_media"; command specs for the metadata probe (`stream_disposition=attached_pic`) and the new audio decode (`-map 0:a:0`); 11 `TestInspectAudioEstablishesTheDecodedDurationWithinTheLimits` rows "audio decode maps [... -map 0:v? -map 0:a? ...], want only the audio stream" and `/MP3_with_cover_art` rejected; real tools under the delegated cgroup `TestRealToolsAudioLimits/MP3_with_a_{JPEG,PNG}_cover` "Inspect() error = media kind is unsupported (unsupported_kind), want nil". GREEN: the metadata probe asks `stream_disposition=attached_pic`; for `mp3` only, video streams with `attached_pic=1` are dropped before classification (an audio stream marked attached is rejected); audio decodes with `-map 0:a:0`; StreamCount still counts the cover, so `MaxStreams` bounds the pictures. Still rejected (unit rows): a non-attached video stream in MP3, cover plus a video stream, cover plus two audio streams, only a cover, WAV with a cover. `PEPICANVAS_REQUIRE_POSTGRES=1 go test -race -count=1 -timeout 20m ./internal/platform/mediaexec/` ok; real tools in the delegated cgroup: `TestRealToolsAudioLimits` 24/24 (cover MP3s accepted at 1 s, 2 streams), pinned fixtures, image, video, timeout and `TestCgroupRunnerIntegration` PASS; `gofmt -l` empty, `go vet ./...` 0. The MP3 muxer turns any video stream into an attached picture, so a real MP3 with a non-attached video cannot be generated: that case is unit-only. No httpapi change: the whole file stays one audio asset served as `audio/mpeg`.
- L10 (independent verify at b8702a7, 2026-12-22): blocker S6/S17 — a 120 s WAV with a second 1 s `data` chunk is accepted as 1 s (ffmpeg reads the last data chunk, other readers the first). Also: extra PCM after the data chunk is accepted and stored (W6). Opened T9. Accepted as-is (conservative, documented): headerless VBR MP3 under 60 s rejected as invalid_metadata; LAME MP3 missing up to ~170 ms accepted; headerless CBR MP3 from exactly 60.000 s input rejected (encoder delay). T8 (743f10d) not yet verified.
- L11 (T9 evidence, worker, `cc8996f`): RED (with a `wavChunksWellFormed` stub returning nil): `TestWAVChunksAreWellFormed` 15 crafted-byte rows failed "want invalid_frames" (two data chunks, two fmt chunks, data before fmt, no fmt, no data, data past EOF, garbage after data, PCM after a shorter data chunk, odd chunk without pad byte, RIFF size short of/past the file, bytes after the RIFF chunk, not WAVE, only a header, short header); `TestInspectAudioEstablishesTheDecodedDurationWithinTheLimits/WAV_with_{a_second_data_chunk,bytes_past_its_data_chunk}` accepted; real tools under the delegated cgroup: `TestRealToolsAudioLimits/WAV_with_a_second_data_chunk` (120 s s16 mono 8 kHz + 1 s data chunk, RIFF size updated) and `/WAV_with_PCM_past_its_data_chunk` (data declares 30 s, 90 s of PCM follow) "error = <nil>, want invalid_metadata", `/truncated_WAV` "decode_failed, want invalid_metadata". GREEN: new `wavchunks.go` walks the chunks without reading their data; `checkStagedAudio` runs it on a staged WAV, so the rejection precedes every tool run; MP3 unchanged. `PEPICANVAS_REQUIRE_POSTGRES=1 go test -race -count=1 -timeout 20m ./internal/platform/mediaexec/` ok; real tools in the cgroup `TestRealToolsAudioLimits` 26/26, incl. "ffmpeg WAV with its LIST chunk" accepted at 60.000 s and the JUNK-padded 15 000 000-byte WAV accepted; pinned fixtures (ffmpeg WAV), image, video, timeout and `TestCgroupRunnerIntegration` PASS; `gofmt -l` empty, `go vet ./...` 0; check-control-contract OK. Behaviour change: a truncated WAV is now `invalid_metadata` (its RIFF size no longer matches) instead of `decode_failed`. The adapter unit fixture `wavHead` became a well-formed fmt+data WAV.
- L12 (re-verify T8+T9 at 0bac092, 2026-12-22): no blockers, S1-S19 and L8 met. mediaexec/outbox/s3/cmd/backup ok; postgres ok after rerunning one reaper-contention test; vitest 671. 37 real-tool probes match the rules; wavchunks.go arithmetic sound. Advisory: stack.md claimed the cover is never decoded (ffprobe/ffmpeg still decode it; a 16000x16000 PNG used ~800 MB RSS outside a cgroup) — wording corrected; odd data chunk without pad byte rejected (conservative, kept).
- L13 (T10 evidence, worker, `fc67229`): test-only rows, no production change. Real tools in the delegated cgroup: WAV with RIFF size 0xFFFFFFFF -> `invalid_metadata`; WAV with an `id3 ` chunk holding a PNG cover (ffmpeg's WAV muxer refuses a second stream, so the chunk is built from an MP3's ID3 tag; ffprobe lists the cover as an attached picture) -> `unsupported_kind` (WAV not widened); MP3 with 8 PNG covers (9 streams) -> `stream_count_exceeded`; covered MP3 whose Xing header says 59 s of 61 s -> `invalid_metadata`; covered MP3 at 60.001 s -> `duration_exceeded`; new `TestRealToolsAudioHugeCoverExhaustsTheCgroup`: a 16000x16000 rgb24 PNG cover (pal8 decodes within 512 MiB and was accepted) -> `resources_exceeded` in 3.5 s, staging removed. Chunk walk: JUNK of 0xFFFFFFFF after data rejected, data one byte past EOF rejected, odd unknown chunk with its pad byte accepted. Each row caught a temporary mutation of mediaexec, restored afterwards (`/tmp/us014-bin/mutate.py`; `git diff` showed only test files after): M1 drop the RIFF size check -> 0xFFFFFFFF row "error = <nil>"; M2 drop WAV covers like MP3 -> id3 row "error = <nil>"; M3 count only the audio stream -> 8-cover row "error = <nil>"; M4 disable the duration contradiction -> lying-Xing row "duration_exceeded, want invalid_metadata"; M5 decoded duration minus 1 ms -> 60.001 s row "error = <nil>"; M6 drop the chunk bound and stop at a short Discard -> both past-EOF unit rows "error = nil"; M7 drop the pad byte -> padded row "media frame metadata is invalid, want nil"; M8 4 GiB memory limit -> huge-cover row "error = <nil>". GREEN: `PEPICANVAS_REQUIRE_POSTGRES=1 go test -race -count=1 -timeout 20m ./internal/platform/mediaexec/` ok; cgroup run `TestRealToolsAudioLimits` 31/31, huge cover, timeout, pinned fixtures, image, video, `TestCgroupRunnerIntegration` PASS; `gofmt -l` empty, `go vet` ok.
- L14 (parent, 2026-12-22): started `git merge origin/main` (bcce9c2). Conflicts: backend/cmd/backup/main_test.go, backend/internal/media/object_reconcile_test.go, backend/internal/platform/postgres/media_object_test.go, backend/internal/platform/postgres/media_store.go, docs/backup-restore.md, docs/stack.md, frontend/src/editor/CanvasPanel.tsx, frontend/src/editor/ModeratedCanvases.tsx.
- L15 (T11 evidence, worker, merge `7a1706a`): resolutions. `media_store.go` `createMediaObject`: image/GIF/video get `canvas.Fit` and `Aspect` = decoded size (US-009); the audio control stays at `canvas.ControlTransform` with the zero `Aspect`, as `canvas.Validate` (aspect only for image/video) and migration 00014's CHECK (`ELSE aspect_width IS NULL AND aspect_height IS NULL`) require. `object_reconcile_test.go`: the video/audio helper gains `aspect` (video 1080x1920, audio none). `media_object_test.go`: the retention table expects `Aspect{size,size}` (zero for audio). `media_delete_test.go`: the audio helper now uses US-014's real `Complete{Kind: audio, Object: true}` instead of a hand-made audio object, so `TestDeletingTheLastReferenceOfAMediaObjectReleasesItsQuota/audio` covers deleting the upload's control (asset `deleting`, bytes released). Silent conflicts caught by `go vet`: `media/uploads_test.go` `imageObject(..., smallImage)` and s3 `wantObject` audio calls gain the aspect argument. `cmd/backup/main_test.go`: t2 keeps US-010's deleted image o3/r3/b2 (20 B); the audio control becomes o4 (z 4, ref r2, asset b3 40 B, aspect NULL); t2 next_z 5, usage 70 before / `50/1` after the delete; report 4 assets / 350 bytes, PendingOutbox 5, Purged 2; restored t2 objects o1,o2,o4, references r1,r2, assets b1,b3; audio control `t2/o4@0,0:1x1 aspect none`. Docs: backup-restore keeps the US-009, US-010 and US-014 rows (US-014 notes "sin aspecto"); stack.md keeps US-014's 404/audio sentence and takes US-010's "US-010 borra el objeto junto con su referencia", and the US-014 bullet says the control has no aspect. Frontend: AudioControls, TransformPanel and DeletePanel all wired in CanvasPanel and ModeratedCanvases; US-009 D1 lets audio resize freely on the backend, but an audio object has no surface element, so it cannot be selected and neither panel appears for it (unchanged; deleting an audio control from the UI is not offered — open question for the parent). Checks: `scripts/sqlc.sh generate` 0 and `diff` 0; `gofmt -l .` empty; `go vet ./...` 0; `PEPICANVAS_REQUIRE_POSTGRES=1 go test -race -count=1 -timeout 30m ./...` exit 0, 38 packages ok (postgres 519 s, media 199 s, cmd/backup 59 s), no reaper rerun needed; mediaexec unchanged by the merge, so no cgroup run; frontend lint 0, format:check 0, `tsc -b` 0, vitest 762 passed (node_modules current, no `npm ci`); check-control-contract OK.
- L16 (user decision, 2026-12-22, via question after T11): audio controls are never drawn, so they cannot be selected and the editor shows neither delete nor transform for them -> "Agregar «Eliminar» en la lista de audios antes de mergear (Recomendado)": each listed audio gets the delete action with US-010's confirmation and lock; transform stays hidden. PR #95 CI was green on c30bff3 before this task.
- L17 (T12 evidence, worker, `6a29e40`): RED `npx vitest run src/editor/AudioControls.test.tsx src/editor/DeletePanel.test.tsx src/editor/CanvasPanel.test.tsx src/editor/ModeratedCanvases.test.tsx`: 7 failed / 78 passed, each "Unable to find an accessible element with the role "button" and name "Delete Audio 1"" (or "Delete Audio 2"): AudioControls offers the delete only when given the action; DeletePanel audio list confirm (lock acquire for `obj-audio`, `delete_object` under `pls-1`, release `finished`, `onChanged` once), cancel (release `cancelled`, no mutation), `forbidden` failure (US-010 message, no server text), denied lock (holder named); CanvasPanel deletes a listed audio and the reloaded canvas has no audio list, with no "Transform selected object"; ModeratedCanvases same for a moderator, via refresh. The read-only (no session) "offers no audio delete" case passed before and after. GREEN: `AudioControls` takes optional `onDelete`/`deleteDisabled` and renders `Delete Audio N` per entry; `DeletePanel` takes a render-prop `children({requestDelete, busy})` (rendered through a small `DeleteActions` component, as the React compiler lint refuses calling it during render), `start(objectId)` now takes the object, so the list reuses the panel's one LockController, confirmation dialog, `deleteObject` call and messages; CanvasPanel and ModeratedCanvases render AudioControls, LockOwners, TextPanel and TransformPanel as that children, keeping their DOM order; without a session ModeratedCanvases lists audio without delete. Audio is never selected, so TransformPanel never shows for it. docs/stack.md US-014 bullet gains the editor sentence. No backend change. `npm run lint` 0, `npm run format:check` 0, `npx tsc -b` 0, `npx vitest run` 35 files / 770 tests passed; check-control-contract OK.

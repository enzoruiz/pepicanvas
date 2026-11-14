# TE-016 — Health, readiness and orderly shutdown

Issue #44, branch `feat/te-016-health-shutdown` from origin/main 40c9505. Stage 7; merge order US-008 → TE-016 → US-012 → TE-017.
No new dependencies (stdlib `os/signal`, `context`, `http.Server.Shutdown`). Never push or merge to main; the user decides the merge.

## Specs

- S1 (deliverable): "Endpoints separados de liveness y readiness con respuestas acotadas."
- S2 (deliverable): "Estados de inicio, degradación y cierre que gobiernan la aceptación de trabajo."
- S3 (deliverable): "Drenaje de HTTP, WebSocket, actores, outbox, reconciliación, subprocesos, telemetría y pools."
- S4 (deliverable): "Presupuesto definido por release y procedimiento de diagnóstico."
- S5 (deliverable): "Operación válida como proceso único, sin exigir una plataforma de orquestación ni coordinación multi-instancia."
- S6 (verification): "prueba de proceso con HTTP, WebSocket, outbox, reconciliación y ffmpeg en curso; enviar la señal de terminación y consultar liveness/readiness durante cada transición." Expected: "readiness es negativa antes de aceptar trabajo y durante el cierre; no se aceptan operaciones nuevas, lo durable termina o queda reintentable y no quedan procesos, temporizadores ni conexiones huérfanos." Evidence: "manifiesto durable con release, escenario, correlación, tiempos del drenaje y referencias a logs y métricas redactados."
- S7: "CTRL-READY-01 — pruebas distinguen vida y preparación durante inicio, caída de PostgreSQL o recursos imprescindibles, operación normal y cierre, sin reinicios en bucle ni exposición de configuración."
- S8: "CTRL-SHUTDOWN-01 — una señal bajo carga mide el presupuesto y verifica rechazo de trabajo nuevo, drenaje de HTTP y WebSocket, outbox y reconciliación reintentables, terminación de descendientes y ausencia de commits parciales."
- S9 (security): "las respuestas de salud no revelan configuración ni credenciales; el drenaje conserva las decisiones de autorización ya confirmadas." Isolation: "trabajo simultáneo de dos cuentas se drena sin cruzar eventos, conexiones ni recursos."
- S10 (failures): "Falla antes de estar preparado: readiness permanece negativa y no se acepta trabajo." "Falla después de aceptar trabajo: el drenaje completa lo durable o lo deja reintentable sin confirmación falsa." "Limpieza: se cierran conexiones, pools, temporizadores y procesos descendientes dentro del presupuesto." "Reversión o desactivación segura: al vencer el presupuesto se cancelan contextos; reiniciar recupera outbox y reconciliación pendientes."
- S11 (CTRL-TRACE-01): "las transiciones de preparación y el cierre emiten registros correlacionados con la capacidad de TE-015."
- S12 (DoD, rule 8): "Las pruebas retroactivas de CTRL-READY-01 y CTRL-SHUTDOWN-01 cubren, o justifican como «No aplica», a cada consumidor diferido cerrado; como mínimo TE-002, TE-007, TE-012, TE-013 y TE-015." Closed consumers computed at start (gh, 2026-11-14): READY — TE-007, TE-008, TE-009, US-007, US-020, TE-012, TE-013, TE-014; SHUTDOWN — TE-002, TE-007, TE-008, TE-009, US-007, US-020, TE-012, TE-013, TE-015. TE-018 lists the catalog only.

## Tasks

- [x] T1 — S1, S2, S9, S11: `internal/platform/health` monitor (lifecycle starting/ready/closing, required and optional checks with cached bounded probes, `/livez` and `/readyz` handlers, work gate that rejects new work and counts in-flight requests). Route: test inline (RED: package absent), implementation by gentle-ai-worker (context backstop); GREEN `go test -race -count=3`, vet, gofmt clean. Commit: T1 commit (feat(health)).
- [x] T2 — S2-S5, S7, S10, S11: `cmd/server` composition: listener opens before dependencies with health served and work gated, readiness checks (postgres, outbox, cut relay, reconciler; storage optional), one shutdown plan under a release budget with correlated step records; env `PEPICANVAS_SHUTDOWN_BUDGET`/`PEPICANVAS_SHUTDOWN_DRAIN`; process tests for startup, PostgreSQL outage and closing. Route: gentle-ai-worker (context backstop), test-first; RED (A exited before listening, B no `ready`, 8 config cases not rejected), GREEN `PEPICANVAS_REQUIRE_POSTGRES=1 go test -race ./cmd/server/ ./internal/platform/health/`, vet, gofmt. Commit: T2 commit (feat(server)).
- [ ] T3 — S6, S8, S9, S10, S12: shutdown-under-load process test (two accounts, in-flight upload with blocked ffmpeg past the budget, resize, outbox, lock session, reconciler), durable evidence manifest, restart recovery; retroactive proof table; docs (stack.md, diagnostic procedure, main.go doc). Route: inline, test-first. Commit: —

## Log

- L1 (user, 2026-11-14): "Empezá el desarrollo del issue TE-016 (gh issue view 44). Trabajá solo en este worktree y en esta rama, que ya está creada desde origin/main (40c9505). Leé docs/roadmap.md (etapa 7, «Dependencias por etapa» y las reglas) y docs/stack.md antes de empezar, y seguí ODD: abrí el tracker en odd/tasks/ y desarrollá con test-first y commits de work-unit en esta rama. Nunca mergees ni pushees a main; el merge lo decido yo. El orden de merge de la etapa es US-008 → TE-016 → US-012 → TE-017. No agregues dependencias: usá la biblioteca estándar (os/signal, context, http.Server.Shutdown). Incluí la prueba retroactiva de CTRL-READY-01 y CTRL-SHUTDOWN-01 que pide el issue."
- L2 (exploration): no health routes exist; `run` closes each stage with its own 5 s context (main.go:94, :322-404); listener opens last (main.go:353); no production WebSocket route until US-017; components expose `Close(ctx)` with the `Hub.Close` contract and `Running()`.
- L3 (design decisions): budget default 5 s (release constant, env override bounded), drain window default 0; readiness `ready`/`degraded` answer 200, `starting`/`unavailable`/`closing` 503; the gate rejects new work only by lifecycle (starting, closing), never per dependency probe; budget exceeded cancels request contexts and exits 1.
- L4 (T1 slice): the health package and its contract test are one 814-line work unit; the feature ships as one PR reviewed commit by commit (T1, T2, T3).
- L5 (T2 decisions): the `telemetry` step exists only with `PEPICANVAS_TRACE_FILE`, like `reconciler` only with media; a startup or Serve error wins over the budget error; `stopped` is logged only when run returns nil; a signal before ready logs `stopped before ready` and exits 0; test B drain window raised to 2 s for robustness.

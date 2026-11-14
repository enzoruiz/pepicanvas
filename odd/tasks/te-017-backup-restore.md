# TE-017 — Backup and restore of PostgreSQL and assets

Issue #45 (TE-017). Worktree `pepicanvas-te-017`, branch `feat/te-017-backup-restore`, base `origin/main` 40c9505.
Stage 7; no new dependencies (pg_dump/pg_restore as external binaries, assets copied with minio-go). Never push or merge to main.

## Specs

- S1 Deliverables (issue, verbatim): "Procedimiento versionado de backup conjunto y orden de recuperación." "Declaración de RPO, RTO, cifrado, acceso y retención para el piloto." "Restauración automatizable en un entorno limpio y aislado." "Consultas de integridad y reconciliación más un manifiesto durable sin secretos." "Alcance sin HA, recuperación multirregión ni objetivo de cero pérdida."
- S2 Verification (verbatim): "crear copias reales de PostgreSQL y assets ready, restaurarlas en un entorno limpio, ejecutar consultas de integridad y reconciliación y medir RPO/RTO observados." Expected: "cuentas, membresías, canvas, outbox, cuotas y referencias a assets se restauran íntegros; solo assets ready quedan utilizables y una falla produce resultado no válido e INCONCLUSO."
- S3 Evidence (verbatim): "manifiesto durable con release, escenario, correlación, integridad, RPO/RTO, acceso, retención y referencias redactadas a los artefactos."
- S4 CTRL-RESTORE-01 (verbatim): "una restauración desde copias reales verifica conjuntamente PostgreSQL y assets en aislamiento; una copia nunca restaurada no se considera válida."
- S5 CTRL-S3-01 (verbatim): "después de restaurar, el inventario y la reconciliación convergen por estado sin servir assets incompletos ni borrar contenido válido sin evidencia de propiedad." and "la restauración ejecuta el reconciliador de TE-013 y demuestra convergencia sin servir assets incompletos ni borrar contenido válido."
- S6 CTRL-CONS-01 (verbatim): "la restauración conserva dominio y outbox de forma coherente; eventos pendientes siguen reintentables y ninguna publicación representa estado PostgreSQL ausente."
- S7 Security (verbatim): "copias cifradas, acceso mínimo y restauración aislada sin endpoints públicos." Isolation: "dos cuentas restauradas mantienen referencias, cuotas y assets separados sin exposición cruzada."
- S8 Failures (verbatim): "Falla antes de completar backup: la copia no se marca válida y se conserva la anterior." "Falla después de iniciar restauración: el entorno permanece aislado e incompleto." "Limpieza: se eliminan temporales y credenciales de restauración según la retención aprobada." "Reversión o desactivación segura: no se promueve una restauración fallida ni se inicia el piloto hasta obtener integridad reconciliada."
- S9 CTRL-EVID-01 (verbatim): "el ejercicio de restauración conserva su manifiesto durable con la capacidad de TE-015; si falta evidencia obligatoria, el resultado es INCONCLUSO."
- S10 Retroactive proof (verbatim): "La prueba retroactiva de CTRL-RESTORE-01 cubre, o justifica como «No aplica», a cada consumidor diferido cerrado; como mínimo TE-004, TE-005, TE-006, TE-012 y TE-013."
- S11 User constraints (L1): "No agregues dependencias: invocá pg_dump y pg_restore como binarios externos y copiá los assets con minio-go." "Nunca mergees ni pushees a main".

## Tasks

- [ ] T1 S1,S7,S8 — `internal/backup`: encrypted stream format (AES-256-GCM, stdlib) and filesystem backup set (set manifest written last, verify, prune keeping the latest valid set). Route: inline. Commit: —
- [ ] T2 S2,S4,S6,S11 — adapters: `platform/pgtools` (exec pg_dump/pg_restore, pinned version check, password only via env) and PostgreSQL snapshot, fingerprints, ready-asset list, clean-target and integrity queries; docker-backed test tools. Route: inline. Commit: —
- [ ] T3 S2-S9 — `backup.Create` and `backup.Restore`: joint snapshot, asset copy with minio-go, isolated restore, integrity, TE-013 reconciler, RPO/RTO, evidence manifest; failures are INCONCLUSIVE and isolated. Two-tenant integration test. Route: inline. Commit: —
- [ ] T4 S1,S3,S10 — `cmd/backup` CLI, procedure doc (RPO/RTO, encryption, access, retention, recovery order), stack.md bullet and test row, retroactive CTRL-RESTORE-01 proof. Route: inline. Commit: —

## Log

- L1 (user, verbatim): "Empezá el desarrollo del issue TE-017 (gh issue view 45). Trabajá solo en este worktree y en esta rama, que ya está creada desde origin/main (40c9505). Leé docs/roadmap.md (etapa 7, «Dependencias por etapa» y las reglas) y docs/stack.md antes de empezar, y seguí ODD: abrí el tracker en odd/tasks/ y desarrollá con test-first y commits de work-unit en esta rama. Nunca mergees ni pushees a main; el merge lo decido yo. El orden de merge de la etapa es US-008 → TE-016 → US-012 → TE-017. No agregues dependencias: invocá pg_dump y pg_restore como binarios externos y copiá los assets con minio-go."
- L2 (evidence): pg_dump/pg_restore are not installed on this host; Ubuntu noble only ships client 16, which refuses a 17.4 server. `docker run --rm --entrypoint pg_dump postgres:17.4-alpine@sha256:7062…` prints `pg_dump (PostgreSQL) 17.4`. Decision: tools are configurable external binaries checked against the pinned PostgreSQL version; tests and CI run the client of the pinned image through a generated `docker run` wrapper.
- L3 (decision): merge order puts TE-017 last; docs edits in stack.md may conflict with US-008/TE-016/US-012 and are resolved at rebase time.

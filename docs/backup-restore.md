# Backup y restauración de PostgreSQL y assets

Este documento es el procedimiento versionado de CTRL-RESTORE-01 para el piloto (TE-017, #45). Describe la copia conjunta de PostgreSQL y de los assets `ready`, su restauración verificada en un entorno limpio y aislado, y las declaraciones de RPO, RTO, cifrado, acceso y retención. La herramienta es `backend/cmd/backup`. Un cambio en el comando, sus variables o sus códigos debe actualizar este documento en el mismo cambio.

## Alcance

- **Incluye:** todas las tablas base del esquema `public` de PostgreSQL, incluida `goose_db_version`, tomadas en un único snapshot, y los bytes de cada asset `ready` de ese snapshot, con su dueño.
- **No incluye:** assets `pending`, `quarantined` o `deleting`, que no son utilizables (CTRL-S3-01); estado en memoria (concesiones de bloqueo, registro de conexiones, actores, límites de abuso); configuración ni secretos del servidor; la clave de backup.
- **Exclusiones del MVP:** no hay alta disponibilidad, conmutación automática, recuperación multirregión ni objetivo de cero pérdida. Se pierde lo confirmado después del snapshot de la copia restaurada.
- **Regla de validez:** una copia que nunca se restauró con resultado `PASS` no se considera válida (CTRL-RESTORE-01).

## Declaraciones para el piloto

| Aspecto | Declaración |
|---|---|
| RPO declarado | 24 h: se crea una copia por día. `restore` lo exige con `-max-rpo` (por defecto `24h`). |
| RTO declarado | 4 h desde que se decide recuperar hasta que la restauración termina con `PASS`. `restore` exige con `-max-rto` (por defecto `4h`) que su propia duración no lo supere. |
| RPO observado | `rpoSeconds` del reporte: inicio de la restauración menos el instante del snapshot. |
| RTO observado | `rtoSeconds` del reporte: fin menos inicio de la restauración. |
| Cifrado | AES-256-GCM con la biblioteca estándar, por registros de 64 KiB. Cada archivo de la copia, incluido su manifiesto, se cifra y autentica junto con el ID de la copia y su nombre, así que un archivo reordenado, truncado, extendido o copiado de otra copia no se descifra. |
| Acceso | Solo el rol operador. El repositorio de copias es un directorio `0700` con archivos `0600`, y se rechaza si concede permisos de grupo u otros. La evidencia es `owner-only`. |
| Retención de copias | 14 días (`backup prune`), conservando siempre la copia válida más reciente. |
| Retención de copias incompletas | 24 h. |
| Retención de evidencia | 90 días por defecto (`-retention-days` de `restore`, entre 1 y 365); `backup prune` borra las ejecuciones vencidas. |

Los valores observados se miden en cada ejercicio y quedan en la evidencia junto con los declarados (`maxRpoSeconds`, `maxRtoSeconds`). `restore` los compara después de las etapas: un RPO observado mayor que `-max-rpo` agrega el problema `rpo_exceeded`, un RTO observado mayor que `-max-rto` agrega `rto_exceeded`, y cualquiera de los dos deja el resultado `INCONCLUSIVE`. Un valor igual al declarado lo cumple. El RPO solo se compara si la copia pudo cargarse.

## Roles y custodia de la clave

- La clave es de 32 bytes en base64 estándar (`PEPICANVAS_BACKUP_KEY`). Puede generarse con `openssl rand -base64 32`.
- La clave se guarda fuera del repositorio de copias y del host que lo almacena. Quien tiene las copias sin la clave no puede leer filas, emails, claves de almacenamiento ni bytes; perder la clave invalida todas las copias.
- La salida, los errores y la evidencia nunca incluyen la clave, contraseñas, URLs con credenciales ni claves de acceso S3: los errores nombran variables y etapas, nunca valores.

## Variables y flags

Todas las variables son de entorno. `PEPICANVAS_BACKUP_KEY`, las contraseñas de las URLs y las claves S3 son secretos.

| Variable | Subcomandos | Uso |
|---|---|---|
| `PEPICANVAS_BACKUP_DIR` | todos | Raíz del repositorio de copias (obligatoria; se crea con `0700`). |
| `PEPICANVAS_BACKUP_KEY` | todos | Clave AES-256 en base64 estándar (obligatoria). |
| `PEPICANVAS_PG_DUMP_PATH` | `create`, `restore` | Binario `pg_dump` (por defecto `pg_dump`). |
| `PEPICANVAS_PG_RESTORE_PATH` | `create`, `restore` | Binario `pg_restore` (por defecto `pg_restore`). |
| `PEPICANVAS_DATABASE_URL` | `create` (obligatoria), `restore` (guarda de aislamiento) | Base de origen, URL `postgres://` o `postgresql://`. |
| `PEPICANVAS_S3_ENDPOINT`, `_BUCKET`, `_ACCESS_KEY`, `_SECRET_KEY` | `create` (obligatorias), `restore` (guarda de aislamiento, endpoint y bucket) | Bucket de origen. |
| `PEPICANVAS_S3_SECURE` | `create` | `true` (por defecto) o `false`. |
| `PEPICANVAS_RESTORE_DATABASE_URL` | `restore` | Base destino, vacía y aislada, URL `postgres://` o `postgresql://`. |
| `PEPICANVAS_RESTORE_S3_ENDPOINT`, `_BUCKET`, `_ACCESS_KEY`, `_SECRET_KEY` | `restore` | Bucket destino, vacío y aislado. |
| `PEPICANVAS_RESTORE_S3_SECURE` | `restore` | `true` (por defecto) o `false`. |
| `PEPICANVAS_EVIDENCE_DIR` | `restore` (obligatoria), `prune` (opcional) | Raíz de evidencia de TE-015 donde se registra el ejercicio; con `prune`, raíz de la que se borra la evidencia vencida. |

La guarda de aislamiento compara texto: el host, el puerto y el nombre de la base de las dos URL, y el endpoint y el bucket de S3. No resuelve nombres, así que `localhost` y `127.0.0.1` cuentan como servidores distintos, y no actúa si las variables de origen no están definidas en el entorno de la restauración. La protección de fondo es la comprobación de destino limpio (`target_not_clean`), que se niega a escribir en una base o un bucket que ya tienen contenido.

| Flag | Subcomandos | Uso |
|---|---|---|
| `-manifest`, `-gomod`, `-lock` | `create`, `restore` (obligatorios) | Manifiesto de release, `go.mod` y `package-lock.json` de los que se leen los pines (CTRL-VERS-01). |
| `-set <id>\|latest` | `restore` | Copia a restaurar; por defecto `latest`, la copia válida más reciente. |
| `-retention-days <días>` | `restore` (por defecto 90), `prune` (por defecto 14) | Retención de la evidencia o de las copias, entre 1 y 365. |
| `-max-rpo <duración>` | `restore` (por defecto `24h`) | RPO declarado, duración de Go mayor que cero (por ejemplo `24h` o `90m`). |
| `-max-rto <duración>` | `restore` (por defecto `4h`) | RTO declarado, duración de Go mayor que cero. |

`create` y `restore` exigen que `pg_dump --version` y `pg_restore --version` informen exactamente la versión de PostgreSQL fijada en el manifiesto de release (hoy `17.4`) antes de hacer cualquier trabajo, y `create` exige además que el servidor de origen sea de esa versión. Las herramientas se ejecutan sin shell, con la contraseña solo en `PGPASSWORD` y sin ninguna otra variable `PG*` o `PEPICANVAS_*`.

## Crear una copia

Desde `backend/`, con el entorno del servidor de origen:

```sh
go run ./cmd/backup create \
  -manifest ../releases/client-support-release.json \
  -gomod go.mod \
  -lock ../frontend/package-lock.json
```

El comando abre una transacción `REPEATABLE READ, READ ONLY` en el origen, exporta su snapshot y, desde ese mismo snapshot, ejecuta `pg_dump --format=custom --no-owner --no-acl --snapshot=<id>`, calcula la huella de cada tabla base del esquema `public` (cantidad de filas y SHA-256 de sus filas en orden canónico) y lista los assets `ready`. Copia los bytes de cada asset y falla si la cantidad copiada difiere de su tamaño declarado. El manifiesto de la copia se escribe al final: recién entonces la copia existe como válida. Solo lee el origen.

Salida y códigos:

- Éxito, código 0: `backup <setId> committed: <n> assets, <bytes> bytes, snapshot <instante RFC 3339>`.
- Falla, código 1: una línea `backup: ...` en stderr que nombra la etapa (`backup repository`, `source database`, `source bucket` o `create failed`). La copia nueva se elimina y las anteriores no cambian, así que `latest` sigue siendo la anterior.
- Uso o configuración, código 2, antes de tocar nada.

La copia diaria la programa el operador (por ejemplo, con el planificador del host); el repositorio no incluye un planificador.

## Restaurar en un entorno limpio y aislado

1. Preparar una base PostgreSQL 17.4 vacía (sin relaciones en `public`), propiedad del rol con el que se conecta la restauración, y un bucket vacío, en un entorno sin endpoints públicos y distinto del de producción.
2. Ejecutar desde `backend/`, con las variables `PEPICANVAS_RESTORE_*` del entorno aislado y `PEPICANVAS_EVIDENCE_DIR`:

   ```sh
   go run ./cmd/backup restore \
     -manifest ../releases/client-support-release.json \
     -gomod go.mod \
     -lock ../frontend/package-lock.json \
     -set latest -retention-days 90 -max-rpo 24h -max-rto 4h
   ```

3. Verificar la evidencia de forma independiente:

   ```sh
   go run ./cmd/evidencecheck \
     -manifest ../releases/client-support-release.json \
     -gomod go.mod \
     -lock ../frontend/package-lock.json \
     <directorio de la ejecución>
   ```

Antes de tocar nada, `restore` sale con código 2 si `PEPICANVAS_RESTORE_DATABASE_URL` nombra la base de `PEPICANVAS_DATABASE_URL` (mismo host, puerto y nombre de base, sin importar credenciales u opciones) o si el endpoint y el bucket destino son los de origen. Nunca sirve HTTP.

El ejercicio se registra como una ejecución de TE-015 con escenario `backup-restore`, rol `operator` y una correlación nueva. La ejecución se abre antes de restaurar, así que una interrupción la deja `INCOMPLETE`.

Salida y códigos:

- `restore <setId>: <PASS|INCONCLUSIVE> rpo=<segundos>s rto=<segundos>s evidence <directorio>`, seguida de una línea `problem <código>` por problema.
- Código 0 solo con `PASS`; código 1 con `INCONCLUSIVE` o si falla la evidencia; código 2 ante un error de uso o configuración, sin crear evidencia. Un `-max-rpo` o `-max-rto` que no es una duración o no es mayor que cero sale con código 2 y una línea `backup: -max-rpo must be a positive duration` (o `-max-rto`).
- Si falla algo antes de abrir la ejecución (repositorio, ninguna copia válida para `latest`, conexión a la base o al bucket destino, reconciliador), sale con código 1 y una línea `backup: ...` en stderr, sin escribir en el destino ni crear evidencia.

## Orden de recuperación

`restore` ejecuta estas etapas en orden y se detiene en la primera que falla; después, aunque una etapa haya fallado, compara RPO y RTO con los declarados, así que esos problemas van al final. El resultado es `PASS` solo sin problemas; cualquier problema lo deja `INCONCLUSIVE`.

| Etapa | Qué hace | Problema |
|---|---|---|
| 1. Verificar la copia | Lee y autentica cada archivo y compara tamaño y SHA-256 con su manifiesto. | `backup_unverifiable` |
| 2. Destino limpio | La base no tiene relaciones en `public` y el bucket no tiene objetos; si no, no escribe nada. | `target_not_clean` |
| 3. Assets | Guarda cada asset `ready` con su clave, su tamaño exacto y su dueño (tenant, canvas y asset). | `asset_restore_failed` |
| 4. PostgreSQL | `pg_restore --no-owner --no-acl --exit-on-error --single-transaction`. | `postgres_restore_failed` |
| 5. Huellas | Cada tabla restaurada coincide en nombre, filas y huella con la copia, antes de migrar. | `fingerprints_failed`, `table_mismatch:<tabla>` |
| 6. Migraciones | Aplica las migraciones del binario. | `migrate_failed` |
| 7. Integridad | Consultas de integridad (ver abajo). | `integrity_failed`, `integrity:<consulta>` |
| 8. Assets `ready` | Las filas `ready` restauradas son exactamente las de la copia y cada objeto tiene el dueño de su fila. | `ready_asset_mismatch` |
| 9. Reconciliación | Una pasada del reconciliador de TE-013 debe completarse sin fallas, sin assets `ready` faltantes y sin borrar huérfanos; después, cada objeto `ready` debe seguir guardado. | `reconcile_not_converged`, `ready_asset_lost` |
| 10. Outbox pendiente | Cuenta los eventos de outbox sin resolver, que siguen reintentables. | `pending_outbox_failed` |
| RPO y RTO declarados | El RPO observado no supera `-max-rpo` y el RTO observado no supera `-max-rto`. | `rpo_exceeded`, `rto_exceeded` |
| Evidencia | Escribe el reporte y completa la ejecución. | `evidence_failed` |

Consultas de integridad, cada una cuenta violaciones:

- `usage_used_matches_ready`: `media_usage.used_bytes` es la suma de los assets `ready` del canvas.
- `usage_reserved_matches_pending`: `media_usage.reserved_bytes` es la suma de los assets `pending`.
- `reference_targets_ready`: toda referencia apunta a un asset `ready`.
- `outbox_revision_not_ahead`: ningún evento de canvas tiene una revisión posterior a la del canvas restaurado.
- `outbox_usage_version_not_ahead`: ningún evento `media_usage` tiene una versión posterior a la de `media_usage`.

Una recuperación productiva sigue este orden: (1) no iniciar ni reanudar el piloto; (2) preparar el entorno limpio y aislado; (3) restaurar la copia elegida; (4) obtener `PASS` con `restore` y con `cmd/evidencecheck`; (5) recién entonces apuntar el servidor a la base y al bucket restaurados. `cmd/server` migra y arranca el publicador de outbox al iniciar y, con medios habilitados, el reconciliador, así que los eventos pendientes se entregan entonces.

## Evidencia

La ejecución vive en `<PEPICANVAS_EVIDENCE_DIR>/<runId>/` y contiene `restore-report.json` (tipo `restore-report`) y el `manifest.json` de TE-015 con release, escenario, inicio y fin, resultado, correlación, versiones fijadas, SHA-256 y tamaño de cada artefacto, acceso `owner-only` y retención.

El reporte guarda resultado, problemas, ID de la copia, instantes del snapshot, inicio y fin, `rpoSeconds`, `rtoSeconds`, los declarados `maxRpoSeconds` y `maxRtoSeconds`, cada tabla con su cantidad de filas y si su huella coincidió, cada consulta de integridad con sus violaciones, cantidad y bytes de assets, eventos de outbox pendientes, contadores de la reconciliación, acceso, cifrado (`aes-256-gcm`) y retención. No guarda claves de almacenamiento ni identificadores de cuentas, tenants, canvas o assets: las referencias a los artefactos quedan redactadas.

## Comportamiento ante fallos

- **Falla antes de completar la copia:** la copia nueva se elimina sin manifiesto y nunca es válida; la anterior sigue siendo la más reciente.
- **Copia alterada o leída con otra clave:** `backup_unverifiable`, sin escribir en el destino.
- **Falla después de iniciar la restauración:** el resultado es `INCONCLUSIVE` (o la ejecución queda `INCOMPLETE` si se interrumpe el proceso). El entorno queda aislado e incompleto. No se reutiliza: una nueva restauración sobre él responde `target_not_clean`.
- **Reversión segura:** nunca se promueve una restauración que no terminó en `PASS` ni se inicia el piloto sin una restauración `PASS` verificada con `cmd/evidencecheck`.

## Limpieza

- `backup prune [-retention-days 14]` borra las copias válidas más antiguas que la retención, conserva siempre la válida más reciente, borra las incompletas (sin manifiesto) de más de 24 h y nada más. Una copia con manifiesto que no se puede leer (otra clave, alteración) nunca se borra y queda para inspección; si hay copias con manifiesto y ninguna se lee con la clave dada, no borra nada y sale con código 1 y `backup: prune failed after 0 sets: ...`, así que una clave equivocada nunca poda. Imprime `pruned <n> sets`. Si `PEPICANVAS_EVIDENCE_DIR` está definida, además ejecuta `Purge` de `internal/evidence` sobre esa raíz: borra las ejecuciones cuya retención venció y las `INCOMPLETE` de más de 24 h, y nada más, e imprime `purged <n> evidence runs`. Si esa limpieza falla, sale con código 1 y una línea `backup: evidence purge failed after <n> runs: ...`.
- Las herramientas transmiten por tuberías y no escriben temporales fuera del repositorio; los temporales de una copia viven dentro de su directorio y se eliminan con ella.
- Después de cada ejercicio, el operador elimina la base y el bucket destino y revoca o rota las credenciales usadas en `PEPICANVAS_RESTORE_*`. Ningún comando lo hace.
- La evidencia de una ejecución se conserva durante su retención y `backup prune` la borra al vencer. El operador programa `prune` junto con la copia diaria.

## Prueba

`TestBackupAndRestoreEndToEnd` (`backend/cmd/backup`) corre con PostgreSQL 17.4 y MinIO reales, con `pg_dump` y `pg_restore` de la imagen fijada: crea una copia de dos tenants con una fila en cada tabla base de `public`, assets `ready`, uno `pending` y uno `quarantined` y eventos de outbox resueltos y pendientes; restaura en una base y un bucket nuevos con `PASS`, y comprueba que cada tabla coincide, que una escritura posterior al snapshot no aparece, que solo los assets `ready` se restauran y sirven, con sus bytes y su dueño, que los objetos `text` conservan su `text_size` y la referencia de un objeto `video` resuelve a su asset `ready`, que ninguna consulta de integridad informa violaciones y que los eventos pendientes siguen sin resolver. También prueba una restauración con `-max-rpo 1ns` que queda `INCONCLUSIVE` con `rpo_exceeded`, un destino no limpio, una copia alterada, la guarda de aislamiento, una copia fallida que conserva la anterior y la retención.

```sh
cd backend && PEPICANVAS_REQUIRE_POSTGRES=1 go test -race -count=1 ./cmd/backup/...
```

## Prueba retroactiva de CTRL-RESTORE-01

Consumidores cerrados que declaran CTRL-RESTORE-01, más los de la regla 9. «Huellas» significa que la tabla tiene filas en la copia y que su cantidad y huella coinciden después de restaurar (etapa 5).

| Consumidor | Resultado |
|---|---|
| TE-004 (#6) | Demostrado: huellas de `canvases`, `canvas_objects` (posición, tamaño, rotación fraccionaria y orden z) y `canvas_operations`; las filas restauradas son idénticas a las del punto de la copia. |
| TE-005 (#2) | Demostrado: solo se copian los bytes de assets `ready`, ya inspeccionados, y se restauran byte a byte; un asset `quarantined` no se copia ni se sirve, y el estado, el tipo y los rechazos registrados (`media_assets`, `media_operations`) coinciden por huella. |
| TE-006 (#8) | Demostrado: `usage_used_matches_ready` y `usage_reserved_matches_pending` sin violaciones, huellas de `media_usage`, `media_assets` y `media_operations`, y la reserva `pending` sigue vigente después de restaurar. |
| TE-012 (#40) | Demostrado: huella de `canvas_outbox`, `outbox_revision_not_ahead` y `outbox_usage_version_not_ahead` sin violaciones, y los eventos pendientes siguen sin resolver y reintentables. |
| TE-013 (#41) | Demostrado: la etapa 9 ejecuta el reconciliador sobre la restauración y exige convergencia sin borrar contenido; en la prueba purga el asset `quarantined` y conserva cada objeto `ready` con su dueño. |
| TE-002 (#7) | Demostrado sobre sus hechos durables: huellas de `tenants` (incluida `access_version`), `memberships` y `access_cuts`, así que una membresía revocada sigue ausente y un corte aplicado o pendiente conserva su estado. Todavía no existe una credencial OBS que rotar. |
| US-001 (#5) | Demostrado: huellas de `accounts`, `sessions` (solo el hash del token), `account_registrations` y `memberships`. |
| US-002 (#12) | Demostrado: huellas de `tenants` (dueño y canvas), `memberships`, `operators` y `subscription_activations`. |
| US-003 (#13) | Demostrado: huellas de `tenants` (estado de suscripción y `access_version`), `subscription_deactivations` y `access_cuts`. |
| US-004 (#14) | Demostrado: huellas de `invitations` (solo el hash del token) y de las operaciones `create` de `invitation_operations`. |
| US-005 (#15) | Demostrado: huellas de `memberships`, `invitations` y de las operaciones `accept` de `invitation_operations`. |
| US-006 (#16) | Demostrado: huellas de `membership_revocations`, `memberships`, `tenants` (`access_version`) y `access_cuts`, con un corte `revocation` pendiente. |
| US-007 (#17) | Demostrado: huella de `canvases` con dimensiones distintas de las de defecto, junto con su revisión y sus eventos de outbox. |
| US-011 (#24) | Demostrado: assets `image`, `gif` y `video` restaurados byte a byte con su dueño, el objeto `image` del canvas y su referencia, y `reference_targets_ready` sin violaciones. |
| US-008 (#21) | Demostrado: huella de `canvas_objects` con objetos `text` de dos tenants y `text_size` 12, 48 y 200; el contenido y el tamaño restaurados son idénticos a los del punto de la copia. |
| US-012 (#25) | Demostrado: un objeto `video` cuyo contenido es una referencia que, después de restaurar, resuelve al asset `video` `ready`, restaurado byte a byte con su dueño, y `reference_targets_ready` sin violaciones. |
| US-009 (#22) | Demostrado: objetos `image` y `video` transformados se restauran con su posición, tamaño, orden y aspecto guardado, junto con la revisión de su canvas. |
| US-010 (#23) | Demostrado: un objeto borrado antes de la copia, su referencia y su asset liberado no vuelven al restaurar; la cuota liberada sigue libre y la operación del borrado sigue retenida. |
| US-014 (#26) | Demostrado: un control `audio` (1×1 en el origen, sin aspecto) cuya referencia, después de restaurar, resuelve al asset `audio` `ready`, restaurado byte a byte con su dueño, y `reference_targets_ready` sin violaciones. |
| US-016 (#19) | Demostrado: `usage_used_matches_ready`, `usage_reserved_matches_pending` y `outbox_usage_version_not_ahead` sin violaciones, y huella de `media_usage` con su versión. |
| TE-018 (#46) | No aplica: define el catálogo de controles y su validador, sin estado durable que respaldar. |
| TE-001 (#1) | No aplica: no lista CTRL-RESTORE-01; es una política pura sin estado durable, que decide sobre los hechos restaurados. |
| TE-003 (#4) | No aplica: no lista CTRL-RESTORE-01. Sus primitivas de redacción se aplican a la salida y la evidencia del comando, y la prueba verifica que ningún secreto aparece en ellas. |
| TE-007 (#9) | No aplica: no lista CTRL-RESTORE-01; el actor vive en memoria y sus registros durables de idempotencia son los de `canvas_operations` (TE-004). |
| TE-011 (#3) | No aplica: no lista CTRL-RESTORE-01. Sus pines fijan la versión de las herramientas de PostgreSQL y las versiones de la evidencia. |

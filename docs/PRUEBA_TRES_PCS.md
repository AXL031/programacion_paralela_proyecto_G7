# Prueba de entrenamiento distribuido con tres PCs

El 2 de diciembre de 2026, entre las 22:56 y las 22:57 de Lima, el Proyecto G7 completó un entrenamiento en tres PCs físicas. El maestro coordinó dos workers remotos por Tailscale. Ambos workers aportaron **840 tareas** a la misma ejecución y el modelo se publicó en la demo. La configuración secuencial en una PC fue la más rápida de las tres medidas. [Evidencia de las ejecuciones](PRUEBA_TRES_PCS_EVIDENCIA.json)

## Equipos y conexión

| PC | Rol e IP Tailscale | Procesos |
| --- | --- | --- |
| PC 1 | Maestro · `100.125.34.85` | Coordinador Go, MongoDB, Redis, API y web |
| `DESKTOP-IQDV4HI` | `pc2` · `100.72.96.68` | Worker Go en un contenedor Linux |
| `Kaiser` | `pc3` · `100.108.89.62` | Worker Go en un contenedor Linux |

Las tres PCs usaron la misma red privada de Tailscale. La PC 1 estaba por Wi‑Fi y una de las PCs worker por cable. Desde el maestro se verificó la conexión directa a ambos workers con `tailscale ping`. La primera respuesta observada de `pc2` pasó por un relay DERP y la siguiente ya fue directa. Los workers abrieron una conexión TCP hacia `100.125.34.85:9000` y recibieron su sesión de trabajo. La demo se ejecutó en la PC 1 en `http://127.0.0.1:3001` con la configuración de [Compose para tres PCs](../compose.3pc.yml).

## Cómo se dividió el trabajo

Se usó la selección NYC TLC del 1 al 3 de enero de 2024 en hora de Nueva York, con intervalos de 15 minutos. La carga persistió **235 761 viajes** y generó **75 481 ejemplos**, con 52 600 para entrenamiento, 11 309 para validación y 11 572 para prueba. Todas las PCs usaron copias del mismo `features.ndjson`, cuyo SHA-256 fue `00888161998451f355370bc688b380b216ce85f6869404066aab9576d672758c`. [Configuración de carga](../configs/quick.json) · [Comprobación del snapshot](../internal/cluster/worker/client.go)

Con 120 épocas y un tamaño de lote de 8 192, cada época tuvo seis lotes completos y uno de 3 448 ejemplos. En un lote completo, el maestro envió **4 096 índices a `pc2` y 4 096 a `pc3`**. En el último lote, asignó 1 724 a cada uno. Los dos workers recibieron los pesos de la misma versión, calcularon gradientes parciales y los devolvieron al maestro. El maestro envió ambas tareas antes de esperar los resultados, sumó los gradientes y actualizó los pesos una vez por lote. [Configuración del modelo](../configs/training.json) · [Reparto y agregación](../internal/cluster/master/server.go)

## Resultados con tres PCs

El entrenamiento `run-0001fb2f4bc142c66e8ca822` terminó como `completed` en modo `distributed`, con **840 de 840 pasos** y 1 680 tareas aceptadas en total. Se tomaron 58 muestras del clúster. En 57, ambos workers figuraron ocupados. Una muestra a las 22:56:29 de Lima registró el paso 2 y dos tareas aceptadas de cada worker mientras ambos seguían ocupados. La API confirmó que la versión de modelo publicada coincidía con el identificador de la ejecución.

| Fase | Duración |
| --- | ---: |
| Preparación del snapshot y los datos | 6,02 s |
| Entrenamiento y coordinación | 51,64 s |
| Evaluación | 0,024 s |
| Publicación | 0,062 s |
| **Tiempo total** | **57,75 s** |

La telemetría mide cada proceso Go. El valor de CPU usa 100 % como un núcleo y la memoria corresponde a la RSS del proceso. Los máximos observados fueron 73,44 % de CPU y 66,92 MiB de RAM para el maestro, 15,59 % y 68,29 MiB para `pc2`, y 34,07 % y 66,25 MiB para `pc3`. Cada worker envió sus muestras por heartbeat. El estado ocupado indica que el maestro le asignó la ejecución. Los contadores registran gradientes que el maestro recibió y validó. [Implementación de la telemetría](../internal/telemetry/sample.go)

## Comparación con una sola PC

La comparación usó la PC maestra para ambas variantes de una máquina, dentro de un proyecto Compose separado. Se verificaron el mismo identificador y SHA-256 del dataset, el mismo tamaño de lote, las mismas 120 épocas y los mismos 840 pasos en los tres casos. La ejecución secuencial calculó el entrenamiento en un proceso. La ejecución distribuida local mantuvo maestro, dos workers y el mismo protocolo TCP, con los tres procesos en esa PC.

| Configuración | Tareas por worker | Entrenamiento | Tiempo total | MAE en prueba | RMSE en prueba |
| --- | --- | ---: | ---: | ---: | ---: |
| 1 PC · secuencial | Cálculo en el trainer | 1,95 s | **5,90 s** | 1,22938 | 3,62362 |
| 1 PC · maestro y dos workers locales | 840 y 840 | 3,18 s | **11,68 s** | 1,22938 | 3,62362 |
| 3 PCs · maestro y dos workers remotos | 840 y 840 | 51,64 s | **57,75 s** | 1,22938 | 3,62362 |

Con dos workers en ambas configuraciones distribuidas, la ejecución en tres PCs tomó **4,95 veces** el tiempo total de la ejecución en una PC. Frente al secuencial, tomó **9,79 veces** el tiempo total. El mayor aumento se observó en la fase de entrenamiento, que incluye el envío de tareas y la espera por los dos gradientes de cada paso. El resultado valida el reparto de carga en máquinas físicas. Los tiempos corresponden a una ejecución por modalidad, con el hardware y la red disponibles durante la prueba. Para atribuir la diferencia a la comunicación o al hardware, harían falta mediciones de esas contribuciones por separado.

Los tres modelos obtuvieron el mismo MAE y RMSE sobre 11 572 ejemplos de prueba. En ese conjunto, el método de persistencia obtuvo MAE de 1,23842 y RMSE de 3,69519. [Evidencia de las tres modalidades](PRUEBA_TRES_PCS_EVIDENCIA.json)

## Incidencias resueltas

| Síntoma | Resolución aplicada |
| --- | --- |
| `no matching peer` en ambas direcciones | Se incorporaron las PCs a la misma red privada de Tailscale y se verificaron las IPs nuevas. |
| Puerto `8080` ocupado en el maestro | La API del proyecto de prueba se quedó en la red interna de Compose y la web se abrió en `127.0.0.1:3001`. |
| `deploy/go.Dockerfile` ausente en `snapshot-3pc` | Se compiló la imagen `g7-worker:3pc` en el maestro y se entregó como `g7-worker-3pc.tar` para cargarla con `docker image load`. |
| `dockerDesktopLinuxEngine` inaccesible en un worker | Se arrancó Docker Desktop y se utilizó el motor de contenedores Linux. |

## Demostración para la exposición

1. Abrir la demo en la PC 1 e ingresar con las credenciales locales de `.env`. En **Clúster**, mostrar las filas **Maestro**, **Worker pc2** y **Worker pc3** junto con sus estados y recursos.
2. En **Entrenamiento**, seleccionar **2 workers remotos · 3 PCs** y pulsar **Entrenar modelo**. Mostrar los dos workers ocupados, el avance por épocas y la curva de pérdida. En cada PC worker se puede ejecutar `docker ps` para identificar el contenedor físico asociado.
3. Indicar qué hace cada equipo con un lote de 8 192 ejemplos. El maestro coordina y actualiza un solo modelo. Cada worker aporta un gradiente parcial calculado sobre 4 096 ejemplos distintos.
4. Mostrar el contador por worker de la ejecución documentada y la comparación con una PC. El contador final de **840 tareas por worker** se obtiene con `GET /api/v1/training-runs/{id}` usando el ID de ejecución que muestra la web. [Ruta de consulta](../internal/api/forecast_routes.go)

Para mostrar en PowerShell los contadores de esta ejecución desde la raíz del repositorio de la PC 1, usar lo siguiente. Para una ejecución nueva, cambiar `$id` por el que muestre la demo.

```powershell
$demo = 'http://127.0.0.1:3001'
$id = 'run-0001fb2f4bc142c66e8ca822'
. .\scripts\session.ps1
$auth = Get-DemoAuthorization $demo
Invoke-RestMethod "$demo/api/v1/training-runs/$id" -Headers $auth |
    Select-Object run_id, status, workers, tasks_by_worker, total_seconds |
    ConvertTo-Json -Depth 4
```

## Comparación en vivo desde la demo

El selector **Modalidad** ofrece **Secuencial · 1 PC**, **3 workers · 1 PC** y **2 workers remotos · 3 PCs**. El maestro ejecuta el modo secuencial en su propio proceso y selecciona solo `local-1`, `local-2`, `local-3` o solo `pc2`, `pc3` en los dos modos distribuidos. Una ejecución remota requiere que ambos workers remotos estén conectados. La tabla muestra los tiempos, tareas aceptadas y métricas de prueba de las tres últimas ejecuciones comparables de esa sesión del navegador.

En una PC ya preparada, los servicios se pueden iniciar desde la raíz del repositorio con estos comandos. La IP corresponde al maestro de la prueba.

```powershell
$env:MASTER_TAILSCALE_IP = '100.125.34.85'
$cluster = @('-p','transporte-3pc','-f','docker-compose.yml','-f','compose.3pc.yml')
docker compose @cluster build master api web local-worker-1
docker compose @cluster up -d --no-build --wait mongo master redis api web local-worker-1 local-worker-2 local-worker-3
```

Para aumentar el cálculo entre comunicaciones, usar **32 768 ejemplos por lote** en las tres modalidades. En el dataset de tres días, el lote más grande pasa de 4 096 a 16 384 ejemplos por worker remoto y los pasos bajan de 840 a 240. Los ejemplos por época se mantienen. El número de actualizaciones de SGD cambia, por lo que la comparación de MAE y RMSE se hace entre modalidades con el mismo lote. Para aumentar el volumen de entrenamiento por época, usar el perfil de 15 días y distribuir el nuevo `features.ndjson` a los dos workers remotos antes de ejecutar la demo. [Perfil de 15 días](../configs/demo.json)

Con `$cluster` definido como arriba, estos comandos cargan el período ampliado y empaquetan el archivo con su ruta relativa. Después de extraer el ZIP en el directorio que contiene `data` de cada worker, recargar la demo para mostrar el dataset activo.

```powershell
docker compose @cluster --profile jobs build loader
docker compose @cluster --profile jobs run --rm -T loader -config configs/demo.json |
    Set-Content -Encoding UTF8 data/carga-15-dias.json
$snapshot = (Get-Content data/carga-15-dias.json -Raw | ConvertFrom-Json).manifest.snapshot
tar.exe -a -cf data/snapshot-15-dias.zip -- $snapshot.path
```

### Resultados verificados en la interfaz

El 2 de diciembre de 2026 se ejecutaron las tres modalidades desde la web, con 32 768 ejemplos por lote, 120 épocas y el dataset original de tres días.

| Modalidad | Entrenamiento | Tiempo total | Tareas por worker |
| --- | ---: | ---: | --- |
| Secuencial · 1 PC | 2,31 s | 6,61 s | Cálculo en el maestro |
| 3 workers · 1 PC | 1,88 s | 5,94 s | `local-1`, `local-2` y `local-3` hicieron 240 cada uno |
| 2 workers remotos · 3 PCs | 27,21 s | 28,56 s | `pc2` y `pc3` hicieron 240 cada uno |

La primera ejecución remota se interrumpió durante la preparación al suspenderse Kaiser (`pc3`). La demo señaló el worker ausente. Tras reactivar la PC y verificar su registro, se repitió el modo remoto y terminó los 240 pasos. El maestro publicó el modelo `run-1bf08439d4bd2e9dd9d489e8`.

Con este tamaño de lote, las tres modalidades obtuvieron MAE de 1,23842 y RMSE de 3,69519. La validación eligió la persistencia. El ensayo remoto de 8 192 ejemplos por lote tardó 57,75 s y publicó un modelo con MAE de 1,22938. El lote mayor redujo la cantidad de sincronizaciones y el tiempo remoto observado, y cambió el resultado de la selección del modelo. [Evidencia de la prueba en vivo](PRUEBA_TRES_PCS_EVIDENCIA.json)

## Resultados con 15 días y lotes de 65.536

El 3 de diciembre de 2026 se completaron las tres modalidades en la demo con el snapshot de 15 días, 264.841 ejemplos de entrenamiento, 120 épocas y semilla 42. Cada corrida completó 600 actualizaciones de SGD. La tabla usa la última corrida completada de cada modalidad con ese mismo lote. [Corridas y modelos publicados](../bench/results/sgd-15d-3pc-20261203/entrenamiento.json)

| Modalidad | Preparación | Entrenamiento | Tiempo total | Tareas por worker |
| --- | ---: | ---: | ---: | --- |
| Secuencial en una PC | 4,07 s | 15,76 s | **19,96 s** | Cálculo en el maestro |
| Tres workers en una PC | 7,06 s | 9,15 s | **16,33 s** | 600 por worker local |
| Dos workers remotos en tres PCs | 13,99 s | 190,75 s | **204,90 s** | 600 en `pc2` y 600 en `pc3` |

Los workers locales lograron un speedup total de **1,22×** frente al secuencial y de **1,72×** durante la fase de entrenamiento. En tres PCs, el maestro recibió 1.200 gradientes parciales de los dos workers y completó la publicación. El total remoto fue **10,27 veces** el secuencial. La mayor diferencia se concentró en los 190,75 s de la fase que comprende el cálculo remoto, el envío de tareas y la espera de gradientes. El registro mide estas actividades juntas.

Las tres corridas seleccionaron el modelo de persistencia, que usa el conteo del intervalo anterior. Los pesos publicados fueron idénticos. El MAE fue **1,08640** y el RMSE fue **3,55326** sobre 56.808 ejemplos de prueba. Estos tiempos corresponden a una ejecución seleccionada por modalidad. Otras corridas locales con el mismo lote registraron 37,56 s en secuencial y 29,31 s con tres workers locales, con la mayor variación en la preparación.

# Rendimiento de tres PCs en una búsqueda de hiperparámetros

Tres PCs completaron el mismo conjunto de 36 entrenamientos en **18,22 s de mediana**, frente a **46,77 s** en una PC. El speedup medido fue **2,57×**, con una reducción del tiempo del **61,04 %**. El experimento usa el núcleo SGD del proyecto. Cada tarea completa un modelo y devuelve su evaluación en validación. La medición por lotes sincronizados se conserva como otro tipo de carga. [Evidencia del benchmark](BENCHMARK_TRES_PCS_EVIDENCIA.json) · [Prueba de SGD sincronizado](PRUEBA_TRES_PCS.md)

## Diseño de la prueba

- Datos NYC TLC del 1 al 15 de enero de 2024, dataset `ds-f16643c248cc24d26b992f45598dd3e8`, con 264 841 ejemplos de entrenamiento. Todos los workers verifican el SHA-256 `d968869fbb389169a9671661a2e77b42f793bc0b5d44573353ef754b124e1e7b` y el tamaño de los conjuntos de entrenamiento y validación.
- Cada ronda ejecuta las mismas 36 combinaciones de seis tasas de aprendizaje y seis niveles de regularización. Cada combinación usa la misma semilla, 120 épocas y lotes de 32 768. Las combinaciones se identifican por ID en el resultado. [Generador y ejecución de la cuadrícula](../cmd/benchmark-grid/main.go)
- La referencia usa una PC con tantas tareas simultáneas como procesadores lógicos disponibles, hasta un máximo de 36 tareas. En el despliegue de tres PCs, el maestro conserva su worker local y agrega los dos workers remotos. Cada máquina usa el mismo criterio de concurrencia. Esto permite medir el efecto de sumar máquinas al mismo host de referencia.
- Hay un calentamiento y tres rondas medidas por modalidad. El reloj del maestro comienza cuando sale la primera tarea de la ronda y termina al recibir las 36 evaluaciones. La lectura y preparación del snapshot se realizan antes del reloj. La distribución y el retorno de resultados sí quedan incluidos en el tiempo.
- Se contrasta la mediana de los tiempos totales y se comprueba por ID que la evaluación de cada configuración coincide entre modalidades. El speedup es la mediana de una PC dividida entre la mediana de tres PCs. Un valor superior a 1 representa una aceleración bajo estas condiciones.

## Resultados medidos

En una PC, el maestro y el worker local compartieron la PC de referencia, que ofreció 16 ranuras. En tres PCs, el maestro conservó esas 16 ranuras y añadió `pc2` y `pc3` con 12 ranuras cada uno. Todos ejecutaron el mismo binario Windows de entrenamiento. El maestro midió los tiempos por HTTP y los workers remotos se conectaron por Tailscale. Como la cuadrícula contiene 36 tareas, el paralelismo simultáneo nunca supera ese número.

| Ronda | Tiempo en 1 PC | Tiempo en 3 PCs | Tareas en el maestro | Tareas en pc2 | Tareas en pc3 |
| --- | ---: | ---: | ---: | ---: | ---: |
| Calentamiento | 45,89 s | 17,18 s | 12 | 12 | 12 |
| 1 | 47,05 s | 18,22 s | 16 | 10 | 10 |
| 2 | 44,30 s | 19,31 s | 16 | 11 | 9 |
| 3 | 46,77 s | 16,51 s | 13 | 12 | 11 |
| **Mediana medida** | **46,77 s** | **18,22 s** | | | |

Los contadores corresponden al despliegue de tres PCs. El worker local realizó las 36 tareas de cada ronda de una PC. En las tres rondas medidas, el despliegue de tres PCs completó 45 tareas en la máquina maestra, 33 en `pc2` y 30 en `pc3`. Incluso su ronda más lenta, de 19,31 s, terminó antes que la ronda más rápida de una PC, de 44,30 s.

Se verificaron los 36 IDs y los 56 808 ejemplos de validación por modelo en cada ronda. La diferencia máxima observada por ID fue **0** en MAE, RMSE, log loss y pérdida objetivo. La configuración con menor MAE de validación usó tasa de aprendizaje de 0,20 y regularización L2 de 0. Obtuvo MAE de 1,28524 y RMSE de 3,65310. [Tiempos y métricas por tarea](BENCHMARK_TRES_PCS_EVIDENCIA.json)

El speedup corresponde a una búsqueda de parámetros con datos ya preparados en cada PC. En esta carga, cada nodo intercambia una asignación y una evaluación por entrenamiento completo. La ejecución original de un solo modelo intercambia gradientes en cada lote y conserva su propia medición de rendimiento.

## Preparación del experimento

La preparación desde un clon está descrita en la [guía de presentación](GUIA_PRESENTACION_TRES_PCS.md). El paquete local `data/presentacion-3pc/g7-grid-15d.zip` incluye el ejecutable del worker Windows, el manifiesto y el snapshot. La clave temporal del benchmark viaja dentro del paquete para que los workers puedan autenticarse en el maestro. El puerto de la prueba es TCP 9010 en Tailscale. La demo de pronósticos usa sus servicios de forma independiente.

Para iniciar una PC remota, extraer el paquete y ejecutar en PowerShell desde esa carpeta. Sustituir el ID por `pc3` en Kaiser.

```powershell
$env:G7_GRID_TOKEN = (Get-Content -LiteralPath .\benchmark.token -Raw).Trim()
.\g7-grid.exe -mode worker -manifest .\manifest.json -id pc2 -slots 0 -deadline 45m -address http://100.125.34.85:9010
```

El worker lee los datos una vez y espera a que se registren todas las máquinas. Cada ronda comienza con una tarea asignada a cada máquina. Al terminar una tarea, una ranura libre puede tomar la siguiente. El coordinador guarda los tiempos, la concurrencia de cada máquina y los resultados por ID.

## Reproducción en el maestro

Desde la raíz del proyecto, con los archivos del paquete en `data/presentacion-3pc/grid-15d`, construir el coordinador y elegir una modalidad. Ejecutar las dos mediciones sucesivamente.

| Medición | `$nombre` | `$ip` | `$nodos` |
| --- | --- | --- | --- |
| Una PC | `una-pc` | `127.0.0.1` | `local` |
| Tres PCs | `tres-pcs` | `100.125.34.85` | `local,pc2,pc3` |

```powershell
docker build -f deploy/go.Dockerfile --build-arg COMMAND=benchmark-grid -t g7-benchmark-grid:local .

$nombre = 'una-pc'
$ip = '127.0.0.1'
$nodos = 'local'
$dir = (Resolve-Path -LiteralPath data/presentacion-3pc/grid-15d).Path
$env:G7_GRID_TOKEN = (Get-Content -LiteralPath (Join-Path $dir 'benchmark.token') -Raw).Trim()
docker run -d --rm --name "g7-grid-$nombre" -p "${ip}:9010:9010" --env G7_GRID_TOKEN --mount "type=bind,source=$dir,target=/results" g7-benchmark-grid:local -mode master -manifest /results/manifest.json -nodes $nodos -epochs 120 -repeat 3 -out "/results/$nombre.json"
& (Join-Path $dir 'g7-grid.exe') -mode worker -manifest (Join-Path $dir 'manifest.json') -id local -address "http://${ip}:9010"
```

Después de las dos mediciones, validar la equivalencia por tarea y calcular la mediana y el speedup.

```powershell
.\scripts\benchmark-grid-summary.ps1 -OnePC (Join-Path $dir 'una-pc.json') -ThreePCs (Join-Path $dir 'tres-pcs.json')
```

## Comparación de concurrencia en una sola PC (límite de tres ranuras locales)

El 3 de diciembre de 2026 se ejecutaron las mismas 36 configuraciones con el snapshot original de 15 días, 120 épocas por configuración y lotes de 32.768 ejemplos. El maestro y el worker corrieron en la misma PC con el ejecutable nativo de Windows y se comunicaron por HTTP local. Se midió el tiempo de completar los 36 entrenamientos de cada ronda con los datos ya preparados. **Nota:** la medición de **122,19 s** corresponde al límite explícito de **tres ranuras locales (`-slots 3`)**, distinto de la ejecución a capacidad completa (`-slots 0`).

| Modalidad | Ronda 1 | Ronda 2 | Ronda 3 | Mediana |
| --- | ---: | ---: | ---: | ---: |
| Secuencial, un entrenamiento a la vez (`-slots 1`) | 354,23 s | 337,20 s | 335,42 s | **337,20 s** |
| Tres ranuras locales en una PC (`-slots 3`) | 122,80 s | 121,70 s | 122,19 s | **122,19 s** |

La concurrencia con límite de tres ranuras locales dio un speedup de **2,76×**. En las rondas con resultados por configuración, el MAE, el RMSE, el log loss y la pérdida objetivo coincidieron con la evidencia histórica. El intento secuencial inicial alcanzó su plazo después de terminar la primera ronda medida. Su tiempo se recuperó del registro del coordinador. Las dos mediciones siguientes se completaron con un plazo mayor y quedaron guardadas con sus métricas por configuración. [Resumen y metodología](../bench/results/grid-15d-local-20261203/resumen.json) · [Primera sesión secuencial](../bench/results/grid-15d-local-20261203/secuencial-sesion-inicial.log) · [Continuación secuencial](../bench/results/grid-15d-local-20261203/secuencial.json) · [Tres tareas simultáneas](../bench/results/grid-15d-local-20261203/tres-locales.json)

## Comparación de las tres modalidades en la demo

El 3 de diciembre de 2026 se completaron las modalidades locales y remota desde el coordinador web, sobre el mismo snapshot de 15 días (`d968869fbb389169a9671661a2e77b42f793bc0b5d44573353ef754b124e1e7b`) y las mismas 36 configuraciones. Cada configuración usó 120 épocas, lotes de 32.768 y semilla 42. El reloj midió el tiempo de completar las 36 configuraciones con los datos ya preparados.

| Modalidad | Ranuras efectivas | Calentamiento | Ronda 1 | Ronda 2 | Ronda 3 | Mediana | Speedup |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 1. Secuencial en una PC (`-slots 1`) | `local: 1` | 440,99 s | 435,11 s | 469,93 s | 476,22 s | **469,93 s** | Ref. |
| 2. Una PC a capacidad completa (`-slots 0`) | `local: 16` | 63,79 s | 56,51 s | 57,65 s | 56,49 s | **56,51 s** | **8,32×** |
| 3. Tres PCs a capacidad completa (`-slots 0`) | `local`: 16, `pc2`: 8, `pc3`: 12 | 22,89 s | 19,10 s | 25,55 s | 25,69 s | **25,55 s** | **2,21×** frente a una PC a capacidad completa |

- Una PC a capacidad completa redujo el tiempo secuencial de 469,93 s a 56,51 s, un speedup de **8,32×**. Tres PCs redujeron esos 56,51 s a 25,55 s, con una reducción adicional del **54,80 %** y un speedup de **18,40×** frente al secuencial.
- En cada ronda de tres PCs, el maestro entrenó 16 candidatos, `pc2` entrenó 8 y `pc3` entrenó 12. Cada equipo completó modelos enteros y devolvió sus métricas al coordinador.
- Se cotejaron 432 resultados de configuración en las 12 rondas, incluidos los calentamientos. El MAE, el RMSE, el log loss y la pérdida objetivo coincidieron por ID en las tres modalidades. La mejor combinación por MAE de validación fue tasa de aprendizaje **0,20** y regularización L2 **0**, con MAE **1,28524** y RMSE **3,65310**.
- La fase de tres PCs reutilizó la referencia local guardada por el coordinador en el mismo día. [Evidencia de las tres modalidades](../bench/results/grid-15d-web-3pc-20261203/benchmark-web-3pc-20261203-231851.640657.json) · [Evidencia local](../bench/results/grid-15d-web-local-20261203/benchmark-web-local-20261203-175744.496747.json)

### Repeticiones de la fase de tres PCs

El 3 de diciembre de 2026 se completaron cuatro corridas adicionales con el mismo snapshot, las mismas 36 configuraciones y 16, 8 y 12 ranuras. Cada fila resume tres rondas medidas y usa la referencia local guardada de 56,51 s. Las métricas de validación coincidieron por configuración.

| Hora de guardado en Lima | Mediana en tres PCs | Speedup frente a una PC | Evidencia |
| --- | ---: | ---: | --- |
| 19:12:11 | 19,37 s | 2,92× | [JSON](../bench/results/grid-15d-web-3pc-20261203/benchmark-web-3pc-20261204-001211.842464.json) |
| 19:27:07 | 19,46 s | 2,90× | [JSON](../bench/results/grid-15d-web-3pc-20261203/benchmark-web-3pc-20261204-002707.823931.json) |
| 19:56:22 | 81,03 s | 0,70× | [JSON](../bench/results/grid-15d-web-3pc-20261203/benchmark-web-3pc-20261204-005622.197227.json) |
| 19:59:13 | 29,31 s | 1,93× | [JSON](../bench/results/grid-15d-web-3pc-20261203/benchmark-web-3pc-20261204-005913.174063.json) |

Las medianas de estas repeticiones variaron de 19,37 s a 81,03 s. En la corrida de las 19:56, sumar dos PCs aumentó el tiempo frente a la referencia local.

Para medir el efecto de la concurrencia local por CLI, usa el mismo snapshot de 15 días y las mismas 36 configuraciones. Ejecuta la modalidad «Una PC» dos veces con archivos de salida distintos. En el comando del worker, agrega `-slots 1` para ejecución secuencial, `-slots 3` para replicar la medición anterior de tres ranuras locales, o `-slots 0` para usar todos los procesadores lógicos disponibles. Deja `-epochs 120`, `-repeat 3` y `-deadline 45m` en el maestro y el worker.

Las mediciones históricas de 46,77 s en una PC y 18,22 s en tres PCs corresponden a la ejecución con ejecutables nativos de Windows a capacidad completa (`local`: 16 ranuras, `pc2`: 12 ranuras, `pc3`: 12 ranuras).

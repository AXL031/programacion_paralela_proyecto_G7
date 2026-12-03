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
.\g7-grid.exe -mode worker -id pc2 -address http://100.125.34.85:9010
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

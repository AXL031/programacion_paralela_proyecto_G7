# Guía para repetir las pruebas en tres PCs

La presentación tiene dos pruebas. La **demo de SGD** muestra cómo el maestro divide cada lote entre máquinas y publica un modelo. El **benchmark de hiperparámetros** mide el tiempo de terminar 36 entrenamientos completos. En la medición registrada, el benchmark pasó de **46,77 s a 18,22 s de mediana**, un speedup de **2,57×**. [Resultados de la demo](PRUEBA_TRES_PCS.md) · [Resultados del benchmark](BENCHMARK_TRES_PCS.md)

## Preparación en la PC maestra

Conectar las tres PCs a la misma red privada de Tailscale y mantenerlas encendidas durante las pruebas. La PC 1 necesita Git y Docker Desktop con contenedores Linux. Las PCs 2 y 3 necesitan Docker Desktop para la demo de SGD. Para el benchmark usan el ejecutable Windows del paquete.

En la PC 1, clonar la rama de la entrega. Si el repositorio ya está clonado y limpio, usar `git switch cueva` y `git pull --ff-only` desde su raíz.

```powershell
git clone --branch cueva https://github.com/AXL031/programacion_paralela_proyecto_G7.git
Set-Location programacion_paralela_proyecto_G7
$masterIP = (& 'C:\Program Files\Tailscale\tailscale.exe' ip -4).Trim()
$masterIP
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\scripts\prepare-3pc.ps1 -MasterIP $masterIP
```

La preparación deja la demo en [la web local](http://127.0.0.1:3001/#entrenamiento). Descarga y verifica los datos de TLC, carga tres días para la demo, carga 15 días para el benchmark en una base separada y crea estos dos archivos en `data/presentacion-3pc` de la PC 1:

| Archivo | Uso |
| --- | --- |
| `g7-sgd-workers.zip` | Imagen Docker y snapshot de tres días para los workers de la demo |
| `g7-grid-15d.zip` | Ejecutable Windows, manifiesto, snapshot de 15 días y clave temporal del benchmark |

Copiar ambos ZIP a las dos PCs remotas. Desde la carpeta donde se copiaron, extraerlos así:

```powershell
Expand-Archive -LiteralPath .\g7-sgd-workers.zip -DestinationPath .\g7-sgd-workers
Expand-Archive -LiteralPath .\g7-grid-15d.zip -DestinationPath .\g7-grid-15d
```

La carpeta extraída de SGD debe contener `g7-worker-3pc.tar` y `data`. La carpeta del benchmark debe contener `g7-grid.exe`, `features.ndjson`, `manifest.json` y `benchmark.token`. La contraseña de la web está en `DEMO_PASSWORD` dentro del `.env` local de la PC maestra. El usuario predeterminado es `demo`.

## Prueba 1. SGD en vivo

En cada PC remota, abrir Docker Desktop y luego PowerShell dentro de la carpeta extraída de SGD. Sustituir la IP de ejemplo por la que mostró la PC 1. Usar `pc2` en la segunda máquina y `pc3` en la tercera. Si ya hay un contenedor `g7-worker` de una preparación anterior, detenerlo con `docker stop g7-worker` antes de arrancar el de esta carpeta, con el maestro en reposo.

```powershell
$id = 'pc2'
$masterIP = '100.64.0.1'
if (!(Test-NetConnection $masterIP -Port 9000 -InformationLevel Quiet)) {
    throw 'Comprueba Tailscale y el puerto 9000 del maestro.'
}
docker image load -i .\g7-worker-3pc.tar
if ($LASTEXITCODE -ne 0) { throw 'La imagen del worker no se cargó.' }
$dataDir = (Resolve-Path -LiteralPath .\data).Path
docker run -d --rm --name g7-worker -e "WORKER_ID=$id" -e "MASTER_ADDR=${masterIP}:9000" --mount "type=bind,source=$dataDir,target=/app/data,readonly" g7-worker:3pc
```

En la PC 1, abrir **Entrenamiento** y seleccionar **32 768 ejemplos por lote**. Ejecutar las tres modalidades una por una. Mirar los tiempos, las tareas aceptadas y las métricas en la tabla de comparación que aparece en la misma página.

1. **Secuencial · 1 PC**. El maestro calcula los 240 pasos.
2. **3 workers · 1 PC**. Los workers `local-1`, `local-2` y `local-3` calculan 240 tareas cada uno.
3. **2 workers remotos · 3 PCs**. `pc2` y `pc3` calculan 240 tareas cada uno. En un lote completo cada uno procesa 16 384 ejemplos.

Si falta un worker remoto, revisar `docker logs g7-worker` en esa PC y volver a probar TCP 9000. Si el error menciona `features.ndjson` o SHA-256, volver a extraer el ZIP de la preparación actual y arrancar el contenedor con el `data` de esa carpeta. Si una PC se suspende, activarla y esperar a que su worker reaparezca en **Clúster** antes de reintentar.

## Prueba 2. Speedup en la búsqueda de parámetros

Esperar a que termine cualquier entrenamiento de la web. Los workers de SGD pueden seguir conectados en reposo. Mantener la misma configuración de 36 tareas, 120 épocas y tres rondas medidas para las dos modalidades de este benchmark.

En la PC 1, abrir PowerShell desde la raíz del repositorio. El siguiente bloque inicia primero la referencia local. Mantener esta terminal para la segunda prueba.

```powershell
$masterIP = (& 'C:\Program Files\Tailscale\tailscale.exe' ip -4).Trim()
$grid = (Resolve-Path -LiteralPath .\data\presentacion-3pc\grid-15d).Path
$env:G7_GRID_TOKEN = (Get-Content -LiteralPath (Join-Path $grid 'benchmark.token') -Raw).Trim()
$runID = [DateTime]::UtcNow.ToString('yyyyMMdd-HHmmss')
$localFile = "una-pc-$runID.json"
$remoteFile = "tres-pcs-$runID.json"

docker run -d --rm --name g7-grid-una-pc -p '127.0.0.1:9010:9010' --env G7_GRID_TOKEN --mount "type=bind,source=$grid,target=/results" g7-benchmark-grid:local -mode master -manifest /results/manifest.json -nodes local -epochs 120 -repeat 3 -out "/results/$localFile"
if ($LASTEXITCODE -ne 0) { throw 'El coordinador local no pudo arrancar.' }
& (Join-Path $grid 'g7-grid.exe') -mode worker -manifest (Join-Path $grid 'manifest.json') -id local
if ($LASTEXITCODE -ne 0) { throw 'La referencia de una PC se interrumpió.' }
```

Cuando el worker local termine, ejecutar en esa misma terminal:

```powershell
docker run -d --rm --name g7-grid-tres-pcs -p "${masterIP}:9010:9010" --env G7_GRID_TOKEN --mount "type=bind,source=$grid,target=/results" g7-benchmark-grid:local -mode master -manifest /results/manifest.json -nodes local,pc2,pc3 -epochs 120 -repeat 3 -out "/results/$remoteFile"
if ($LASTEXITCODE -ne 0) { throw 'El coordinador por Tailscale no pudo arrancar.' }
& (Join-Path $grid 'g7-grid.exe') -mode worker -manifest (Join-Path $grid 'manifest.json') -id local -address "http://${masterIP}:9010"
```

El comando local espera a que se registren las otras dos máquinas. En **cada PC remota**, abrir PowerShell en la carpeta extraída del benchmark y ejecutar este bloque. Cambiar la IP de ejemplo y usar `pc3` en la tercera PC:

```powershell
$id = 'pc2'
$masterIP = '100.64.0.1'
if (!(Test-NetConnection $masterIP -Port 9010 -InformationLevel Quiet)) {
    throw 'Comprueba Tailscale y el puerto 9010 del coordinador.'
}
$env:G7_GRID_TOKEN = (Get-Content -LiteralPath .\benchmark.token -Raw).Trim()
.\g7-grid.exe -mode worker -id $id -address "http://${masterIP}:9010"
```

En una segunda terminal de la PC maestra, `docker logs -f g7-grid-tres-pcs` muestra los registros de `local`, `pc2` y `pc3`, y el tiempo de cada ronda. Cuando termine el worker local y exista el archivo de tres PCs, ejecutar en la primera terminal:

```powershell
.\scripts\benchmark-grid-summary.ps1 -OnePC (Join-Path $grid $localFile) -ThreePCs (Join-Path $grid $remoteFile) -Output (Join-Path $grid "comparacion-$runID.json")
```

El resumen verifica que todas las máquinas aportaron trabajo, que se completaron las mismas 36 combinaciones y que las métricas coinciden dentro de la tolerancia. Calcula el speedup dividiendo la mediana de una PC entre la de tres PCs. La carga y preparación inicial del snapshot quedan fuera del cronómetro en ambas modalidades.

## Qué mostrar al presentar

- **Primero**, el reparto real de lotes en la web y el conteo de tareas por worker físico.
- **Después**, el benchmark de 36 modelos completos. En la prueba registrada, las medianas fueron **46,77 s y 18,22 s**. Cada configuración tuvo idénticos MAE, RMSE, log loss y pérdida objetivo en validación.
- **Al explicar los tiempos**, identificar la tarea de cada prueba. SGD sincroniza gradientes en cada lote. El benchmark comunica cada configuración y su resultado una vez por entrenamiento completo. El **2,57×** se midió en esta segunda carga.

Los resultados ya medidos están guardados en el repositorio para mostrarlos si necesitan recuperar una prueba interrumpida. [Evidencia de SGD en vivo](PRUEBA_TRES_PCS_EVIDENCIA.json) · [Evidencia por configuración del benchmark](BENCHMARK_TRES_PCS_EVIDENCIA.json)

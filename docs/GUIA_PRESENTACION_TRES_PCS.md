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

La preparación deja la demo en [la web local](http://127.0.0.1:3001/#entrenamiento). Descarga y verifica los datos de TLC y carga los **15 días con 1 348 665 viajes válidos**. La demo de SGD y el benchmark usan el mismo snapshot. El script crea estos dos archivos en `data/presentacion-3pc` de la PC 1:

| Archivo | Uso |
| --- | --- |
| `g7-sgd-workers.zip` | Imagen Docker y snapshot de 15 días para los workers de la demo |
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

1. **Secuencial · 1 PC**. El maestro calcula los 1 080 pasos.
2. **3 workers · 1 PC**. Los workers `local-1`, `local-2` y `local-3` calculan 1 080 tareas cada uno.
3. **2 workers remotos · 3 PCs**. `pc2` y `pc3` calculan 1 080 tareas cada uno. En un lote completo cada uno procesa 16 384 ejemplos.

Para reproducir las dos corridas locales ya verificadas con los 15 días, usar **8 192 ejemplos por lote** y **120 épocas** en las tres modalidades. En esa configuración se ejecutan **3 960 pasos**. Los tiempos observados fueron 18,68 s en secuencial y 65,90 s con tres workers en una PC. Ambas ejecuciones obtuvieron MAE de 1,0864 y RMSE de 3,5533. La medición con tres PCs requiere que los dos workers remotos se conecten con el paquete de 15 días.

Si falta un worker remoto, revisar `docker logs g7-worker` en esa PC y volver a probar TCP 9000. Si el error menciona `features.ndjson` o SHA-256, volver a extraer el ZIP de la preparación actual y arrancar el contenedor con el `data` de esa carpeta. Si una PC se suspende, activarla y esperar a que su worker reaparezca en **Clúster** antes de reintentar.

## Prueba 2. Speedup en la búsqueda de parámetros (tres modalidades)

Abrir [Benchmark en la demo](http://127.0.0.1:3001/#benchmark) en la PC maestra (si el puerto `3001` estuviera ocupado por otro servicio local, puede definirse `WEB_3PC_PORT=3002` antes de levantar Compose). El coordinador usa el puerto TCP `9010` en Tailscale con un plazo de **45 minutos por modalidad** y carga automáticamente el último resultado local guardado al iniciar. Los workers de SGD pueden seguir conectados en reposo mientras se mide el benchmark.

La sección `#benchmark` compara las **36 configuraciones** (snapshot del 1 al 15 de enero de 2024, 120 épocas, lotes de 32.768, semilla 42; 1 calentamiento y 3 rondas medidas por modalidad) en tres modalidades:

1. **Secuencial en una PC (`-slots 1`)**: ejecuta un entrenamiento a la vez en el worker `local`.
2. **Una PC a capacidad completa (`-slots 0`)**: ejecuta `local` usando todos los procesadores lógicos disponibles (hasta 36; 16 en la PC maestra actual).
3. **Tres PCs a capacidad completa (`-slots 0`)**: ejecuta `local`, `pc2` y `pc3` a capacidad completa; la PC maestra también participa en el cálculo.

### Fase local (sin requerir `pc2` ni `pc3`)

En `#benchmark`, pulsar **Ejecutar local (1 vs. capacidad completa) →**. Esta fase corre secuencial (`-slots 1`) y luego una PC a capacidad completa (`-slots 0`), muestra progreso por ronda y por configuraciones completadas (`0..36`), calcula el **speedup local** y guarda la evidencia JSON en `data/presentacion-3pc/resultados-web/` (además de `benchmark-web-latest.json` para conservar la consulta tras reinicios). Mientras tanto, la modalidad de tres PCs aparece como **Pendiente**.

### Fase de tres PCs (cuando estén disponibles `pc2` y `pc3`)

Obtener la IP actual de Tailscale en la PC maestra (actualmente `100.125.34.85`):

```powershell
$masterIP = (& 'C:\Program Files\Tailscale\tailscale.exe' ip -4).Trim()
$masterIP
```

Copiar el paquete verificado `data/presentacion-3pc/g7-grid-15d-tres-pcs.zip` (sincronizado con el binario `g7-grid.exe`, el snapshot de 15 días SHA-256 `d968869fbb389169a9671661a2e77b42f793bc0b5d44573353ef754b124e1e7b` y el `benchmark.token` vigente del coordinador) a ambas PCs remotas, extraerlo y ejecutar en **cada PC remota** en PowerShell (usar `pc2` en la segunda PC y `pc3` en la tercera):

```powershell
Expand-Archive -LiteralPath .\g7-grid-15d-tres-pcs.zip -DestinationPath .\g7-grid-15d -Force
Set-Location .\g7-grid-15d
$id = 'pc2'
$masterIP = '100.125.34.85'   # sustituir si cambió la IP Tailscale del maestro
if (!(Test-NetConnection $masterIP -Port 9010 -InformationLevel Quiet)) {
    throw 'Comprueba Tailscale y el puerto 9010 del coordinador.'
}
$env:G7_GRID_TOKEN = (Get-Content -LiteralPath .\benchmark.token -Raw).Trim()
.\g7-grid.exe -mode worker -manifest .\manifest.json -id $id -slots 0 -deadline 45m -address "http://${masterIP}:9010"
```

Dejar abiertas ambas terminales. Cuando `#benchmark` muestre **pc2 conectado** y **pc3 conectado** (con sus ranuras efectivas), pulsar **Ejecutar 3 PCs (capacidad completa) →**. Si ya existe la medición local a capacidad completa, el coordinador ejecuta directamente la fase de tres PCs y calcula tanto el speedup de **3 PCs frente a 1 PC a capacidad completa** como el speedup acumulado frente a secuencial, validando equivalencia exacta de métricas por configuración.

Durante la corrida, **Ver CPU y RAM del benchmark** abre la tabla del coordinador, `pc2` y `pc3`. La primera fila incluye el trabajo local del maestro en el mismo proceso. Las dos PCs remotas deben iniciar el ejecutable del ZIP actualizado para enviar muestras de CPU y RAM residente mientras entrenan.

Si cambia la IP de Tailscale del maestro, actualizar `MASTER_TAILSCALE_IP` y volver a levantar `compose.3pc.yml` (`docker compose -p transporte-3pc -f docker-compose.yml -f compose.3pc.yml up -d --no-build --wait grid`) antes de conectar `pc2` y `pc3`. El benchmark histórico de **2,57×** (`46,77 s` vs. `18,22 s`) usó workers nativos de Windows en las tres máquinas; la nueva comparación local desde el contenedor web (`469,93 s` vs. `56,51 s`, **8,32×**) se distingue explícitamente de la medición anterior con límite de tres ranuras locales (`122,19 s`). [Método y evidencia](BENCHMARK_TRES_PCS.md)

## Qué mostrar al presentar

- **Primero**, el reparto real de lotes en la web y el conteo de tareas por worker físico.
- **Después**, el benchmark de 36 modelos completos. En la prueba registrada, las medianas fueron **46,77 s y 18,22 s**. Cada configuración tuvo idénticos MAE, RMSE, log loss y pérdida objetivo en validación.
- **Al explicar los tiempos**, identificar la tarea de cada prueba. SGD sincroniza gradientes en cada lote. El benchmark comunica cada configuración y su resultado una vez por entrenamiento completo. El **2,57×** se midió en esta segunda carga.

Los resultados ya medidos están guardados en el repositorio para mostrarlos si necesitan recuperar una prueba interrumpida. [Evidencia de SGD en vivo](PRUEBA_TRES_PCS_EVIDENCIA.json) · [Evidencia por configuración del benchmark](BENCHMARK_TRES_PCS_EVIDENCIA.json)

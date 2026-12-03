[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$OnePC,
    [Parameter(Mandatory)][string]$ThreePCs,
    [string]$Output
)

$ErrorActionPreference = 'Stop'
$local = Get-Content -LiteralPath $OnePC -Raw | ConvertFrom-Json
$remote = Get-Content -LiteralPath $ThreePCs -Raw | ConvertFrom-Json
if ($local.dataset_id -ne $remote.dataset_id -or $local.snapshot_sha256 -ne $remote.snapshot_sha256) {
    throw 'Las dos pruebas deben usar el mismo dataset y snapshot.'
}
if ($local.jobs.Count -ne 36 -or ($local.jobs | ConvertTo-Json -Depth 6 -Compress) -cne ($remote.jobs | ConvertTo-Json -Depth 6 -Compress)) {
    throw 'Los planes de entrenamiento difieren.'
}

function Get-Measurements($Record, [string[]]$ExpectedWorkers) {
    $workers = @($Record.slots_by_worker.PSObject.Properties.Name | Sort-Object)
    if (($workers -join ',') -ne (($ExpectedWorkers | Sort-Object) -join ',')) {
        throw "Faltan máquinas o hay máquinas inesperadas: $($workers -join ', ')"
    }
    if ($Record.error -or $Record.rounds.Count -lt 4 -or !$Record.rounds[0].warmup) {
        throw 'La prueba debe completar el calentamiento y al menos tres mediciones.'
    }
    $expectedIDs = ($Record.jobs.id | Sort-Object) -join ','
    foreach ($round in $Record.rounds) {
        if ($round.seconds -le 0 -or (($round.results.id | Sort-Object) -join ',') -ne $expectedIDs) {
            throw 'Una ronda no terminó exactamente los trabajos del plan.'
        }
        if ((($round.results.worker | Sort-Object -Unique) -join ',') -ne ($workers -join ',')) {
            throw 'Una ronda no recibió trabajo de todas las máquinas previstas.'
        }
    }
    $measured = @($Record.rounds | Where-Object { !$_.warmup })
    if ($measured.Count -ne $Record.rounds.Count - 1) {
        throw 'Solo la primera ronda puede ser de calentamiento.'
    }
    return $measured
}

$localRounds = @(Get-Measurements $local @('local'))
$remoteRounds = @(Get-Measurements $remote @('local','pc2','pc3'))
if ($localRounds.Count -ne $remoteRounds.Count -or $local.slots_by_worker.local -ne $remote.slots_by_worker.local) {
    throw 'Se requieren las mismas repeticiones y la misma concurrencia en la PC maestra.'
}

function Get-Median([double[]]$Values) {
    $ordered = @($Values | Sort-Object)
    $middle = [int][Math]::Floor($ordered.Count / 2)
    if ($ordered.Count % 2 -eq 1) { return $ordered[$middle] }
    return ($ordered[$middle - 1] + $ordered[$middle]) / 2
}

$reference = @{}
foreach ($job in $localRounds[0].results) { $reference[[int]$job.id] = $job.validation }
$maxDifferences = [ordered]@{ mae = 0.0; rmse = 0.0; log_loss = 0.0; objective_loss = 0.0 }
$metrics = @($maxDifferences.Keys)
foreach ($round in @($local.rounds) + @($remote.rounds)) {
    foreach ($job in $round.results) {
        $expected = $reference[[int]$job.id]
        if ($expected.examples -ne $job.validation.examples) { throw "Conjunto de validación diferente en tarea $($job.id)." }
        foreach ($metric in $metrics) {
            if ($null -eq $expected.$metric -or $null -eq $job.validation.$metric) {
                throw "Falta la métrica $metric de la tarea $($job.id)."
            }
            $maxDifferences[$metric] = [Math]::Max($maxDifferences[$metric], [Math]::Abs($expected.$metric - $job.validation.$metric))
        }
    }
}
foreach ($metric in $metrics) {
    if ($maxDifferences[$metric] -gt 1e-9) {
        throw "La métrica $metric no coincide dentro de la tolerancia."
    }
}

$localMedian = Get-Median $localRounds.seconds
$remoteMedian = Get-Median $remoteRounds.seconds
$result = [ordered]@{
    dataset_id = $local.dataset_id
    snapshot_sha256 = $local.snapshot_sha256
    one_pc_median_seconds = $localMedian
    three_pcs_median_seconds = $remoteMedian
    speedup = $localMedian / $remoteMedian
    max_mae_difference = $maxDifferences['mae']
    max_rmse_difference = $maxDifferences['rmse']
    max_log_loss_difference = $maxDifferences['log_loss']
    max_objective_loss_difference = $maxDifferences['objective_loss']
    one_pc = $local
    three_pcs = $remote
}
$json = $result | ConvertTo-Json -Depth 15
if ($Output) {
    [IO.File]::WriteAllText($ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($Output), $json + [Environment]::NewLine)
}
[pscustomobject]$result | Select-Object one_pc_median_seconds,three_pcs_median_seconds,speedup,max_mae_difference,max_rmse_difference,max_log_loss_difference,max_objective_loss_difference

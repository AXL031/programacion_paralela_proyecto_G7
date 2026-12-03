[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$MasterIP
)

$ErrorActionPreference = 'Stop'
$repo = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..')).Path
$previousMasterIP = $env:MASTER_TAILSCALE_IP

function Invoke-CheckedProgram([string]$Program, [string[]]$Arguments) {
    & $Program @Arguments
    if ($LASTEXITCODE -ne 0) {
        throw "$Program devolvió el código $LASTEXITCODE."
    }
}

Push-Location -LiteralPath $repo
try {
    $env:MASTER_TAILSCALE_IP = $MasterIP
    $os = Invoke-CheckedProgram docker @('info', '--format', '{{.OSType}}')
    if ($os -ne 'linux') { throw 'Abre Docker Desktop en modo contenedores Linux.' }

    & (Join-Path $PSScriptRoot 'init-env.ps1')
    & (Join-Path $PSScriptRoot 'download-data.ps1')
    $compose = @('compose', '-p', 'transporte-3pc', '-f', 'docker-compose.yml', '-f', 'compose.3pc.yml', '--profile', 'jobs', '--profile', 'tools')
    Invoke-CheckedProgram docker ($compose + @('build', 'master', 'api', 'web', 'loader', 'local-worker-1'))
    Invoke-CheckedProgram docker ($compose + @('up', '-d', '--no-build', '--wait', 'mongo', 'master', 'redis', 'api', 'web', 'local-worker-1', 'local-worker-2', 'local-worker-3'))

    $output = Join-Path $repo 'data/presentacion-3pc'
    $grid = Join-Path $output 'grid-15d'
    $sgd = Join-Path $output 'sgd-workers'
    New-Item -ItemType Directory -Force -Path $grid, $sgd | Out-Null

    $quick = (Invoke-CheckedProgram docker ($compose + @('run', '--rm', '--no-deps', '-T', 'loader', '-config', 'configs/quick.json'))) -join [Environment]::NewLine
    $snapshot = ($quick | ConvertFrom-Json).manifest.snapshot
    $snapshotFile = Join-Path $repo $snapshot.path
    if ((Get-FileHash -LiteralPath $snapshotFile -Algorithm SHA256).Hash -ne $snapshot.sha256) {
        throw 'El snapshot de tres días difiere del manifiesto.'
    }
    [IO.File]::WriteAllText((Join-Path $output 'carga-sgd.json'), $quick)
    $packageSnapshot = Join-Path $sgd $snapshot.path
    New-Item -ItemType Directory -Force -Path (Split-Path -Parent $packageSnapshot) | Out-Null
    Copy-Item -LiteralPath $snapshotFile -Destination $packageSnapshot
    Invoke-CheckedProgram docker @('image', 'save', '-o', (Join-Path $sgd 'g7-worker-3pc.tar'), 'g7-worker:3pc')
    Invoke-CheckedProgram tar.exe @('-a', '-cf', (Join-Path $output 'g7-sgd-workers.zip'), '-C', $sgd, 'g7-worker-3pc.tar', $snapshot.path)

    # Use a separate database so the benchmark load does not select the live demo dataset.
    $expanded = (Invoke-CheckedProgram docker ($compose + @('run', '--rm', '--no-deps', '-T', '-e', 'MONGO_DATABASE=transporte_grid', 'loader', '-config', 'configs/demo.json'))) -join [Environment]::NewLine
    $manifest = ($expanded | ConvertFrom-Json).manifest
    $source = Join-Path $repo $manifest.snapshot.path
    $target = Join-Path $grid 'features.ndjson'
    Copy-Item -LiteralPath $source -Destination $target
    if ((Get-FileHash -LiteralPath $target -Algorithm SHA256).Hash -ne $manifest.snapshot.sha256) {
        throw 'El snapshot de 15 días difiere del manifiesto.'
    }
    $manifest.snapshot.path = 'features.ndjson'
    [IO.File]::WriteAllText((Join-Path $grid 'manifest.json'), ($manifest | ConvertTo-Json -Depth 12))

    $tokenFile = Join-Path $grid 'benchmark.token'
    if (!(Test-Path -LiteralPath $tokenFile)) {
        $bytes = New-Object byte[] 32
        $random = [Security.Cryptography.RandomNumberGenerator]::Create()
        try { $random.GetBytes($bytes) } finally { $random.Dispose() }
        [IO.File]::WriteAllText($tokenFile, [Convert]::ToBase64String($bytes))
    }

    Invoke-CheckedProgram docker ($compose + @('run', '--rm', '--no-deps', '-T', '-e', 'GOOS=windows', '-e', 'GOARCH=amd64', '-e', 'CGO_ENABLED=0', 'dev', 'go', 'build', '-trimpath', '-o', 'data/presentacion-3pc/grid-15d/g7-grid.exe', './cmd/benchmark-grid'))
    Invoke-CheckedProgram docker @('build', '-f', 'deploy/go.Dockerfile', '--build-arg', 'COMMAND=benchmark-grid', '-t', 'g7-benchmark-grid:local', '.')
    Invoke-CheckedProgram tar.exe @('-a', '-cf', (Join-Path $output 'g7-grid-15d.zip'), '-C', $grid, 'g7-grid.exe', 'features.ndjson', 'manifest.json', 'benchmark.token')

    Write-Host "Demo lista en http://127.0.0.1:3001. Paquetes de workers en $output."
} finally {
    $env:MASTER_TAILSCALE_IP = $previousMasterIP
    Pop-Location
}

#Requires -Version 7.4
param(
    [Parameter(Mandatory)][string]$GrafanaHome,
    [Parameter(Mandatory)][string]$PrometheusExe,
    [string]$Runs = (Join-Path $PSScriptRoot '../runs'),
    [string]$DataDir = (Join-Path $PSScriptRoot '../.observability')
)

$ErrorActionPreference = 'Stop'
$project = (Get-Item -LiteralPath (Join-Path $PSScriptRoot '..')).FullName
$grafana = (Get-Item -LiteralPath $GrafanaHome).FullName
$grafanaExe = (Get-Item -LiteralPath (Join-Path $grafana 'bin/grafana.exe')).FullName
$prometheus = (Get-Item -LiteralPath $PrometheusExe).FullName
$runsPath = (New-Item -ItemType Directory -Force -Path $Runs).FullName
$data = (New-Item -ItemType Directory -Force -Path $DataDir).FullName
$grafanaData = (New-Item -ItemType Directory -Force -Path (Join-Path $data 'grafana')).FullName
$workspace = New-Item -ItemType Directory -Force -Path (Join-Path $data ('session-' + [guid]::NewGuid()))
$provisioning = New-Item -ItemType Directory -Force -Path (Join-Path $workspace.FullName 'provisioning')
Copy-Item -LiteralPath (Join-Path $project 'observability/provisioning/dashboards') -Destination $provisioning.FullName -Recurse
Copy-Item -LiteralPath (Join-Path $project 'observability/provisioning/datasources') -Destination $provisioning.FullName -Recurse

$promConfig = Join-Path $workspace.FullName 'prometheus.yml'
(Get-Content -LiteralPath (Join-Path $project 'observability/prometheus.yml') -Raw).Replace('metrics:9469', '127.0.0.1:9469') |
    Set-Content -LiteralPath $promConfig -Encoding utf8NoBOM
$source = Join-Path $provisioning.FullName 'datasources/prometheus.yml'
(Get-Content -LiteralPath $source -Raw).Replace('http://prometheus:9090', 'http://127.0.0.1:9099') |
    Set-Content -LiteralPath $source -Encoding utf8NoBOM
$dashboardProvider = Join-Path $provisioning.FullName 'dashboards/chaos.yml'
$dashboardPath = (Join-Path $project 'observability/dashboards').Replace('\', '/') | ConvertTo-Json -Compress
(Get-Content -LiteralPath $dashboardProvider -Raw).Replace('/var/lib/grafana/dashboards', $dashboardPath) |
    Set-Content -LiteralPath $dashboardProvider -Encoding utf8NoBOM

function ConvertTo-ObservabilityArgument([string]$Value) {
    '"' + $Value + '"'
}

function Wait-ObservabilityEndpoint([string]$Url, [System.Diagnostics.Process]$Process) {
    for ($attempt = 0; $attempt -lt 30; $attempt++) {
        $Process.Refresh()
        if ($Process.HasExited) { throw "Process exited before $Url became ready. See $($workspace.FullName)." }
        try {
            Invoke-WebRequest -Uri $Url -TimeoutSec 1 -ProgressAction SilentlyContinue -ErrorAction Stop | Out-Null
            return
        } catch {
            Start-Sleep -Milliseconds 500
        }
    }
    throw "Timed out waiting for $Url"
}

$children = @()
try {
    foreach ($port in @(9469, 9099, 3300)) {
        $listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, $port)
        try { $listener.Start() } finally { $listener.Stop() }
    }
    $exporter = Join-Path $workspace.FullName 'chaos.exe'
    Push-Location -LiteralPath $project
    try {
        go build -o $exporter ./cmd/chaos
        if ($LASTEXITCODE -ne 0) { throw 'Could not build the metrics exporter' }
    } finally { Pop-Location }

    $children += Start-Process -FilePath $exporter -ArgumentList @('metrics', '-runs', (ConvertTo-ObservabilityArgument $runsPath)) -WindowStyle Hidden -PassThru
    Wait-ObservabilityEndpoint 'http://127.0.0.1:9469/metrics' $children[-1]
    $promData = Join-Path $data 'prometheus'
    $children += Start-Process -FilePath $prometheus -ArgumentList @(
        ('--config.file=' + (ConvertTo-ObservabilityArgument $promConfig)),
        ('--storage.tsdb.path=' + (ConvertTo-ObservabilityArgument $promData)),
        '--web.listen-address=127.0.0.1:9099', '--storage.tsdb.retention.time=7d'
    ) -WindowStyle Hidden -PassThru -RedirectStandardError (Join-Path $workspace.FullName 'prometheus.log')
    Wait-ObservabilityEndpoint 'http://127.0.0.1:9099/-/ready' $children[-1]

    $grafanaProcess = @{
        FilePath = $grafanaExe
        ArgumentList = @('server', '--homepath', (ConvertTo-ObservabilityArgument $grafana))
        WindowStyle = 'Hidden'
        PassThru = $true
        RedirectStandardOutput = (Join-Path $workspace.FullName 'grafana.log')
        Environment = @{
            GF_SERVER_HTTP_ADDR = '127.0.0.1'
            GF_SERVER_HTTP_PORT = '3300'
            GF_PATHS_PROVISIONING = $provisioning.FullName
            GF_PATHS_DATA = $grafanaData
            GF_AUTH_ANONYMOUS_ENABLED = 'true'
            GF_AUTH_ANONYMOUS_ORG_ROLE = 'Viewer'
            GF_AUTH_DISABLE_LOGIN_FORM = 'true'
            GF_SECURITY_DISABLE_INITIAL_ADMIN_CREATION = 'true'
            GF_USERS_ALLOW_SIGN_UP = 'false'
            GF_ANALYTICS_REPORTING_ENABLED = 'false'
            GF_ANALYTICS_CHECK_FOR_UPDATES = 'false'
            GF_ANALYTICS_CHECK_FOR_PLUGIN_UPDATES = 'false'
        }
    }
    $children += Start-Process @grafanaProcess
    Wait-ObservabilityEndpoint 'http://127.0.0.1:3300/api/health' $children[-1]
    Wait-ObservabilityEndpoint 'http://127.0.0.1:3300/api/dashboards/uid/agent-chaos-lab' $children[-1]
    Write-Output 'Dashboard http://127.0.0.1:3300/d/agent-chaos-lab'
    Write-Output 'Press Ctrl+C in this terminal to stop the stack.'
    Wait-Process -InputObject $children -Any
    throw "An observability process exited. See $($workspace.FullName)."
} finally {
    foreach ($child in $children) {
        $child.Refresh()
        if (!$child.HasExited) { Stop-Process -InputObject $child -ErrorAction SilentlyContinue }
    }
}

param(
    [Parameter(Mandatory)][string]$Runs
)

$ErrorActionPreference = 'Stop'
$examples = Join-Path $PSScriptRoot '../examples'
$destination = (New-Item -ItemType Directory -Force -Path $Runs).FullName
$reports = [ordered]@{
    'crash' = 'harness-repeated-replay.json'
    'support-replay' = 'support-harness-replay.json'
    'support-local' = 'support-local-comparison.json'
}

foreach ($entry in $reports.GetEnumerator()) {
    $run = (New-Item -ItemType Directory -Force -Path (Join-Path $destination ('chaos-replay-demo-' + $entry.Key))).FullName
    $source = Join-Path $examples $entry.Value
    $report = Join-Path $run 'report.json'
    if (Test-Path -LiteralPath $report) {
        if ((Get-FileHash -LiteralPath $source).Hash -ne (Get-FileHash -LiteralPath $report).Hash) {
            throw "A different report already exists at $report"
        }
    } else {
        [IO.File]::Copy((Get-Item -LiteralPath $source).FullName, $report, $false)
    }
}
Write-Output "Seeded three recorded benchmark reports in $destination"

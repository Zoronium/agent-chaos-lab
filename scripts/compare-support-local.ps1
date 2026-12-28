param(
    [Parameter(Mandatory)][string]$Model,
    [ValidateRange(1, 4)][int]$Repeats = 3,
    [string]$Output = 'support-local-comparison.json',
    [string]$Image = 'agent-chaos-lab:comparison'
)

$ErrorActionPreference = 'Stop'
$modelFile = Get-Item -LiteralPath $Model
if ($modelFile.PSIsContainer -or $modelFile.Extension -ne '.gguf' -or $modelFile.FullName.Contains(',')) {
    throw 'Model must be a GGUF file with a comma-free path'
}
if (Test-Path -LiteralPath $Output) { throw "Report already exists at $Output" }
$modelHash = (Get-FileHash -Algorithm SHA256 -LiteralPath $modelFile.FullName).Hash.ToLowerInvariant()
$comparisonImageId = docker image inspect --format '{{.Id}}' $Image
if ($LASTEXITCODE -ne 0) { throw 'Build the comparison image before running the trials' }
$plannedTrials = 8 * $Repeats + 4
$requestCap = 6 * $plannedTrials + 3
$tokenCap = 1536 * $plannedTrials
$runner = $null
$inference = $null
try {
    $runner = docker run --rm -d --init --network none --cap-drop ALL --security-opt no-new-privileges --memory 900m --entrypoint sleep $Image 2400
    if ($LASTEXITCODE -ne 0) { throw 'Could not start the comparison container' }
    $modelImage = 'ghcr.io/ggml-org/llama.cpp:server@sha256:997afcc08f53e946733e60c3677171103c47cd0d588b68375f30eca3978a5647'
    $modelMount = 'type=bind,source=' + $modelFile.FullName + ',target=/model.gguf,readonly'
    $inferenceArgs = @(
        'run', '--rm', '-d', '--network', "container:$runner", '--cap-drop', 'ALL', '--memory', '2500m',
        '--security-opt', 'no-new-privileges', '--mount', $modelMount, $modelImage,
        '--host', '127.0.0.1', '--port', '8080', '--model', '/model.gguf',
        '--threads', '4', '--parallel', '1', '--ctx-size', '2048', '--no-context-shift', '--jinja'
    )
    $inference = docker @inferenceArgs
    if ($LASTEXITCODE -ne 0) { throw 'Could not start the shared local model' }
    $ready = $false
    for ($attempt = 0; $attempt -lt 32; $attempt++) {
        docker exec $runner python -c "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8080/health', timeout=1).close()" 2>$null
        if ($LASTEXITCODE -eq 0) { $ready = $true; break }
        Start-Sleep -Seconds 1
    }
    if (!$ready) { throw 'Local model did not become ready' }
    $report = docker exec $runner python /opt/compare_support_local.py --model-name $modelFile.Name --model-sha256 $modelHash --repeats $Repeats --max-requests $requestCap --max-tokens $tokenCap
    $status = $LASTEXITCODE
    if (!$report) { throw 'Comparison failed before emitting a report' }
    $document = $report | ConvertFrom-Json -AsHashtable
    $document['environment'] = [ordered]@{
        comparison_image = $comparisonImageId
        model_server = $modelImage
        pi = '1.12.0'
        claude_code = '2.1.80'
        model_temperature = 0
        model_seed = 42
    }
    $document | ConvertTo-Json -Depth 90 | Set-Content -LiteralPath $Output -Encoding utf8
    if ($status -ne 0) { throw "Comparison stopped. Partial report saved to $Output" }
    Write-Output "Comparison report saved to $Output"
} finally {
    if ($inference) { docker stop --time 1 $inference | Out-Null }
    if ($runner) { docker stop --time 1 $runner | Out-Null }
}

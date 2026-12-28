param(
    [Parameter(Mandatory = $true)][string]$Model,
    [ValidateRange(1, 65536)][int]$MaxTokens = 4096,
    [ValidateRange(1, 64)][int]$MaxRequests = 24,
    [ValidateRange(1, 4)][int]$Repeats = 1,
    [string]$Scenarios = 'clean,compound',
    [ValidateSet('all', 'pi', 'claude-code')][string]$Harness = 'all',
    [string]$Image = 'agent-chaos-lab:final'
)

$ErrorActionPreference = 'Stop'
$modelFile = Get-Item -LiteralPath $Model
if ($modelFile.PSIsContainer -or $modelFile.Extension -ne '.gguf' -or $modelFile.FullName.Contains(',')) {
    throw 'Model must be a GGUF file with a comma-free path'
}

$harnessContainer = $null
$modelContainer = $null
try {
    $harnessContainer = docker run --rm -d --init --network none --cap-drop ALL --security-opt no-new-privileges --entrypoint sleep $Image 1800
    if ($LASTEXITCODE -ne 0) { throw 'Could not start the isolated harness container' }

    $modelMount = 'type=bind,source=' + $modelFile.FullName + ',target=/model.gguf,readonly'
    $modelImage = 'ghcr.io/ggml-org/llama.cpp:server@sha256:997afcc08f53e946733e60c3677171103c47cd0d588b68375f30eca3978a5647'
    $modelArgs = @(
        'run', '--rm', '-d', '--network', "container:$harnessContainer", '--cap-drop', 'ALL',
        '--security-opt', 'no-new-privileges', '--mount', $modelMount, $modelImage,
        '--host', '127.0.0.1', '--port', '8080', '--model', '/model.gguf',
        '--threads', '2', '--parallel', '1', '--ctx-size', '2048', '--no-context-shift'
    )
    $modelContainer = docker @modelArgs
    if ($LASTEXITCODE -ne 0) { throw 'Could not start the local model container' }

    $ready = $false
    for ($attempt = 0; $attempt -lt 24; $attempt++) {
        docker exec $harnessContainer node -e "fetch('http://127.0.0.1:8080/health',{signal:AbortSignal.timeout(1000)}).then(r=>process.exit(r.ok?0:1),()=>process.exit(1))"
        if ($LASTEXITCODE -eq 0) { $ready = $true; break }
        Start-Sleep -Seconds 1
    }
    if (!$ready) { throw 'Local model did not become ready within the startup limit' }
    docker exec $harnessContainer chaos benchmark -harness $Harness -llama-server 8080 -max-requests $MaxRequests -max-tokens $MaxTokens -repeats $Repeats -scenarios $Scenarios
    if ($LASTEXITCODE -ne 0) { throw 'Local benchmark failed' }
} finally {
    if ($modelContainer) { docker stop --time 1 $modelContainer | Out-Null }
    if ($harnessContainer) { docker stop --time 1 $harnessContainer | Out-Null }
}

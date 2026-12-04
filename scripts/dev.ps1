<#
.SYNOPSIS
  Clearline local developer entrypoint for Windows PowerShell.
.EXAMPLE
  .\scripts\dev.ps1 up
  .\scripts\dev.ps1 check
  .\scripts\dev.ps1 seed
  .\scripts\dev.ps1 audit
#>
[CmdletBinding()]
param(
    [Parameter(Position = 0)]
    [ValidateSet('up', 'down', 'build', 'vet', 'test', 'check', 'lab', 'seed', 'audit', 'bench', 'api', 'worker', 'web')]
    [string] $Task = 'check'
)

$ErrorActionPreference = 'Stop'

function Resolve-GoExe {
    $cmd = Get-Command go -ErrorAction SilentlyContinue
    if ($cmd) { return $cmd.Source }
    $candidates = @(
        (Join-Path $env:LOCALAPPDATA 'Programs\Go\bin\go.exe'),
        'C:\Program Files\Go\bin\go.exe'
    )
    foreach ($c in $candidates) {
        if (Test-Path $c) { return $c }
    }
    throw 'Go executable not found. Install Go or add go.exe to PATH.'
}

function Invoke-Checked {
    param(
        [Parameter(Mandatory)] [string] $Exe,
        [Parameter(Mandatory)] [string[]] $CmdArgs
    )
    & $Exe @CmdArgs
    if ($LASTEXITCODE -ne 0) {
        exit $LASTEXITCODE
    }
}

$repoRoot = Split-Path $PSScriptRoot -Parent
Push-Location $repoRoot
try {
    switch ($Task) {
        'up'     { Invoke-Checked 'docker' @('compose', 'up', '-d', '--wait') }
        'down'   { Invoke-Checked 'docker' @('compose', 'down') }
        'build'  { Invoke-Checked (Resolve-GoExe) @('build', './...') }
        'vet'    { Invoke-Checked (Resolve-GoExe) @('vet', './...') }
        'test'   { Invoke-Checked (Resolve-GoExe) @('test', './...') }
        'check'  {
            $go = Resolve-GoExe
            Invoke-Checked $go @('vet', './...')
            Invoke-Checked $go @('build', './...')
            Invoke-Checked $go @('test', './...')
        }
        'lab'    { Invoke-Checked (Resolve-GoExe) @('run', './cmd/lab', 'list') }
        'seed'   { Invoke-Checked (Resolve-GoExe) @('run', './cmd/lab', 'seed') }
        'audit'  { Invoke-Checked (Resolve-GoExe) @('run', './cmd/lab', 'invariant-audit') }
        'bench'  { Invoke-Checked (Resolve-GoExe) @('run', './cmd/lab', 'sustained-benchmark') }
        'api'    { Invoke-Checked (Resolve-GoExe) @('run', './cmd/issuer', 'api') }
        'worker' { Invoke-Checked (Resolve-GoExe) @('run', './cmd/issuer', 'worker') }
        'web'    { Invoke-Checked 'pnpm' @('--dir', 'web', 'dev') }
    }
} finally {
    Pop-Location
}

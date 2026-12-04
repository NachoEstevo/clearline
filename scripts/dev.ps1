<#
.SYNOPSIS
  Clearline local developer entrypoint for Windows PowerShell.
.EXAMPLE
  .\scripts\dev.ps1 up
  .\scripts\dev.ps1 check
  .\scripts\dev.ps1 lab
#>
[CmdletBinding()]
param(
    [Parameter(Position = 0)]
    [ValidateSet('up', 'down', 'build', 'vet', 'test', 'check', 'lab', 'api', 'worker')]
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

$repoRoot = Split-Path $PSScriptRoot -Parent
Push-Location $repoRoot
try {
    switch ($Task) {
        'up'     { docker compose up -d --wait }
        'down'   { docker compose down }
        'build'  { & (Resolve-GoExe) build ./... }
        'vet'    { & (Resolve-GoExe) vet ./... }
        'test'   { & (Resolve-GoExe) test ./... }
        'check'  {
            $go = Resolve-GoExe
            & $go vet ./...
            & $go build ./...
            & $go test ./...
        }
        'lab'    { & (Resolve-GoExe) run ./cmd/lab list }
        'api'    { & (Resolve-GoExe) run ./cmd/issuer api }
        'worker' { & (Resolve-GoExe) run ./cmd/issuer worker }
    }
} finally {
    Pop-Location
}

[CmdletBinding()]
param()

$ErrorActionPreference = 'Stop'
$exe = Join-Path $PSScriptRoot 'dist\forever-xp-local-pilot.exe'
if (-not (Test-Path -LiteralPath $exe -PathType Leaf)) {
    throw 'Build dist\forever-xp-local-pilot.exe first. See the local Discord pilot section in README.md.'
}

$running = Get-Process -Name 'forever-xp-local-pilot' -ErrorAction SilentlyContinue |
    Where-Object { $_.Path -eq $exe }
foreach ($process in $running) {
    if ($process.HasExited) { continue }
    [void]$process.CloseMainWindow()
    if (-not $process.WaitForExit(3000)) {
        throw 'Forever XP Setup is still open. Close any open dialogs and try again.'
    }
}

Start-Process -FilePath $exe -WorkingDirectory (Split-Path -Parent $exe)

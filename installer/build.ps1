<#
.SYNOPSIS
Builds rap.exe, the installer and SHA256SUMS.txt into dist\. CI runs this same script.
.EXAMPLE
installer\build.ps1 -Version 3.0.0 -Test
installer\build.ps1 -Version 3.0.0 -Iscc C:\tools\innosetup\tools\ISCC.exe
#>
param(
    [string]$Version = '0.0.0-dev',
    [switch]$Test,
    [string]$Iscc
)
$ErrorActionPreference = 'Stop'

if ($Version -notmatch '^v?(\d+\.\d+\.\d+)(-[0-9A-Za-z.-]+)?$') { throw "Version must look like 3.0.0 or v3.0.0-rc.1, got '$Version'" }
$numeric = "$($Matches[1]).0"
$plain = $Version -replace '^v', ''

function Assert-Exit([string]$What) { if ($LASTEXITCODE -ne 0) { throw "$What failed with exit code $LASTEXITCODE" } }

Set-Location (Split-Path $PSScriptRoot)
$env:CGO_ENABLED = '0'
# Without this Tailscale opens a TCP port on every network, also the local one, for features RAP does not use.
$env:GOFLAGS = '-tags=ts_omit_peerapiserver'

if ($Test) {
    # A CRLF checkout makes gofmt list every file, so look again with LF endings.
    $files = @(gofmt -l .); Assert-Exit 'gofmt'
    $tmp = Join-Path ([IO.Path]::GetTempPath()) "rap-gofmt-$PID.go"
    $bad = foreach ($f in $files) {
        [IO.File]::WriteAllText($tmp, [IO.File]::ReadAllText((Resolve-Path $f)).Replace("`r`n", "`n"))
        if (gofmt -l $tmp) { $f }
    }
    Remove-Item $tmp -ErrorAction SilentlyContinue
    if ($bad) { throw "Not gofmt formatted:`n$($bad -join "`n")" }
    go vet ./...; Assert-Exit 'go vet'
    # -short on shared CI runners: it leaves out the tests that need a real screen or assert frame rates.
    $flags = @(if ($env:CI) { '-short' })
    go test @flags ./...; Assert-Exit 'go test'
    # Informative only: a new advisory must not block a release by itself.
    go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
    if ($LASTEXITCODE -ne 0) {
        $msg = 'govulncheck found called vulnerabilities, or could not run. Read its output above.'
        if ($env:GITHUB_ACTIONS) { Write-Host "::warning::$msg" } else { Write-Warning $msg }
    }
}

New-Item -ItemType Directory -Force dist | Out-Null
Remove-Item dist\rap.exe, dist\RAP-Setup-*.exe, dist\SHA256SUMS.txt -ErrorAction SilentlyContinue

# Stamp the version into the resources for this build only, so the tree stays clean.
$syso = Join-Path $PWD 'cmd\rap\rsrc_windows_amd64.syso'
$saved = [IO.File]::ReadAllBytes($syso)
try {
    go run github.com/tc-hib/go-winres@v0.3.3 make --in installer/winres.json --out cmd/rap/rsrc --arch amd64 --file-version $numeric --product-version $numeric
    Assert-Exit 'go-winres'
    go build -trimpath -ldflags "-H windowsgui -s -w -X main.version=v$plain" -o dist\rap.exe ./cmd/rap
    Assert-Exit 'go build'
} finally {
    [IO.File]::WriteAllBytes($syso, $saved)
}
$out = @('rap.exe')

if (-not $Iscc) {
    $Iscc = @(
        (Get-Command ISCC.exe -ErrorAction SilentlyContinue).Source
        "${env:ProgramFiles(x86)}\Inno Setup 6\ISCC.exe"
        "$env:LOCALAPPDATA\Programs\Inno Setup 6\ISCC.exe"
    ) | Where-Object { $_ -and (Test-Path $_) } | Select-Object -First 1
}
if ($Iscc) {
    & $Iscc /Qp "/DMyAppVersion=$plain" "/DMyAppNumericVersion=$numeric" installer\rap.iss
    Assert-Exit 'ISCC'
    $out = @("RAP-Setup-$plain.exe") + $out
} else {
    Write-Warning 'ISCC.exe not found: no installer built. Pass -Iscc <path to ISCC.exe>.'
}

$sums = foreach ($n in $out) { "$((Get-FileHash "dist\$n" -Algorithm SHA256).Hash.ToLower())  $n`n" }
[IO.File]::WriteAllText((Join-Path $PWD 'dist\SHA256SUMS.txt'), -join $sums)
Get-ChildItem dist | Select-Object Name, Length

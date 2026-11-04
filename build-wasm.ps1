# Builds the browser (WASM) version into .\web
$ErrorActionPreference = "Stop"
Set-Location $PSScriptRoot
$goroot = go env GOROOT
$exec = Join-Path $goroot "lib\wasm\wasm_exec.js"
if (-not (Test-Path $exec)) { $exec = Join-Path $goroot "misc\wasm\wasm_exec.js" }  # Go < 1.24
Copy-Item $exec web\wasm_exec.js -Force
$env:GOOS = "js"; $env:GOARCH = "wasm"
try { go build -trimpath -ldflags="-s -w" -o web\ps2mc.wasm .\wasm }
finally { Remove-Item Env:GOOS, Env:GOARCH }
Write-Host "Built web\ps2mc.wasm - serve .\web with any static server (e.g. npx serve web)"

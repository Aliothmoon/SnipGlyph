param(
    [switch]$RebuildNative,
    [switch]$NoPGO,
    [switch]$HotReload
)

$ErrorActionPreference = 'Stop'
$RepoRoot = Split-Path -Parent $MyInvocation.MyCommand.Path
Set-Location $RepoRoot

$ZigDir = 'F:\Environment\zig'
if (-not (Test-Path "$ZigDir\zcc.exe")) {
    throw "Zig toolchain shims not found at $ZigDir. Expected $ZigDir\zcc.exe."
}

$env:PATH = "$ZigDir;$env:PATH"
$env:ZIG_GLOBAL_CACHE_DIR = "$ZigDir\cache"
$env:CC = "$ZigDir\zcc.exe"
$env:CXX = "$ZigDir\zcxx.exe"
$env:CC_x86_64_pc_windows_gnu = "$ZigDir\zcc.exe"
$env:CXX_x86_64_pc_windows_gnu = "$ZigDir\zcxx.exe"
$env:AR_x86_64_pc_windows_gnu = "$ZigDir\ar.exe"

$StaticLib = Join-Path $RepoRoot 'native\snipglyph_native\target\x86_64-pc-windows-gnu\release\libsnipglyph_native.a'
if ($RebuildNative -or -not (Test-Path $StaticLib)) {
    Write-Host '==> Building Rust static archive libsnipglyph_native.a (x86_64-pc-windows-gnu, Fat-LTO)...' -ForegroundColor Cyan
    Push-Location (Join-Path $RepoRoot 'native\snipglyph_native')
    try {
        cargo build --release --target x86_64-pc-windows-gnu
    } finally {
        Pop-Location
    }
    $Sysroot = (& rustc --print sysroot).Trim()
    $Objcopy = Join-Path $Sysroot 'lib\rustlib\x86_64-pc-windows-msvc\bin\llvm-objcopy.exe'
    if (Test-Path $Objcopy) {
        $StripTmp = 'F:\DevCache\snipglyph_ar_strip'
        if (Test-Path $StripTmp) { Remove-Item -Recurse -Force $StripTmp }
        New-Item -ItemType Directory -Path $StripTmp | Out-Null
        try {
            $Rcgu = @(& "$ZigDir\ar.exe" t $StaticLib | Where-Object { $_ -like '*.rcgu.o' })
            for ($i = 0; $i -lt $Rcgu.Count; $i += 50) {
                $End = [Math]::Min($i + 49, $Rcgu.Count - 1)
                $Batch = $Rcgu[$i..$End]
                Push-Location $StripTmp
                try { & "$ZigDir\ar.exe" x $StaticLib @Batch } finally { Pop-Location }
                $BatchPaths = $Batch | ForEach-Object { Join-Path $StripTmp $_ }
                foreach ($ObjFile in $BatchPaths) {
                    & $Objcopy --remove-section=.llvmbc --remove-section=.llvmcmd $ObjFile
                }
                & "$ZigDir\ar.exe" r $StaticLib @BatchPaths
            }
            & "$ZigDir\ranlib.exe" $StaticLib
        } finally {
            Remove-Item -Recurse -Force $StripTmp -ErrorAction SilentlyContinue
        }
    }
}

if ($HotReload) {
    Get-Process snipglyph -ErrorAction SilentlyContinue | Stop-Process -Force
    Start-Sleep -Milliseconds 300
}

$BinDir = Join-Path $RepoRoot 'bin'
if (-not (Test-Path $BinDir)) {
    New-Item -ItemType Directory -Path $BinDir | Out-Null
}
$StaleDll = Join-Path $BinDir 'snipglyph_native.dll'
if (Test-Path $StaleDll) {
    Remove-Item -Force $StaleDll
}

$OutExe = Join-Path $BinDir 'snipglyph.exe'
$env:CGO_ENABLED = '1'
$PgoFlag = if ($NoPGO) { '-pgo=off' } else { '-pgo=auto' }

Write-Host "==> Linking single-executable $OutExe ($PgoFlag, WINDOWS_GUI)..." -ForegroundColor Cyan
go build $PgoFlag -trimpath -ldflags="-H=windowsgui -s -w -extldflags=-Wl,--subsystem,windows" -o $OutExe ./cmd/snipglyph

# Verify PE OptionalHeader.Subsystem == 2 (IMAGE_SUBSYSTEM_WINDOWS_GUI) so no console window ever spawns
$Bytes = [System.IO.File]::ReadAllBytes($OutExe)
$PeOff = [BitConverter]::ToInt32($Bytes, 0x3C)
$Subsys = [BitConverter]::ToUInt16($Bytes, $PeOff + 4 + 20 + 68)
if ($Subsys -ne 2) {
    throw "Expected PE Subsystem 2 (WINDOWS_GUI), got $Subsys"
}

$Item = Get-Item $OutExe
Write-Host ("==> Built {0} ({1:N2} MB, zero external DLLs)" -f $Item.FullName, ($Item.Length / 1MB)) -ForegroundColor Green

if ($HotReload) {
    $null = Invoke-CimMethod -ClassName Win32_Process -MethodName Create -Arguments @{
        CommandLine      = "`"$OutExe`""
        CurrentDirectory = $RepoRoot
    }
    Write-Host '==> Hot-reloaded snipglyph.exe on desktop.' -ForegroundColor Green
}

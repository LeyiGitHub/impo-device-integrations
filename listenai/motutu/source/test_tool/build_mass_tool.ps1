[CmdletBinding()]
param(
    [string]$Python = "python",
    [ValidatePattern('^[A-Za-z0-9][A-Za-z0-9_-]*$')]
    [string]$DistName = "LifelikeCoreMassTool",
    [switch]$SkipInstall,
    [switch]$StageOnly
)
$ErrorActionPreference = "Stop"
$repoRoot = [IO.Path]::GetFullPath((Split-Path -Parent $PSScriptRoot))
$distRoot = Join-Path $repoRoot "dist"
$buildRoot = Join-Path $repoRoot "build"
$distDir = Join-Path $distRoot $DistName
$runId = (Get-Date -Format "yyyyMMdd-HHmmss") + "-" + [guid]::NewGuid().ToString("N").Substring(0,8)
$buildDir = Join-Path $buildRoot "pyinstaller-$DistName-$runId"
$stageRoot = Join-Path $buildDir "staging"
$staged = Join-Path $stageRoot $DistName
$backup = Join-Path $buildDir "previous-release"

# Validate exact resolved destinations before any directory move.
foreach ($destination in @(@($distDir, $distRoot), @($staged, $buildRoot), @($backup, $buildRoot))) {
    $full = [IO.Path]::GetFullPath($destination[0])
    $allowed = [IO.Path]::GetFullPath($destination[1])
    if (-not $full.StartsWith($allowed + [IO.Path]::DirectorySeparatorChar, [StringComparison]::OrdinalIgnoreCase)) {
        throw "Unsafe publication path: $full"
    }
}
if ([IO.Path]::GetPathRoot($distDir) -ne [IO.Path]::GetPathRoot($staged)) {
    throw "Publication staging must be on the same volume as dist"
}
foreach ($existing in @($repoRoot, $distRoot, $distDir, $buildRoot, $buildDir, $stageRoot, $staged, $backup)) {
    if ((Test-Path -LiteralPath $existing) -and
        ((Get-Item -LiteralPath $existing).Attributes -band [IO.FileAttributes]::ReparsePoint)) {
        throw "Refusing publication through a junction/symlink: $existing"
    }
}

Push-Location $repoRoot
try {
    & $Python -c "import struct,sys; assert struct.calcsize('P') == 8, 'Windows x64 Python required'; assert sys.version_info[:2] == (3,12), 'Use Python 3.12 for the Windows 10 release'; print(sys.version)"
    if ($LASTEXITCODE -ne 0) { throw "Windows 10 build runtime check failed" }
    if (-not $SkipInstall) {
        & $Python -m pip install -r "test_tool\requirements_mass_tool.txt"
        if ($LASTEXITCODE -ne 0) { throw "Dependency installation failed" }
    }
    New-Item -ItemType Directory -Path $buildDir -Force | Out-Null
    New-Item -ItemType Directory -Path $distRoot -Force | Out-Null
    $versionFile = Join-Path $buildDir "version-info.txt"
    & $Python -m test_tool.write_version_info $versionFile $DistName
    if ($LASTEXITCODE -ne 0) { throw "Version metadata generation failed" }
    $pyInstallerArgs = @(
        "-m", "PyInstaller", "--noconfirm", "--clean", "--windowed", "--onedir",
        "--name", $DistName, "--distpath", $stageRoot, "--workpath", $buildDir,
        "--specpath", $buildDir, "--paths", $repoRoot,
        "--version-file", $versionFile,
        "--hidden-import", "test_tool.mass_tool_support",
        "--hidden-import", "test_tool.peripheral_suite",
        "--hidden-import", "test_tool.packaged_selftest",
        "--hidden-import", "statistics",
        "--collect-all", "tkinterdnd2",
        "--add-data", "tools\v2_test_bench.py;tools",
        "--add-data", "tools\tdoa_direction_dashboard.py;tools",
        "--add-data", "tools\nfc_board_pair_test.py;tools",
        "--add-data", "tools\nfc_peer_dashboard.py;tools",
        "--add-data", "tools\nfc_speed_test.py;tools",
        "--add-data", "tools\quadruped_motion_studio.py;tools",
        "--add-data", "tools\quadruped_studio_assets;tools\quadruped_studio_assets",
        "--add-data", "tools\adb;tools\adb",
        "--add-data", "tools\cskburn;tools\cskburn",
        "--add-data", "res\arcs-mini\boot.bin;res\arcs-mini",
        "test_tool\mass_production_tool.py"
    )
    # PyInstaller resolves data paths relative to the generated spec directory.
    for ($index = 0; $index -lt $pyInstallerArgs.Count; $index++) {
        if ($pyInstallerArgs[$index] -eq "--add-data") {
            $parts = $pyInstallerArgs[$index + 1].Split(';', 2)
            $pyInstallerArgs[$index + 1] = (Join-Path $repoRoot $parts[0]) + ';' + $parts[1]
        }
    }
    & $Python @pyInstallerArgs
    if ($LASTEXITCODE -ne 0) { throw "PyInstaller failed; existing release was not touched" }

    $exePath = Join-Path $staged "$DistName.exe"
    $selfTestReport = Join-Path $buildDir "package-self-test.json"
    $proc = Start-Process -FilePath $exePath -ArgumentList @("--self-test", ('"' + $selfTestReport + '"')) -WindowStyle Hidden -PassThru
    if (-not $proc.WaitForExit(60000)) {
        $proc.Kill()
        throw "Package self-test timed out; existing release was not touched"
    }
    if ($proc.ExitCode -ne 0 -or -not (Test-Path -LiteralPath $selfTestReport)) {
        throw "Package self-test failed; see $selfTestReport"
    }
    $result = Get-Content -Raw -LiteralPath $selfTestReport | ConvertFrom-Json
    if (-not $result.ok -or $result.production_mode -ne "split_kv_test" -or -not $result.kv_repair_ui) { throw "Package check failed: $($result.error)" }
    if ($StageOnly) {
        Write-Host "Verified staged release: $staged"
        Write-Host "Self-test evidence: $selfTestReport"
        return
    }

    # Preserve operator data as external files, never embed license workbooks.
    if (Test-Path -LiteralPath $distDir) {
        $runningRelease = Get-Process -ErrorAction SilentlyContinue | Where-Object {
            $_.Path -eq (Join-Path $distDir "$DistName.exe")
        }
        if ($runningRelease) { throw "Please close the existing mass tool before publishing. Staged release is preserved: $staged" }
        $oldData = Join-Path $distDir "data"
        if (Test-Path -LiteralPath $oldData) {
            Copy-Item -LiteralPath $oldData -Destination (Join-Path $staged "data") -Recurse
        }
        Get-ChildItem -LiteralPath $distDir -File -Filter "*.xlsx" | ForEach-Object {
            Copy-Item -LiteralPath $_.FullName -Destination (Join-Path $staged $_.Name)
        }
        Get-ChildItem -LiteralPath $distDir -File -Filter "*.bindings.sqlite3*" | ForEach-Object {
            Copy-Item -LiteralPath $_.FullName -Destination (Join-Path $staged $_.Name)
        }
        Move-Item -LiteralPath $distDir -Destination $backup
    }
    try {
        Move-Item -LiteralPath $staged -Destination $distDir
    }
    catch {
        if ((Test-Path -LiteralPath $backup) -and -not (Test-Path -LiteralPath $distDir)) {
            Move-Item -LiteralPath $backup -Destination $distDir
        }
        throw
    }
    Write-Host "Build and package self-test completed: $distDir"
    Write-Host "Recoverable previous release (if present): $backup"
    Write-Host "Self-test evidence: $selfTestReport"
}
finally { Pop-Location }

$ErrorActionPreference = 'Stop'
$toolsDir = Split-Path -Parent $MyInvocation.MyCommand.Definition
$version = '1.2.0'

$arm = $env:PROCESSOR_ARCHITECTURE -eq 'ARM64' -or $env:PROCESSOR_ARCHITEW6432 -eq 'ARM64'
$arch = if ($arm) { 'arm64' } else { 'x64' }
$sums = @{
  x64   = 'fa2e49d9c1b3319c1549d7fd87eb1e5462f59e1415acd6ee64dcd23a85af3936'
  arm64 = 'bf4714eae3ecb43176bac59ffbaaadb0bd0e2e1c637d0d1e355bc8a2914b2bd0'
}

Install-ChocolateyZipPackage -PackageName $env:ChocolateyPackageName `
  -UnzipLocation $toolsDir `
  -Url64bit "https://github.com/yacm-app/yacm/releases/download/v$version/yacm-$version-windows-$arch.zip" `
  -Checksum64 $sums[$arch] -ChecksumType64 'sha256'

# YACM is a window, not a console program: the shim starts it and returns.
$exe = Join-Path $toolsDir "yacm-$version-windows-$arch\YACM.exe"
New-Item "$exe.gui" -ItemType File -Force | Out-Null

$programs = [Environment]::GetFolderPath('CommonPrograms')
Install-ChocolateyShortcut -ShortcutFilePath (Join-Path $programs 'YACM.lnk') -TargetPath $exe

$ErrorActionPreference = 'Stop'

$Repo = 'yuantongkang/modao-d2c'
$InstallRoot = if ($env:MODAO_INSTALL_DIR) { $env:MODAO_INSTALL_DIR } else { Join-Path $HOME '.modao-d2c-cli' }
$BinDir = Join-Path $InstallRoot 'bin'
$Version = if ($env:MODAO_VERSION) { $env:MODAO_VERSION.TrimStart('v') } else { 'latest' }

if ($Version -eq 'latest') {
  $release = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repo/releases/latest" -Headers @{ 'User-Agent' = 'modao-d2c-installer' }
  $Version = ($release.tag_name).TrimStart('v')
}

$Tag = "v$Version"
$Target = 'win32-x64'
$Asset = "yuantongkang-modao-d2c-$Target-$Version.tgz"
$BaseUrl = "https://github.com/$Repo/releases/download/$Tag"

$TmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ("modao-d2c-install-" + [System.Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $TmpDir | Out-Null

try {
  $SumsPath = Join-Path $TmpDir 'SHA256SUMS'
  $TgzPath = Join-Path $TmpDir $Asset

  Write-Host "正在下载 modao-d2c $Tag ($Target)..."
  Invoke-WebRequest -Uri "$BaseUrl/SHA256SUMS" -OutFile $SumsPath
  Invoke-WebRequest -Uri "$BaseUrl/$Asset" -OutFile $TgzPath

  $Expected = $null
  foreach ($line in Get-Content $SumsPath) {
    $parts = $line.Trim() -split '\s+'
    if ($parts.Length -ge 2 -and ($parts[1] -eq $Asset -or $parts[1] -eq "*$Asset")) {
      $Expected = $parts[0].ToLowerInvariant()
      break
    }
  }
  if (-not $Expected) {
    throw "SHA256SUMS 中未找到 $Asset"
  }

  $Actual = (Get-FileHash -Path $TgzPath -Algorithm SHA256).Hash.ToLowerInvariant()
  if ($Actual -ne $Expected) {
    throw "SHA-256 校验失败（预期 $Expected，实际 $Actual）"
  }

  tar -xzf $TgzPath -C $TmpDir
  New-Item -ItemType Directory -Force -Path $BinDir | Out-Null
  Copy-Item -Force (Join-Path $TmpDir 'package\bin\modao-d2c.exe') (Join-Path $BinDir 'modao-d2c.exe')

  Write-Host "已安装 modao-d2c $Tag 到 $(Join-Path $BinDir 'modao-d2c.exe')"
  if ($env:PATH -notlike "*$BinDir*") {
    Write-Host "请将 $BinDir 加入用户 PATH。"
  }
} finally {
  Remove-Item -Recurse -Force $TmpDir -ErrorAction SilentlyContinue
}

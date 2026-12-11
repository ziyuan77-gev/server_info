<#
.SYNOPSIS
  ServerInfo 一键安装脚本 (Windows)
  2 合 1：服务端 Dashboard + 客户端 Agent，可单独或同时安装。

.DESCRIPTION
  示例:
    powershell -ExecutionPolicy Bypass -File install.ps1
    powershell -ExecutionPolicy Bypass -File install.ps1 -Mode both -ServerUrl http://1.2.3.4:8080
    powershell -ExecutionPolicy Bypass -File install.ps1 -Mode agent -ServerUrl http://1.2.3.4:8080 -Token id.secret
    powershell -ExecutionPolicy Bypass -File install.ps1 -Mode server -Port 8080
    powershell -ExecutionPolicy Bypass -File install.ps1 -Uninstall
#>
[CmdletBinding()]
param(
  [string]$Mode = '',
  [string]$ServerUrl = '',
  [string]$Token = '',
  [int]$Port = 8080,
  [string]$AdminToken = '',
  [string]$PublicUrl = '',
  [string]$InstallDir = "$env:ProgramFiles\ServerInfo",
  [string]$DataDir = "$env:ProgramData\ServerInfo",
  [string]$Source = '',
  [switch]$NoService,
  [switch]$Update,
  [switch]$Uninstall,
  [switch]$Purge,
  [switch]$Yes
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$Version = '1.1.0'

function Say  ([string]$m) { Write-Host "==> $m" -ForegroundColor Cyan }
function Ok   ([string]$m) { Write-Host " OK  $m" -ForegroundColor Green }
function Warn ([string]$m) { Write-Host " !!  $m" -ForegroundColor Yellow }
function Die  ([string]$m) { Write-Host "FAIL $m" -ForegroundColor Red; exit 1 }

function Test-Admin {
  $id = [Security.Principal.WindowsIdentity]::GetCurrent()
  $p = New-Object Security.Principal.WindowsPrincipal($id)
  return $p.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Ask([string]$prompt, [string]$default) {
  if ($Yes) { return $default }
  $suffix = ''
  if ($default) { $suffix = " [$default]" }
  $ans = Read-Host "$prompt$suffix"
  if ([string]::IsNullOrWhiteSpace($ans)) { return $default }
  return $ans.Trim()
}

function Ask-Secret([string]$prompt) {
  if ($Yes) { return '' }
  $sec = Read-Host $prompt -AsSecureString
  $bstr = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($sec)
  try { return [Runtime.InteropServices.Marshal]::PtrToStringAuto($bstr) }
  finally { [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($bstr) }
}

function Test-Token([string]$t) { return ($t -match '^[A-Za-z0-9_-]+\.[0-9a-f]{64}$') }
function Test-Url([string]$u) { return ($u -match '^https?://[^/\s]+') }

function Get-Arch {
  $a = $env:PROCESSOR_ARCHITECTURE
  if ($env:PROCESSOR_ARCHITEW6432) { $a = $env:PROCESSOR_ARCHITEW6432 }
  switch ($a.ToUpper()) {
    'AMD64' { return 'amd64' }
    'ARM64' { return 'arm64' }
    default { Die "不支持的 CPU 架构: $a（仅提供 amd64 / arm64 版本）" }
  }
}

function New-RandomHex([int]$bytes) {
  $buf = New-Object byte[] $bytes
  $rng = [System.Security.Cryptography.RandomNumberGenerator]::Create()
  $rng.GetBytes($buf)
  return (($buf | ForEach-Object { $_.ToString('x2') }) -join '')
}

function Ensure-Dir([string]$p) {
  if (-not (Test-Path $p)) { New-Item -ItemType Directory -Path $p -Force | Out-Null }
}

function Protect-File([string]$path) {
  if (-not $isAdmin) { return }
  & icacls $path /inheritance:r /grant:r "SYSTEM:(F)" "Administrators:(F)" 2>$null | Out-Null
}

$SourceUrl = ''
$SourceDir = ''
if ($Source) {
  if (Test-Url $Source) { $SourceUrl = $Source.TrimEnd('/') } else { $SourceDir = $Source }
}

function Fetch-Artifact([string]$name, [string]$dest) {
  $candidates = @()
  if ($SourceDir) { $candidates += $SourceDir }
  if ($PSScriptRoot) { $candidates += $PSScriptRoot; $candidates += (Join-Path $PSScriptRoot 'dist') }
  $cwd = (Get-Location).Path
  $candidates += $cwd
  $candidates += (Join-Path $cwd 'dist')
  foreach ($d in $candidates) {
    if ($d -and (Test-Path (Join-Path $d $name))) {
      Copy-Item (Join-Path $d $name) $dest -Force
      return $true
    }
  }
  foreach ($base in @($SourceUrl, $ServerUrl)) {
    if (-not $base) { continue }
    $url = "$($base.TrimEnd('/'))/download/$name"
    try {
      Invoke-WebRequest -Uri $url -OutFile $dest -UseBasicParsing -TimeoutSec 40
      return $true
    } catch { Warn "下载失败: $url" }
  }
  return $false
}

function Stop-ServerInfo {
  foreach ($task in @('ServerInfo Server', 'ServerInfo Agent')) {
    try { Stop-ScheduledTask -TaskName $task -ErrorAction SilentlyContinue } catch { }
    & schtasks /End /TN $task 2>$null | Out-Null
  }
  Get-Process -Name 'serverinfo-server', 'serverinfo-agent' -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
}

function Register-Task([string]$name, [string]$launcher) {
  if (Get-Command Register-ScheduledTask -ErrorAction SilentlyContinue) {
    $action = New-ScheduledTaskAction -Execute $launcher -WorkingDirectory $InstallDir
    $trigger = New-ScheduledTaskTrigger -AtStartup
    $settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
      -StartWhenAvailable -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) `
      -ExecutionTimeLimit ([TimeSpan]::Zero)
    $principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
    Register-ScheduledTask -TaskName $name -Action $action -Trigger $trigger -Settings $settings `
      -Principal $principal -Force | Out-Null
    Start-ScheduledTask -TaskName $name
  } else {
    & schtasks /Create /SC ONSTART /TN $name /TR "`"$launcher`"" /RU SYSTEM /RL HIGHEST /F | Out-Null
    & schtasks /Run /TN $name | Out-Null
  }
}

function Unregister-Task([string]$name) {
  try { Unregister-ScheduledTask -TaskName $name -Confirm:$false -ErrorAction SilentlyContinue } catch { }
  & schtasks /Delete /TN $name /F 2>$null | Out-Null
}

# ------------------------------------------------------------
# uninstall
# ------------------------------------------------------------
$isAdmin = Test-Admin

function Invoke-Uninstall {
  if (-not $isAdmin -and -not $NoService) { Die "请以管理员身份运行 PowerShell" }
  Say "卸载 ServerInfo"
  if ($isAdmin) {
    Stop-ServerInfo
    Unregister-Task 'ServerInfo Server'
    Unregister-Task 'ServerInfo Agent'
    Get-NetFirewallRule -DisplayName 'ServerInfo Dashboard*' -ErrorAction SilentlyContinue |
      Remove-NetFirewallRule -ErrorAction SilentlyContinue
  } else {
    Get-Process -Name 'serverinfo-server', 'serverinfo-agent' -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
    Warn '非管理员模式：跳过计划任务与防火墙清理'
  }
  Remove-Item -Recurse -Force $InstallDir -ErrorAction SilentlyContinue
  if ($Purge) {
    Remove-Item -Recurse -Force $DataDir -ErrorAction SilentlyContinue
    Ok "已删除数据目录 $DataDir"
  } elseif (Test-Path $DataDir) {
    Warn "保留数据目录 $DataDir（如需删除请加 -Purge）"
  }
  Ok "卸载完成"
}

if ($Uninstall) { Invoke-Uninstall; exit 0 }

function Get-BinVersion([string]$exe, [string]$kind) {
  if (-not (Test-Path $exe)) { return '' }
  try {
    if ($kind -eq 'server') { return ((& $exe version) | Out-String).Trim() }
    return ((& $exe -version) | Out-String).Trim()
  } catch { return '' }
}

function Invoke-Update {
  $binDir = Join-Path $InstallDir 'bin'
  $downloadDir = Join-Path $InstallDir 'downloads'
  Ensure-Dir $downloadDir
  $serverExe = Join-Path $binDir 'serverinfo-server.exe'
  $agentExe = Join-Path $binDir 'serverinfo-agent.exe'
  $haveServer = Test-Path $serverExe
  $haveAgent = Test-Path $agentExe
  $tasks = @(Get-ScheduledTask -TaskName 'ServerInfo *' -ErrorAction SilentlyContinue)
  if (-not $haveServer -and -not $haveAgent -and $tasks.Count -eq 0) {
    Die "在 $InstallDir 未检测到已安装的 ServerInfo"
  }
  if ($tasks.Count -gt 0 -and -not $isAdmin) {
    Die "更新当前计划任务安装需要管理员权限，请以管理员身份运行 PowerShell"
  }

  Say '更新 ServerInfo（保留配置与数据）'
  if ($isAdmin) {
    foreach ($t in $tasks) { Stop-ScheduledTask -TaskName $t.TaskName -ErrorAction SilentlyContinue }
  }
  Get-Process serverinfo-server, serverinfo-agent -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
  Start-Sleep -Seconds 1

  # download fallback: the dashboard this agent reports to, then its local server
  if (-not $ServerUrl -and (Test-Path (Join-Path $InstallDir 'run-agent.cmd'))) {
    $m = Select-String -Path (Join-Path $InstallDir 'run-agent.cmd') -Pattern 'SERVERINFO_SERVER=(.+)$' | Select-Object -First 1
    if ($m) { $ServerUrl = $m.Matches[0].Groups[1].Value.Trim() }
  }
  if (-not $ServerUrl -and (Test-Path (Join-Path $InstallDir 'run-server.cmd'))) {
    $m = Select-String -Path (Join-Path $InstallDir 'run-server.cmd') -Pattern 'SERVERINFO_LISTEN=:(\d+)' | Select-Object -First 1
    if ($m) { $ServerUrl = "http://127.0.0.1:$($m.Matches[0].Groups[1].Value)" }
  }

  $arch = Get-Arch
  $tmp = Join-Path ([IO.Path]::GetTempPath()) ("si-update-" + [guid]::NewGuid().ToString('N'))
  New-Item -ItemType Directory -Path $tmp -Force | Out-Null

  if ($haveServer) {
    $name = "serverinfo-server-windows-$arch.exe"
    $new = Join-Path $tmp $name
    if (-not (Fetch-Artifact $name $new)) { Die "无法获取 $name，请用 -Source 指定" }
    if (Test-Path $serverExe) { Copy-Item $serverExe "$serverExe.old" -Force }
    Copy-Item $new $serverExe -Force
    Ok (Get-BinVersion $serverExe 'server')
    Copy-Item $serverExe (Join-Path $downloadDir $name) -Force -ErrorAction SilentlyContinue
  }
  if ($haveAgent) {
    $name = "serverinfo-agent-windows-$arch.exe"
    $new = Join-Path $tmp $name
    if (-not (Fetch-Artifact $name $new)) { Die "无法获取 $name，请用 -Source 指定" }
    if (Test-Path $agentExe) { Copy-Item $agentExe "$agentExe.old" -Force }
    Copy-Item $new $agentExe -Force
    Ok (Get-BinVersion $agentExe 'agent')
    Copy-Item $agentExe (Join-Path $downloadDir $name) -Force -ErrorAction SilentlyContinue
  }

  foreach ($f in @('install.sh', 'install.ps1')) {
    foreach ($d in @($SourceDir, $PSScriptRoot, (Join-Path $PSScriptRoot 'dist'), (Get-Location).Path, (Join-Path (Get-Location).Path 'dist'))) {
      if ($d -and (Test-Path (Join-Path $d $f))) {
        Copy-Item (Join-Path $d $f) (Join-Path $downloadDir $f) -Force
        break
      }
    }
  }
  Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue

  Say '重启服务'
  if ($tasks.Count -gt 0 -and $isAdmin) {
    foreach ($t in $tasks) { Start-ScheduledTask -TaskName $t.TaskName }
  } else {
    foreach ($cmd in @('run-server.cmd', 'run-agent.cmd')) {
      $launcher = Join-Path $InstallDir $cmd
      if ((Test-Path $launcher) -and ($haveServer -or $cmd -eq 'run-agent.cmd')) {
        Start-Process -FilePath $launcher -WindowStyle Hidden
      }
    }
  }
  Start-Sleep -Seconds 1
  Ok '更新完成（配置与数据未改动）'
  exit 0
}

# ------------------------------------------------------------
# preflight
# ------------------------------------------------------------
if (-not $isAdmin -and -not $NoService) {
  Die "请以管理员身份运行 PowerShell（右键 -> 以管理员身份运行），或加 -NoService 做免服务安装"
}
if (-not $isAdmin -and $NoService) {
  Warn '非管理员模式：仅安装文件与配置，不注册计划任务与防火墙规则'
}

$arch = Get-Arch

if (-not $Mode -and -not $Update) {
  Write-Host ''
  Write-Host '  ServerInfo 管理' -ForegroundColor White
  Write-Host '    1) 同时安装：服务端 Dashboard + 客户端 Agent  (默认)'
  Write-Host '    2) 仅安装客户端 Agent        (把本机数据上报到已有服务端)'
  Write-Host '    3) 仅安装服务端 Dashboard    (对外提供网页，可接收多台 Agent)'
  Write-Host '    4) 更新已安装的组件          (保留配置与数据)'
  Write-Host '    5) 卸载'
  Write-Host ''
  $choice = Ask '请选择' '1'
  switch ($choice) {
    '1' { $Mode = 'both' }
    '2' { $Mode = 'agent' }
    '3' { $Mode = 'server' }
    '4' { $Update = $true }
    '5' { Invoke-Uninstall; exit 0 }
    default { Die "无效选择: $choice" }
  }
}

if ($Update) {
  if (-not $isAdmin -and -not $NoService) { Die "更新系统服务需要管理员权限，或加 -NoService" }
  Invoke-Update
  exit 0
}

$Mode = $Mode.ToLower()
if (@('both', 'agent', 'server') -notcontains $Mode) { Die "-Mode 只能是 both / agent / server" }
Say "安装类型: $Mode  ·  平台: windows/$arch"

if ($Mode -ne 'agent') {
  $p = Ask '服务端监听端口' "$Port"
  $Port = [int]$p
  if ($Port -lt 1 -or $Port -gt 65535) { Die "端口无效: $p" }
  if (-not $AdminToken) { $AdminToken = Ask '管理员令牌（回车自动生成）' '' }
}

if ($Mode -eq 'both' -and -not $ServerUrl) {
  $ServerUrl = Ask '本机对外地址（Agent 上报用，可稍后修改）' "http://127.0.0.1:$Port"
}

if ($Mode -ne 'server') {
  while (-not $ServerUrl) {
    $ServerUrl = Ask "服务端地址（例如 http://1.2.3.4:$Port）" ''
    if (-not $ServerUrl) { Warn '客户端必须填写服务端地址' }
  }
  $ServerUrl = $ServerUrl.TrimEnd('/')
  if (-not (Test-Url $ServerUrl)) { Die "服务端地址无效: $ServerUrl" }
  if ($Mode -eq 'agent' -and -not $Token) {
    $Token = Ask-Secret 'Agent 密钥 id.secret（在服务端管理页面生成）'
  }
  if ($Mode -eq 'agent' -and -not (Test-Token $Token)) {
    Die '密钥格式不正确，应为 id.secret（secret 为 64 位十六进制）'
  }
}

if ($PublicUrl) { $PublicUrl = $PublicUrl.TrimEnd('/') }

# ------------------------------------------------------------
# install files
# ------------------------------------------------------------
$BinDir = Join-Path $InstallDir 'bin'
$DownloadDir = Join-Path $InstallDir 'downloads'
$ConfigDir = Join-Path $DataDir 'config'
Say '创建目录'
foreach ($d in @($BinDir, $DownloadDir, $ConfigDir, $DataDir)) { Ensure-Dir $d }

$ServerExe = Join-Path $BinDir 'serverinfo-server.exe'
$AgentExe = Join-Path $BinDir 'serverinfo-agent.exe'
$ServerBinName = "serverinfo-server-windows-$arch.exe"
$AgentBinName = "serverinfo-agent-windows-$arch.exe"

if ($Mode -ne 'agent') {
  Say '安装服务端二进制'
  if (-not (Fetch-Artifact $ServerBinName $ServerExe)) {
    if (-not (Test-Path $ServerExe)) { Die "找不到 $ServerBinName，请在 dist 目录内运行，或用 -Source 指定" }
    Warn '未找到发行包，沿用已安装的二进制'
  }
  Copy-Item $ServerExe (Join-Path $DownloadDir $ServerBinName) -Force -ErrorAction SilentlyContinue
}

if ($Mode -ne 'server') {
  Say '安装客户端二进制'
  if (-not (Fetch-Artifact $AgentBinName $AgentExe)) {
    if (-not (Test-Path $AgentExe)) { Die "找不到 $AgentBinName，请在 dist 目录内运行，或用 -Source 指定" }
    Warn '未找到发行包，沿用已安装的二进制'
  }
  Copy-Item $AgentExe (Join-Path $DownloadDir $AgentBinName) -Force -ErrorAction SilentlyContinue
}

foreach ($f in @('install.sh', 'install.ps1')) {
  foreach ($d in @($SourceDir, $PSScriptRoot, (Join-Path $PSScriptRoot 'dist'), (Get-Location).Path, (Join-Path (Get-Location).Path 'dist'))) {
    if ($d -and (Test-Path (Join-Path $d $f))) {
      Copy-Item (Join-Path $d $f) (Join-Path $DownloadDir $f) -Force
      break
    }
  }
}

# ------------------------------------------------------------
# server config + key bootstrap
# ------------------------------------------------------------
if ($Mode -ne 'agent') {
  if (-not $AdminToken) {
    $AdminToken = New-RandomHex 32
    Say "已生成管理员令牌: $AdminToken"
  }
  $serverLauncher = Join-Path $InstallDir 'run-server.cmd'
  $lines = @(
    '@echo off',
    "set `"SERVERINFO_LISTEN=:$Port`"",
    "set `"SERVERINFO_DATA=$DataDir`"",
    "set `"SERVERINFO_DIST=$DownloadDir`"",
    "set `"SERVERINFO_ADMIN_TOKEN=$AdminToken`"",
    'set "SERVERINFO_INTERVAL=15"'
  )
  if ($PublicUrl) { $lines += "set `"SERVERINFO_PUBLIC_URL=$PublicUrl`"" }
  $lines += "`"$ServerExe`" run"
  Set-Content -Path $serverLauncher -Value $lines -Encoding Default
  Protect-File $serverLauncher

  if (-not $Token) {
    Say '为 Agent 生成专用密钥'
    $snippetUrl = $PublicUrl
    if (-not $snippetUrl) { $snippetUrl = $ServerUrl }
    if (-not $snippetUrl) { $snippetUrl = "http://127.0.0.1:$Port" }
    $out = & $ServerExe token create -data $DataDir -name $env:COMPUTERNAME -url $snippetUrl -plain 2>$null
    $candidate = (($out | Out-String).Trim())
    if (Test-Token $candidate) { $Token = $candidate }
    if (-not $Token) { Warn '自动生成密钥失败，请稍后在管理页面手动生成' }
  }
}

# a caller supplied key must already exist on this server
if ($Mode -eq 'both' -and $Token) {
  $keyId = ($Token -split '\.')[0]
  $keys = & $ServerExe token list -data $DataDir 2>$null | Out-String
  if ($keys -notmatch "(?m)^\s*$([regex]::Escape($keyId))\s") {
    Warn "密钥 $keyId 不在本机服务端，Agent 上报会被拒绝；请先在管理页生成密钥"
  }
}

# ------------------------------------------------------------
# agent config
# ------------------------------------------------------------
if ($Mode -ne 'server') {
  if (-not $Token) {
    $Token = Ask-Secret 'Agent 密钥 id.secret'
    if (-not (Test-Token $Token)) { Die '密钥格式不正确' }
  }
  $agentLauncher = Join-Path $InstallDir 'run-agent.cmd'
  $lines = @(
    '@echo off',
    "set `"SERVERINFO_SERVER=$ServerUrl`"",
    "set `"SERVERINFO_TOKEN=$Token`"",
    'set "SERVERINFO_INTERVAL=15"',
    "`"$AgentExe`""
  )
  Set-Content -Path $agentLauncher -Value $lines -Encoding Default
  Protect-File $agentLauncher
}

# ------------------------------------------------------------
# scheduled tasks + firewall
# ------------------------------------------------------------
if (-not $NoService) {
  if ($Mode -ne 'agent') {
    Register-Task 'ServerInfo Server' (Join-Path $InstallDir 'run-server.cmd')
    Ok '服务端计划任务已注册（开机自启，SYSTEM）'
  }
  if ($Mode -ne 'server') {
    Register-Task 'ServerInfo Agent' (Join-Path $InstallDir 'run-agent.cmd')
    Ok '客户端计划任务已注册（开机自启，SYSTEM）'
  }
  if ($Mode -ne 'agent') {
    $ruleName = "ServerInfo Dashboard (TCP $Port)"
    if (-not (Get-NetFirewallRule -DisplayName $ruleName -ErrorAction SilentlyContinue)) {
      New-NetFirewallRule -DisplayName $ruleName -Direction Inbound -Action Allow `
        -Protocol TCP -LocalPort $Port -Profile Any | Out-Null
      Ok "防火墙已放行 TCP $Port"
    }
  }
} else {
  Warn '已跳过服务注册（-NoService），可手动运行 run-server.cmd / run-agent.cmd'
}

# ------------------------------------------------------------
# health check
# ------------------------------------------------------------
if ($Mode -ne 'agent' -and -not $NoService) {
  $url = "http://127.0.0.1:$Port/healthz"
  $healthy = $false
  for ($i = 0; $i -lt 20; $i++) {
    Start-Sleep -Milliseconds 800
    try {
      $r = Invoke-WebRequest -Uri $url -UseBasicParsing -TimeoutSec 3
      if ($r.StatusCode -eq 200) { $healthy = $true; break }
    } catch { }
  }
  if ($healthy) { Ok "Dashboard 已响应: http://127.0.0.1:$Port" }
  else { Warn '服务暂未响应，请查看任务状态或 run-server.cmd 手动启动' }
}

# ------------------------------------------------------------
# summary
# ------------------------------------------------------------
$ip = (Get-NetIPAddress -AddressFamily IPv4 -ErrorAction SilentlyContinue |
  Where-Object { $_.IPAddress -notlike '127.*' -and $_.IPAddress -notlike '169.254.*' } |
  Select-Object -First 1).IPAddress
if (-not $ip) { $ip = '<服务器IP>' }

Write-Host ''
Write-Host 'ServerInfo 安装完成' -ForegroundColor Green -NoNewline
Write-Host "  ($Mode)"
Write-Host "  安装目录 : $InstallDir"
Write-Host "  数据目录 : $DataDir"
if ($Mode -ne 'agent') {
  Write-Host "  网页地址 : http://${ip}:$Port" -ForegroundColor Cyan
  Write-Host "  管理令牌 : $AdminToken" -ForegroundColor White
  if ($PublicUrl) { Write-Host "  对外地址 : $PublicUrl" }
}
if ($Mode -ne 'server') {
  Write-Host "  上报地址 : $ServerUrl"
  Write-Host "  Agent 密钥: $Token" -ForegroundColor White
}
if ($Mode -eq 'server' -and $Token) {
  Write-Host ''
  Write-Host '  为其他机器准备的客户端密钥:' -NoNewline
  Write-Host " $Token" -ForegroundColor White
  Write-Host "  PowerShell: .\install.ps1 -Mode agent -ServerUrl http://${ip}:$Port -Token '$Token'"
}
Write-Host ''
Write-Host '  常用命令:'
Write-Host '    Get-ScheduledTask -TaskName "ServerInfo *" | Get-ScheduledTaskInfo'
Write-Host '    Stop-ScheduledTask -TaskName "ServerInfo Server"    # 停止服务端'
Write-Host '    Start-ScheduledTask -TaskName "ServerInfo Agent"    # 启动客户端'
Write-Host '  卸载:'
Write-Host '    powershell -ExecutionPolicy Bypass -File install.ps1 -Uninstall'
Write-Host ''

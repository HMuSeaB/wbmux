#Requires -Version 5.1
# restart-workbuddy-cdp.ps1
# Restart WorkBuddy with a local CDP debugging port, then verify the port is live.
# - Only touches the selected instance (CN by default); the other instance stays running.
# - Does NOT modify any WorkBuddy installation file. The debug flag is a standard
#   Chromium command-line switch, effective for this launch only.
# Usage:
#   powershell -NoProfile -ExecutionPolicy Bypass -File restart-workbuddy-cdp.ps1
#   ... -Intl          # restart the international instance instead (port 9223)
#   ... -Port 9333     # custom CDP port
param(
    [switch]$Intl,
    [int]$Port = 0,
    [string]$Exe = ''
)
$ErrorActionPreference = 'Stop'

# 客户端主程序：先看 -Exe，再按常见安装位置探测。
# 不要在这里写死某个人的安装路径——脚本跟着仓库分发，别人的机器不长这样。
#
# 5.13+ 的 Windows 安装改成 launcher 布局：根目录 WorkBuddy.exe 只是启动器，
# 真正的主程序在 versions\<版本>\WorkBuddy-app.exe，调试端口必须直接给主程序
# 才能生效（启动器会吞掉/改写 --remote-debugging-port）。
function Resolve-VersionedExe([string]$root) {
    $vdir = Join-Path $root 'versions'
    if (-not (Test-Path $vdir)) { return '' }
    # 优先 activation.record 里 healthy 的 active 版本：versions\ 下可能滞留已下载
    # 但未启用的更高版本（如 5.14.1），按"版本号最大"会选错。
    $record = Join-Path $root 'activation.record'
    if (Test-Path -LiteralPath $record) {
        try {
            $lines = Get-Content -LiteralPath $record -ErrorAction Stop
            if ($lines.Count -ge 4 -and $lines[0] -eq 'WB-ACTIVATION-1' -and $lines[2] -eq 'healthy') {
                $active = $lines[3].Trim()
                if ($active -and $active -notmatch '[\\/]' -and $active -notmatch '^\.') {
                    $cand = Join-Path (Join-Path $vdir $active) 'WorkBuddy-app.exe'
                    if (Test-Path -LiteralPath $cand) { return $cand }
                }
            }
        } catch {}
    }
    $latest = Get-ChildItem $vdir -Directory -ErrorAction SilentlyContinue |
        Where-Object { $_.Name -match '^\d+(\.\d+)+' } |
        Sort-Object { [version]($_.Name -replace '[^\d.].*$', '') } -Descending |
        Select-Object -First 1
    if ($latest) {
        $cand = Join-Path $latest.FullName 'WorkBuddy-app.exe'
        if (Test-Path $cand) { return $cand }
    }
    return ''
}

if ($Exe) {
    # 传进来的是根目录启动器时，自动换成 versions\ 里最新的主程序
    if ((Split-Path $Exe -Leaf) -ieq 'WorkBuddy.exe') {
        $v = Resolve-VersionedExe (Split-Path $Exe -Parent)
        if ($v) { $Exe = $v }
    }
} else {
    $roots = @(
        (Join-Path $env:LOCALAPPDATA 'Programs\WorkBuddy'),
        (Join-Path $env:LOCALAPPDATA 'Programs\WorkBuddyAI'),
        (Join-Path $env:ProgramFiles 'WorkBuddy'),
        (Join-Path ${env:ProgramFiles(x86)} 'WorkBuddy'),
        'D:\Tools\WorkBuddy'
    )
    foreach ($root in $roots) {
        if (-not $root -or -not (Test-Path $root)) { continue }
        $v = Resolve-VersionedExe $root
        if ($v) { $Exe = $v; break }
        $old = Join-Path $root 'WorkBuddy.exe'
        if (Test-Path $old) { $Exe = $old; break }
    }
}
if (-not $Exe -or -not (Test-Path $Exe)) {
    throw "找不到 WorkBuddy 主程序（WorkBuddy-app.exe / WorkBuddy.exe），请用 -Exe <路径> 指定"
}
$appName = Split-Path $Exe -Leaf
# 关进程时要连启动器与主程序一起收：5.14 起两者名字不同。
$procNames = @('WorkBuddy.exe')
if ($appName -ine 'WorkBuddy.exe') { $procNames += $appName }

if ($Intl) {
    $userData = Join-Path $env:USERPROFILE '.workbuddy-ai'
    if ($Port -eq 0) { $Port = 9223 }
    $label = 'WorkBuddy AI (International)'
} else {
    $userData = Join-Path $env:USERPROFILE '.workbuddy\app'
    if ($Port -eq 0) { $Port = 9222 }
    $label = 'WorkBuddy (CN)'
}

$logPath = Join-Path $PSScriptRoot 'restart-workbuddy-cdp.log'
Start-Transcript -Path $logPath -Append | Out-Null

try {
    Write-Host "==> Target   : $label"
    Write-Host "    userData : $userData"
    Write-Host "    CDP port : $Port"
    Write-Host ""
    Write-Host "NOTE: the current chat in this client will be interrupted; history is preserved."

    Write-Host "==> Exe       : $Exe"
    $all = @()
    foreach ($n in $procNames) { $all += Get-CimInstance Win32_Process -Filter "Name='$n'" -ErrorAction SilentlyContinue }
    # 5.14 的主程序命令行可能写 --user-data-dir=<数据目录>（不带 \app），
    # 子进程写 .workbuddy\app / .workbuddy-ai —— 按档位的数据目录前缀匹配，
    # 不能拿 ".workbuddy" 直接 Contains（会把 .workbuddy-ai 也吸进来）。
    $mine = @($all | Where-Object {
        $c = $_.CommandLine
        if ($c -and $c.Contains($userData)) { return $true }
        # 同一份主程序路径的进程必属于这次安装（5.14 主程序命令行偶尔带的是
        # 对侧数据目录参数，仅靠数据目录前缀会漏掉它）
        if ($_.ExecutablePath -and ($_.ExecutablePath -ieq $Exe)) { return $true }
        if (-not $c) { return $false }
        if ($Intl) { return ($c -match '\\\.workbuddy-ai(\\|"|\s|$)') }
        return (($c -match '\\\.workbuddy(\\|"|\s|$)') -and ($c -notmatch '\\\.workbuddy-ai'))
    })
    $main = @($mine | Where-Object { $_.CommandLine -notmatch '--type=' -and $_.CommandLine -notmatch 'daemon-app-server-entry' })

    if ($main.Count -gt 0) {
        Write-Host "==> Closing running instance (PID: $($main.ProcessId -join ', ')) ..."
        foreach ($m in $main) {
            try { [void](Get-Process -Id $m.ProcessId -ErrorAction Stop).CloseMainWindow() } catch {}
        }
        $deadline = (Get-Date).AddSeconds(10)
        while ((Get-Date) -lt $deadline) {
            $alive = Get-Process -Id $main.ProcessId -ErrorAction SilentlyContinue
            if (-not $alive) { break }
            Start-Sleep -Milliseconds 500
        }
        $alive = Get-Process -Id $main.ProcessId -ErrorAction SilentlyContinue
        if ($alive) {
            Write-Host "==> Still running (possibly minimized to tray), forcing stop ..."
            $alive | Stop-Process -Force
        }
        Start-Sleep -Seconds 1
        $left = @()
        foreach ($n in $procNames) {
            $left += Get-CimInstance Win32_Process -Filter "Name='$n'" -ErrorAction SilentlyContinue |
                Where-Object { $_.ExecutablePath -and ($_.ExecutablePath -ieq $Exe) -or ($_.CommandLine -and ($_.CommandLine.Contains($userData) -or ($_.CommandLine -match '\\\.workbuddy(\\|"|\s|$)' -and (-not $Intl)))) }
        }
        if ($left.Count -gt 0) {
            Write-Host "==> Cleaning $($left.Count) leftover child process(es) ..."
            foreach ($p in $left) { Stop-Process -Id $p.ProcessId -Force -ErrorAction SilentlyContinue }
        }
    } else {
        Write-Host "==> No running instance found, starting directly."
    }

    # 注意：5.14+ 会在启动时剥掉 --remote-debugging-port，而改 app.asar 会让
    # Electron 的 asar 完整性校验失败（哈希嵌在 WorkBuddy-app.exe 里）。
    # 因此这里不再自动解锁；解锁方案（双补丁，需同改 exe）见 docs §8.4。

    Write-Host "==> Launching with --remote-debugging-port=$Port ..."
    # 5.13 认这个环境变量：会主动 appendSwitch(remote-debugging-port + remote-allow-origins)；
    # 5.14 加了门控（只有 dev 构建生效）并会剥掉命令行开关 —— 所以 5.13 能直接用来注入。
    $prevDbgEnv = $env:WORKBUDDY_REMOTE_DEBUGGING_PORT
    $env:WORKBUDDY_REMOTE_DEBUGGING_PORT = "$Port"
    try {
        Start-Process -FilePath $Exe -ArgumentList "--user-data-dir=`"$userData`"", "--remote-debugging-port=$Port"
    } finally {
        if ($null -eq $prevDbgEnv) { Remove-Item Env:WORKBUDDY_REMOTE_DEBUGGING_PORT -ErrorAction SilentlyContinue }
        else { $env:WORKBUDDY_REMOTE_DEBUGGING_PORT = $prevDbgEnv }
    }

    Write-Host "==> Waiting for CDP to come up ..."
    $ready = $false
    $deadline = (Get-Date).AddSeconds(30)
    while ((Get-Date) -lt $deadline) {
        try {
            $v = Invoke-RestMethod -Uri "http://127.0.0.1:$Port/json/version" -TimeoutSec 2
            $ready = $true
            break
        } catch {
            Start-Sleep -Milliseconds 800
        }
    }

    if ($ready) {
        Write-Host ""
        Write-Host "[OK] CDP is live on http://127.0.0.1:$Port  ($($v.Browser))"
        try {
            $targets = Invoke-RestMethod -Uri "http://127.0.0.1:$Port/json/list" -TimeoutSec 3
            foreach ($t in ($targets | Where-Object { $_.type -eq 'page' })) {
                Write-Host "     page: $($t.title)"
            }
        } catch {}
        # 顺手注入一次（常驻的 wbmux 图形界面也会在 3 秒内自动补上）
        $wbmux = Join-Path (Split-Path (Split-Path $PSScriptRoot -Parent) -Parent) 'wbmux.exe'
        if (Test-Path $wbmux) {
            try {
                & $wbmux inject --cdp $Port
            } catch { Write-Host "     (inject 失败，可稍后在面板重试: $($_.Exception.Message))" }
        }
        Write-Host ""
        Write-Host "Next: 回到客户端看顶栏面板（刷新一次页面即可）；没出现就再跑一次本脚本。"
    } else {
        Write-Warning "CDP not reachable within 30s. The client may ignore/block the flag. See log: $logPath"
    }
} finally {
    Stop-Transcript | Out-Null
}

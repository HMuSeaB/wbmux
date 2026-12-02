# wb-cleanup.ps1 — 清理 WorkBuddy 的备份/日志/追踪缓存与空会话。
#
# 解决什么：
#   客户端会把 agent 改过的每个文件复制一份到
#   ~/.workbuddy/workspace/sessions/<id>/modify_backup/。它不看文件类型，
#   构建产物（.pdb、.exe）和日志切片照样抄一份——2026-12-01 实测单个
#   SlateTerm 会话吃到 2.1GB / 26871 个文件，整个 ~/.workbuddy 6.4GB。
#   界面上没有按时间清理的入口，"工作区"下拉里还堆着上百个 0MB 的
#   空会话（每次点开就建一个），列表越来越长。
#
# 为什么用 .NET 而不是 Remove-Item：
#   这台机器上 Remove-Item 约 30ms/文件（Defender 实时扫描每个删除），
#   一万个文件要五分钟起步，看着像卡死。[IO.File]::Delete 配
#   EnumerateFiles（加 \\?\ 前缀绕开 260 字符限制）快 3–4 倍，
#   2.8 万文件的全量扫描 7 秒。
#
# 默认**只统计不删**，加 -Apply 才动手：
#
#   .\wb-cleanup.ps1                          # 报告：可删多少、会话分布
#   .\wb-cleanup.ps1 -Apply                   # 删 14 天前备份 + 7 天前日志/追踪
#   .\wb-cleanup.ps1 -Apply -Days 7           # 备份阈值也收到 7 天
#   .\wb-cleanup.ps1 -Apply -Sessions         # 连 7 天前的空会话一起清（列表变短）
#   .\wb-cleanup.ps1 -Apply -Sessions -EmptySessionMB 1
#   .\wb-cleanup.ps1 -List                    # 只按体积列出会话，不删任何东西
#   .\wb-cleanup.ps1 -Apply -ExcludeBuildOutputs   # 让备份别再抄构建产物（治本）
#   .\wb-cleanup.ps1 -Apply -PruneBuildArtifacts   # 删掉已经抄进去的构建产物副本
#
# 最后一类是治本：`excluded_backup_roots.json` 的默认清单里有 node_modules、
# .git、各种 cache，但**没有** target/、obj/、*.pdb——SlateTerm 一次构建就
# 把几十个 35MB 的 pdb 抄进 modify_backup，删旧的治不了新增的。
param(
    [int]$Days = 14,
    [switch]$Apply,
    [switch]$Sessions,
    [switch]$List,
    [double]$EmptySessionMB = 0.2,
    [int]$EmptySessionDays = 7,
    [switch]$IncludeClipboard,
    [switch]$ExcludeBuildOutputs,
    [switch]$PruneBuildArtifacts,
    [string]$Root = (Join-Path $env:USERPROFILE '.workbuddy')
)

$ErrorActionPreference = 'Stop'
$cut = (Get-Date).AddDays(-$Days)
$sw = [Diagnostics.Stopwatch]::StartNew()

# LongPath 给路径加 \\?\ 前缀：会话名里有 GUID，深度容易顶到 260 字符。
# 必须幂等——EnumerateDirectories 返回的已经是带前缀的路径，再套一层会变成
# "\\?\\\?\..."，枚举直接抛异常，统计恒为 0（第一版就栽在这）。
function LongPath([string]$p) {
    if ($p.StartsWith('\\?\')) { return $p }
    return "\\?\$p"
}

function Get-DirSize([string]$path) {
    $bytes = 0; $files = 0
    if (-not (Test-Path -LiteralPath $path)) { return @{ Bytes = 0; Files = 0 } }
    try {
        foreach ($p in [IO.Directory]::EnumerateFiles((LongPath $path), '*', [IO.SearchOption]::AllDirectories)) {
            try { $bytes += ([IO.FileInfo]::new($p)).Length; $files++ } catch { }
        }
    } catch { }
    return @{ Bytes = $bytes; Files = $files }
}

# Remove-Old 删除 path 下早于 cutoff 的文件；-PathLike 按完整路径过滤
# （modify_backup 是路径段、不是文件名，用 EnumerateFiles 的名字过滤会一个都匹配不到）。
function Remove-Old([string]$path, [datetime]$cutoff, [string]$PathLike = '', [switch]$DryRun) {
    $res = @{ Files = 0; Bytes = 0 }
    if (-not (Test-Path -LiteralPath $path)) { return $res }
    foreach ($p in [IO.Directory]::EnumerateFiles((LongPath $path), '*', [IO.SearchOption]::AllDirectories)) {
        if ($PathLike -and $p -notlike $PathLike) { continue }
        try {
            $fi = [IO.FileInfo]::new($p)
            if ($fi.LastWriteTime -ge $cutoff) { continue }
            $sz = $fi.Length
            if (-not $DryRun) { [IO.File]::Delete($p) }
            $res.Files++; $res.Bytes += $sz
        } catch { }
    }
    return $res
}

$verb = '可删'
if ($Apply) { $verb = '删除' }
$sessionsRoot = Join-Path $Root 'workspace\sessions'

# ---------- 1. 按体积列出会话（-List 或报告模式都会用到） ----------
$sessionRows = @()
if (Test-Path -LiteralPath $sessionsRoot) {
    foreach ($d in [IO.Directory]::EnumerateDirectories((LongPath $sessionsRoot))) {
        $sz = Get-DirSize $d
        $sessionRows += [PSCustomObject]@{
            MB   = [math]::Round($sz.Bytes / 1MB, 2)
            Files = $sz.Files
            Name = [IO.Path]::GetFileName($d)
            Last = [IO.Directory]::GetLastWriteTime($d)
        }
    }
}

if ($List) {
    '会话总数 {0}，合计 {1:N0} MB' -f $sessionRows.Count, (($sessionRows | Measure-Object MB -Sum).Sum)
    ''
    '{0,8} {1,7}  {2,-10} {3}' -f 'MB', '文件', '最后活动', '会话'
    $sessionRows | Sort-Object MB -Descending | Select-Object -First 15 | ForEach-Object {
        '{0,8:N1} {1,7}  {2,-10} {3}' -f $_.MB, $_.Files, $_.Last.ToString('MM-dd HH:mm'), $_.Name
    }
    return
}

# ---------- 2. 备份 / 日志 / 追踪 ----------
$total = 0
$r = Remove-Old $sessionsRoot $cut '*\modify_backup\*' -DryRun:(-not $Apply)
$total += $r.Bytes
'{0} modify_backup（{1} 天前）：{2} 文件 {3:N0} MB' -f $verb, $Days, $r.Files, ($r.Bytes / 1MB)

foreach ($name in 'logs', 'traces') {
    $r = Remove-Old (Join-Path $Root $name) $cut -DryRun:(-not $Apply)
    $total += $r.Bytes
    '{0} {1}（{2} 天前）：{3} 文件 {4:N0} MB' -f $verb, $name, $Days, $r.Files, ($r.Bytes / 1MB)
}

if ($IncludeClipboard) {
    $r = Remove-Old (Join-Path $Root 'clipboard-images') $cut -DryRun:(-not $Apply)
    $total += $r.Bytes
    '{0} clipboard-images（{1} 天前）：{2} 文件 {3:N0} MB' -f $verb, $Days, $r.Files, ($r.Bytes / 1MB)
}

# ---------- 3. 空会话（工作区下拉里那一串时间戳/短 id） ----------
# 判定很保守：整个目录小于 EmptySessionMB、且 EmptySessionDays 天没动过。
# 这类基本是"点开又关掉"留下的壳，删它不会丢对话内容；但仍会少一条历史。
$empty = @($sessionRows | Where-Object {
        $_.MB -lt $EmptySessionMB -and $_.Last -lt (Get-Date).AddDays(-$EmptySessionDays)
    })

if ($Sessions) {
    $emb = 0
    foreach ($e in $empty) { $emb += $e.MB }
    '{0} 空会话（<{1} MB 且 {2} 天前）：{3} 个 {4:N1} MB' -f $verb, $EmptySessionMB, $EmptySessionDays, $empty.Count, $emb
    if ($Apply -and $empty.Count -gt 0) {
        $gone = 0
        foreach ($e in $empty) {
            try {
                [IO.Directory]::Delete((LongPath (Join-Path $sessionsRoot $e.Name)), $true)
                $gone++
            } catch { }
        }
        '  实际删除 {0} 个会话目录' -f $gone
    }
    elseif (-not $Apply -and $empty.Count -gt 0) {
        '  前 5 个：' + (($empty | Select-Object -First 5 | ForEach-Object { $_.Name.Substring(0, [Math]::Min(8, $_.Name.Length)) }) -join ', ')
    }
}

# ---------- 4. 让备份别再抄构建产物（治本） ----------
# 只改最近 30 天动过的会话：老会话不会再跑构建，改它们只是制造无意义的写。
if ($ExcludeBuildOutputs) {
    $patterns = @(
        '**/target/**', '**/dist/**', '**/build/**', '**/out/**',
        '**/obj/**', '**/bin/Debug/**', '**/bin/Release/**',
        '**/*.pdb', '**/*.ilk', '**/*.exp', '**/*.lib',
        '**/*.dSYM/**', '**/*.o', '**/*.a'
    )
    # 客户端自己的数据目录也要排除：默认清单里有 debug/statsig/plugins/binaries，
    # 却漏了 projects（对话正文）与 workspace（备份自己），等于在备份自己的备份。
    foreach ($sub in 'projects', 'workspace', 'logs', 'traces', 'blobs',
                     'file-history', 'changes-detail', 'file-tree-manifests') {
        $patterns += Join-Path $Root $sub
    }
    $touched = 0
    foreach ($d in [IO.Directory]::EnumerateDirectories((LongPath $sessionsRoot))) {
        try {
            if ([IO.Directory]::GetLastWriteTime($d) -lt (Get-Date).AddDays(-30)) { continue }
            $f = Join-Path $d 'excluded_backup_roots.json'
            if (-not (Test-Path -LiteralPath $f)) { continue }
            $json = Get-Content -LiteralPath $f -Raw -Encoding UTF8 | ConvertFrom-Json
            $roots = @($json.excludedBackupRoots)
            $added = 0
            foreach ($p in $patterns) {
                if ($roots -notcontains $p) { $roots += $p; $added++ }
            }
            if ($added -eq 0) { continue }
            if ($Apply) {
                $json.excludedBackupRoots = $roots
                ($json | ConvertTo-Json -Depth 6 -Compress) | Set-Content -LiteralPath $f -Encoding UTF8 -NoNewline
            }
            $touched++
        } catch { }
    }
    '{0} 构建产物排除规则（{1} 条）：{2} 个活跃会话' -f $verb, $patterns.Count, $touched
}

# ---------- 5. 删掉已经抄进备份的构建产物副本 ----------
# 这些备份是"改文件前的原样"，而 .pdb/.obj 这类本来就能重新构建出来，
# 留着没有任何恢复价值，却按体积算最贵（单个 35MB）。只认编译产物，
# 不碰 .go/.md 等源文件。
if ($PruneBuildArtifacts) {
    $artifactExt = @('.pdb', '.ilk', '.exp', '.obj', '.lib', '.o', '.a', '.dylib')
    $artifactPath = @('\target\', '\obj\', '\bin\Release\', '\bin\Debug\', '.dSYM\')
    $res = @{ Files = 0; Bytes = 0 }
    if (Test-Path -LiteralPath $sessionsRoot) {
        foreach ($p in [IO.Directory]::EnumerateFiles((LongPath $sessionsRoot), '*', [IO.SearchOption]::AllDirectories)) {
            if ($p -notlike '*\modify_backup\*') { continue }
            $name = [IO.Path]::GetFileName($p).ToLowerInvariant()
            $isArtifact = $false
            foreach ($e in $artifactExt) { if ($name.EndsWith($e)) { $isArtifact = $true; break } }
            if (-not $isArtifact) {
                foreach ($seg in $artifactPath) { if ($p -like "*$seg*") { $isArtifact = $true; break } }
            }
            if (-not $isArtifact) { continue }
            try {
                $sz = ([IO.FileInfo]::new($p)).Length
                if (-not $Apply) { $res.Files++; $res.Bytes += $sz; continue }
                [IO.File]::Delete($p)
                $res.Files++; $res.Bytes += $sz
            } catch { }
        }
    }
    $total += $res.Bytes
    '{0} 备份里的构建产物副本：{1} 文件 {2:N0} MB' -f $verb, $res.Files, ($res.Bytes / 1MB)
}

''
# 汇总要重新数一遍目录：-Apply -Sessions 删过会话，前面那份统计已经过期。
$finalCount = 0
if (Test-Path -LiteralPath $sessionsRoot) {
    $finalCount = @([IO.Directory]::EnumerateDirectories((LongPath $sessionsRoot))).Count
}
'会话 {0} 个（本次开始时 {1} 个），合计 {2:N0} MB；{3}合计 {4:N0} MB，用时 {5:N1}s{6}' -f `
    $finalCount, $sessionRows.Count, (($sessionRows | Measure-Object MB -Sum).Sum), $verb, ($total / 1MB), $sw.Elapsed.TotalSeconds, `
    $(if ($Apply) { '' } else { '（预演，未删任何文件；加 -Apply 才执行）' })

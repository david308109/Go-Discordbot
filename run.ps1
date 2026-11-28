#Requires -Version 5.1
<#
.SYNOPSIS
    從 .env 載入設定，以無畫面模式啟動 Discord bot。

.DESCRIPTION
    這是給伺服器或排程用的啟動方式，不會開設定視窗。
    一般使用請直接執行 godiscordbot.exe，用設定視窗填寫參數。

    設定值放在與本腳本同目錄的 .env（已被 .gitignore 排除）。
    .env 只需要填環境變數會覆蓋的那幾項，其餘仍讀 config.json。
    本腳本本身不含任何密鑰，可以安全 commit 進公開 repo。

.PARAMETER CheckOnly
    只檢查 .env 能不能正確解析，不啟動 bot。

.EXAMPLE
    .\run.ps1

.EXAMPLE
    .\run.ps1 -CheckOnly
#>
param(
    [switch]$CheckOnly
)

$ErrorActionPreference = 'Stop'

$envFile = Join-Path $PSScriptRoot '.env'

if (-not (Test-Path -LiteralPath $envFile)) {
    Write-Host "找不到 $envFile" -ForegroundColor Red
    Write-Host "請把 .env.example 複製成 .env，再填入設定值。（一般使用請直接跑 godiscordbot.exe）"
    exit 1
}

$loadedKeys = @()

foreach ($line in Get-Content -LiteralPath $envFile -Encoding UTF8) {
    $trimmed = $line.Trim()

    # 跳過空行與註解
    if ($trimmed -eq '' -or $trimmed.StartsWith('#')) {
        continue
    }

    # 只切第一個 = ，值裡面可以含 =（例如 URL 的 query string）
    $idx = $trimmed.IndexOf('=')
    if ($idx -lt 1) {
        Write-Warning "略過無法解析的一行: $trimmed"
        continue
    }

    $key = $trimmed.Substring(0, $idx).Trim()
    $value = $trimmed.Substring($idx + 1).Trim()

    # 去掉包住整個值的引號
    if ($value.Length -ge 2) {
        $isDoubleQuoted = $value.StartsWith('"') -and $value.EndsWith('"')
        $isSingleQuoted = $value.StartsWith("'") -and $value.EndsWith("'")
        if ($isDoubleQuoted -or $isSingleQuoted) {
            $value = $value.Substring(1, $value.Length - 2)
        }
    }

    # 只設定在本行程，不寫進使用者環境變數
    [Environment]::SetEnvironmentVariable($key, $value, 'Process')
    $loadedKeys += $key
}

if ($loadedKeys.Count -eq 0) {
    Write-Host ".env 裡沒有任何可用的設定" -ForegroundColor Red
    exit 1
}

# 只印 key 名稱，絕不印值，避免 token 出現在終端機或 log 裡
Write-Host ("已從 .env 載入: " + ($loadedKeys -join ', ')) -ForegroundColor Green

if (-not $env:DISCORD_BOT_TOKEN) {
    Write-Host "DISCORD_BOT_TOKEN 未設定或為空值，bot 無法啟動" -ForegroundColor Red
    exit 1
}

if (-not $env:AI_CHAT_API_URL -or -not $env:AI_CHAT_CHANNEL_ID) {
    Write-Host "AI_CHAT_API_URL / AI_CHAT_CHANNEL_ID 未完整設定，AI 聊天功能會停用（音樂功能正常）" -ForegroundColor Yellow
}

if ($CheckOnly) {
    Write-Host "檢查通過（-CheckOnly，未啟動 bot）" -ForegroundColor Cyan
    exit 0
}

Write-Host "以無畫面模式啟動 bot..." -ForegroundColor Cyan

Push-Location $PSScriptRoot
try {
    & go run . -headless
    $exitCode = $LASTEXITCODE
}
finally {
    Pop-Location
}

exit $exitCode

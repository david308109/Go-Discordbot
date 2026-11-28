# Go-Discordbot

一個 Discord 音樂機器人,附帶 AI 聊天與語音回覆功能。所有設定都在圖形介面裡填寫,需要的外部工具可以一鍵下載。

- **音樂**:`!play <關鍵字>` 從 YouTube 搜尋並在語音頻道播放,支援待播清單、跳過、停止
- **AI 聊天**(選用):在指定頻道裡的訊息會轉給你自己的 AI API,回覆會用語音念出來

## 快速開始

1. 執行 `godiscordbot.exe`,會開出設定視窗
2. 填入 **Bot Token**,按「儲存設定」
3. 「相依套件」區塊裡缺少的工具按「一鍵下載」
4. 按「啟動 Bot」

沒有現成的 exe 可下載時,見下方的[從原始碼建置](#從原始碼建置)。

## Discord 端的必要設定

這兩件事在 Discord 後台做,程式這邊無法代勞。

**1. 取得 Bot Token**

[Discord Developer Portal](https://discord.com/developers/applications) → 你的 App → 左側 **Bot** → **Reset Token** → 複製。

Token 只會顯示一次。它等同於帳號密碼,不要寫進程式碼或 commit 進 repo。

**2. 啟用 Message Content Intent ⚠️**

同一頁往下找到 **Privileged Gateway Intents** → 勾選 **Message Content Intent**。

**沒有啟用的話,bot 收得到訊息事件但 `Content` 是空的,所有指令都不會有反應。** 這是 2022 年起 Discord 的要求,也是「bot 上線了卻沒反應」最常見的原因。

**3. 邀請 bot 進伺服器**

需要讀取訊息與連接／發言語音頻道的權限。

## 指令

| 指令 | 說明 |
|---|---|
| `!play <關鍵字>` | 搜尋並播放(也可用 `!youtube`、`!yt`) |
| `!skip` | 跳過目前這首 |
| `!stop` | 停止播放並離開語音頻道 |
| `!health` | 顯示與 Discord 的連線延遲 |

前綴 `!` 可以在設定視窗裡改。

## 設定項目

全部在設定視窗裡填寫,存成 exe 旁邊的 `config.json`。

**Discord**

| 項目 | 說明 |
|---|---|
| Bot Token | 必填 |
| 指令前綴 | 預設 `!` |
| 待播清單上限 | 預設 100 |
| 單首長度上限 | 秒,預設 480;超過的影片會被拒絕 |

**AI 聊天**(選用,API URL 與頻道 ID 兩項都填才會啟用)

| 項目 | 說明 |
|---|---|
| API URL | 你的 AI 服務端點,含 `/run_sse` |
| 頻道 ID | 要監聽的頻道。Discord 開啟開發者模式後右鍵頻道可複製 |
| App Name / Session ID / User ID | 送給 API 的識別參數 |

**語音回覆**

語音(例如 `zh-TW-HsiaoChenNeural`)、語速、音量,交給 edge-tts-go 處理。

## 相依套件

三個外部執行檔,程式會從 PATH 尋找。設定視窗會顯示每一個找到了沒有,缺少的可以一鍵下載到 exe 旁邊的 `bin/`。

| 工具 | 用途 | 來源 |
|---|---|---|
| `ffmpeg` | 音訊轉檔與串流(音樂必須) | [GyanD/codexffmpeg](https://github.com/GyanD/codexffmpeg) |
| `yt-dlp` | YouTube 搜尋與下載(音樂必須) | [yt-dlp/yt-dlp](https://github.com/yt-dlp/yt-dlp) |
| `edge-tts-go` | 文字轉語音(只有 AI 語音回覆需要) | [wujunwei928/edge-tts-go](https://github.com/wujunwei928/edge-tts-go) |

下載一律走 GitHub release API 且限定 GitHub 網域;GitHub 有提供 sha256 時會驗證。程式啟動時會把 `bin/` 插到 PATH 最前面 —— 這是必要的,因為 `ffmpeg` 與 `yt-dlp` 的查找發生在相依 library 內部,改不了。

系統上已經有這些工具的話就不必下載,設定視窗會顯示「已安裝(系統原有)」。一鍵下載只支援 Windows,其他平台請自行安裝。

## 從原始碼建置

不需要 CGO,也不需要編譯器或任何額外的工具鏈。

`go.mod` 要求 Go 1.25.0。本機安裝的版本較舊時,Go 會自動取得對應的工具鏈(這一步需要網路);想完全離線建置就先自行安裝 Go 1.25 以上。

```sh
go build -ldflags="-H windowsgui" -o godiscordbot.exe .
```

`-H windowsgui` 讓它不要跳出主控台視窗。想看終端機輸出(除錯用)就省略這個參數。

### ⚠️ 相依套件需要本地修補

`github.com/TwiN/discord-music-bot` v1.0.3 有幾個問題會讓音樂功能失效。開發機上這些修補是直接改在 Go module cache 裡的,**沒有進版控** —— 所以直接 clone 這個 repo 建置出來的 bot,音樂功能是壞的。`go mod verify` 會回報:

```
github.com/TwiN/discord-music-bot v1.0.3: dir has been modified
```

需要的修改如下(位置在 `$(go env GOMODCACHE)/github.com/!twi!n/discord-music-bot@v1.0.3/`),相對於上游 v1.0.3:

**`youtube/youtube.go`**

```diff
-	Quality              int         `json:"quality"`
+	Quality              float64     `json:"quality"`
```
元數據裡的 `quality` 可能是浮點數,用 `int` 會出現 `failed to unmarshal video metadata`。

```diff
-					videoMetadata.Filename,
+					strings.ReplaceAll(videoMetadata.Filename, ".webm", ".opus"),
```
下載轉檔後的實際副檔名是 `.opus`,沿用 `.webm` 會找不到檔案 —— 症狀是 bot 加入語音頻道後沒播放就斷線,且不報錯。

**`dca/encode.go`**

```diff
-		"-vol", strconv.Itoa(e.options.Volume),
+		"-filter:a", "volume=0.1",
```
```diff
-	Volume:           256,
+	Volume:           128,
```
用 `-vol` 傳音量會讓 ffmpeg 啟動失敗而沒有明顯錯誤訊息,改用音頻濾鏡。

（另外還加了一行 `log.Printf("[DCA] FFMPEG args: %v", args)` 方便除錯,非必要。）

**這是待解決的問題,不是正常做法。** 改在 module cache 裡的修補會被 `go clean -modcache` 清掉,換台機器也不會有。正解是其中之一:

- `go mod vendor` 把相依原始碼(含修補)納入版控
- fork 上游 repo,讓 `go.mod` 指向你的 fork
- 把需要的套件複製進本專案(例如 `internal/dca`)並改 import

## 無畫面模式

給伺服器或排程用,不開設定視窗:

```sh
godiscordbot.exe -headless
```

這個模式讀 `config.json`,並且可以用環境變數覆蓋:`DISCORD_BOT_TOKEN`、`AI_CHAT_API_URL`、`AI_CHAT_CHANNEL_ID`、`WEBUI_PORT`。

`run.ps1` 是這個模式的便利包裝:把 `.env.example` 複製成 `.env` 填好,執行 `.\run.ps1` 即可。它只印環境變數的名稱不印值,避免 token 出現在終端機記錄裡;`.\run.ps1 -CheckOnly` 可以只驗證 `.env` 格式。

**一般使用不需要 `.env` 或 `run.ps1`** —— 直接跑 exe 用設定視窗就好。

### 其他啟動參數

| 參數 | 說明 |
|---|---|
| (無) | 開原生視窗 |
| `-browser` | 用預設瀏覽器開設定頁,而非原生視窗 |
| `-no-window` | 只啟動設定服務,不開任何畫面 |
| `-headless` | 完全不開畫面,直接啟動 Bot |

## 檔案與資料夾

都在 exe 所在的位置(用 `go run` 執行時則是目前工作目錄)。

| 路徑 | 內容 |
|---|---|
| `config.json` | 你的設定,**含 bot token**。已被 `.gitignore` 排除 |
| `bin/` | 一鍵下載的外部執行檔 |
| `data/` | 語音合成的暫存音訊 |

## 關於安全性

設定視窗的內容是由程式內建的一個本機 HTTP 服務提供的,**只綁 `127.0.0.1`**,因為畫面上有 bot token。

只綁 loopback 並不足夠 —— 你瀏覽的任何網站都能對 `127.0.0.1` 發請求 —— 所以另外檢查 `Host` 標頭(擋 DNS rebinding)與自訂標頭(擋跨站表單)。

`config.json` 寫入時要求 `0600` 權限,但這只在 Unix 上真的生效:Windows 用 ACL,Go 只對應得到唯讀位元,實際會是 `0644`。Windows 上的保護來自該資料夾本身的 ACL,所以放在多人共用的機器上要留意。

要把 exe 給別人時,**不要**一起給 `config.json`。

## 已知限制

- 一鍵下載與原生視窗只支援 Windows。其他平台請自行安裝相依工具,並用 `-browser` 或 `-headless`
- 原生視窗需要 WebView2 執行環境(Windows 11 內建)。建不出視窗時會自動退回用瀏覽器開
- 關閉視窗等於結束程式,Bot 會一併停止。目前沒有「縮到系統匣繼續執行」的功能

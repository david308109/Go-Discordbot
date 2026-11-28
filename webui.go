package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web/index.html
var webFS embed.FS

// 目前生效的設定。網頁可以隨時改它，所以要上鎖。
var (
	cfgMu      sync.RWMutex
	currentCfg *Config
)

func getConfig() Config {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	return *currentCfg
}

func setConfig(c *Config) {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	currentCfg = c
}

// ---------- 安全檢查 ----------
//
// 設定頁上有 bot token，所以伺服器只綁 127.0.0.1。
// 但只綁 loopback 還不夠：使用者瀏覽的任何網站都能對 127.0.0.1 發請求。
// 因此額外做兩道檢查。

// checkHost 擋 DNS rebinding：攻擊者把自己的網域解析到 127.0.0.1，
// 瀏覽器仍會送出那個網域作為 Host。只接受明確的 loopback 主機名。
func checkHost(r *http.Request) error {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	switch strings.ToLower(host) {
	case "127.0.0.1", "localhost", "[::1]", "::1":
		return nil
	}
	return fmt.Errorf("拒絕來自 Host %q 的請求", r.Host)
}

// checkSameOrigin 擋跨站請求：瀏覽器送出的簡單表單無法自訂標頭，
// 而自訂標頭的 fetch 會先觸發 preflight，被我們的 CORS 政策（沒有）擋掉。
func checkSameOrigin(r *http.Request) error {
	if r.Header.Get("X-Requested-With") != "go-discordbot" {
		return fmt.Errorf("缺少必要的請求標頭")
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u := strings.ToLower(origin)
		if !strings.HasPrefix(u, "http://127.0.0.1:") && !strings.HasPrefix(u, "http://localhost:") {
			return fmt.Errorf("拒絕來自 %s 的跨站請求", origin)
		}
	}
	return nil
}

func guard(mutating bool, h func(http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := checkHost(r); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		if mutating {
			if r.Method != http.MethodPost {
				http.Error(w, "只接受 POST", http.StatusMethodNotAllowed)
				return
			}
			if err := checkSameOrigin(r); err != nil {
				http.Error(w, err.Error(), http.StatusForbidden)
				return
			}
		}
		h(w, r)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("回傳 JSON 失敗: %v", err)
	}
}

func writeError(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

// ---------- API ----------

type stateResponse struct {
	Config     Config            `json:"config"`
	Deps       []depStatus       `json:"deps"`
	Jobs       map[string]depJob `json:"jobs"`
	Bot        botStatus         `json:"bot"`
	Problems   []string          `json:"problems"`
	Warnings   []string          `json:"warnings"`
	ConfigPath string            `json:"config_path"`
	BinDir     string            `json:"bin_dir"`
}

func handleState(w http.ResponseWriter, r *http.Request) {
	cfg := getConfig()
	writeJSON(w, http.StatusOK, stateResponse{
		Config:     cfg,
		Deps:       checkDeps(),
		Jobs:       jobSnapshot(),
		Bot:        bot.Status(),
		Problems:   cfg.Problems(),
		Warnings:   cfg.Warnings(),
		ConfigPath: configPath(),
		BinDir:     binDir(),
	})
}

func handleSaveConfig(w http.ResponseWriter, r *http.Request) {
	var incoming Config
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&incoming); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("無法解析送來的設定: %w", err))
		return
	}

	// 字串欄位去掉前後空白，使用者從別處貼上時常會多帶空白或換行
	incoming.BotToken = strings.TrimSpace(incoming.BotToken)
	incoming.AIChatAPIURL = strings.TrimSpace(incoming.AIChatAPIURL)
	incoming.AIChatChannelID = strings.TrimSpace(incoming.AIChatChannelID)
	incoming.AppName = strings.TrimSpace(incoming.AppName)
	incoming.SessionID = strings.TrimSpace(incoming.SessionID)
	incoming.UserID = strings.TrimSpace(incoming.UserID)
	incoming.TTSVoice = strings.TrimSpace(incoming.TTSVoice)
	incoming.CommandPrefix = strings.TrimSpace(incoming.CommandPrefix)

	if err := incoming.Save(); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	setConfig(&incoming)
	incoming.Apply()

	logs.Add("設定已儲存至 " + configPath())
	if bot.IsRunning() {
		logs.Add("提醒：Bot 正在執行，部分設定要重新啟動 Bot 後才會生效")
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"problems":      incoming.Problems(),
		"warnings":      incoming.Warnings(),
		"needs_restart": bot.IsRunning(),
	})
}

func handleDepDownload(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if key == "" {
		writeError(w, http.StatusBadRequest, fmt.Errorf("缺少 key 參數"))
		return
	}
	if err := StartDepDownload(key); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func handleBotStart(w http.ResponseWriter, r *http.Request) {
	cfg := getConfig()
	if err := bot.Start(&cfg); err != nil {
		logs.Add("啟動失敗: " + err.Error())
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bot": bot.Status()})
}

func handleBotStop(w http.ResponseWriter, r *http.Request) {
	if err := bot.Stop(); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bot": bot.Status()})
}

func handleLogs(w http.ResponseWriter, r *http.Request) {
	after := int64(0)
	if v := r.URL.Query().Get("after"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			after = n
		}
	}
	entries, latest := logs.Since(after)
	writeJSON(w, http.StatusOK, map[string]any{
		"entries": entries,
		"latest":  latest,
	})
}

func handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	page, err := webFS.ReadFile("web/index.html")
	if err != nil {
		http.Error(w, "找不到內嵌的設定頁", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	// 設定頁不需要載入任何外部資源，用 CSP 把它關起來
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'")
	w.Write(page)
}

// ---------- 伺服器 ----------

// StartWebUI 在背景啟動設定服務，回傳它的網址。
//
// 它不會 block：主執行緒要留給原生視窗的訊息迴圈。
func StartWebUI(cfg *Config) (string, error) {
	setConfig(cfg)

	mux := http.NewServeMux()
	mux.HandleFunc("/", guard(false, handleIndex))
	mux.HandleFunc("/api/state", guard(false, handleState))
	mux.HandleFunc("/api/logs", guard(false, handleLogs))
	mux.HandleFunc("/api/config", guard(true, handleSaveConfig))
	mux.HandleFunc("/api/deps/download", guard(true, handleDepDownload))
	mux.HandleFunc("/api/bot/start", guard(true, handleBotStart))
	mux.HandleFunc("/api/bot/stop", guard(true, handleBotStop))

	// 只綁 loopback：設定頁上有 token，絕不該讓同網段的其他機器看到
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.WebUIPort))
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return "", fmt.Errorf("無法在 %s 開啟設定服務（port 可能被佔用，可在設定頁或 config.json 改 webui_port）: %w", addr, err)
	}

	url := "http://" + addr + "/"
	logs.Add("設定服務已啟動: " + url)

	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			log.Printf("設定服務結束: %v", err)
		}
	}()

	if cfg.AutoStart {
		go func() {
			c := getConfig()
			if err := bot.Start(&c); err != nil {
				logs.Add("自動啟動失敗: " + err.Error())
			}
		}()
	}

	return url, nil
}

// openBrowser 盡力把設定頁開起來；失敗不算錯誤，使用者可以自己開網址。
func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		// 不經過 cmd.exe，避免網址裡的字元被 shell 解讀
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		log.Printf("無法自動開啟瀏覽器，請手動開啟 %s（%v）", url, err)
	}
}

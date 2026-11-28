package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Config 是所有可以在設定頁填寫並儲存的參數。
// 存成 exe 旁邊的 config.json（已被 .gitignore 排除）。
type Config struct {
	// Discord
	BotToken         string `json:"bot_token"`
	CommandPrefix    string `json:"command_prefix"`
	MaximumQueueSize int    `json:"maximum_queue_size"`
	MaxVideoSeconds  int    `json:"max_video_seconds"`

	// AI 聊天（兩項都填才會啟用）
	AIChatAPIURL    string `json:"ai_chat_api_url"`
	AIChatChannelID string `json:"ai_chat_channel_id"`
	AppName         string `json:"app_name"`
	SessionID       string `json:"session_id"`
	UserID          string `json:"user_id"`

	// 語音合成（edge-tts-go）
	TTSVoice  string `json:"tts_voice"`
	TTSRate   string `json:"tts_rate"`
	TTSVolume string `json:"tts_volume"`

	// 本程式自身
	WebUIPort int  `json:"webui_port"`
	AutoStart bool `json:"auto_start"`

	// 視窗尺寸。0 代表自動依螢幕計算；使用者調整過之後會記在這裡。
	WindowWidth  int `json:"window_width"`
	WindowHeight int `json:"window_height"`
}

// DefaultConfig 回傳一份帶預設值的設定。
func DefaultConfig() *Config {
	return &Config{
		CommandPrefix:    "!",
		MaximumQueueSize: 100,
		MaxVideoSeconds:  480,
		AppName:          "",
		SessionID:        "",
		UserID:           "user",
		TTSVoice:         "zh-TW-HsiaoChenNeural",
		TTSRate:          "+0%",
		TTSVolume:        "+0%",
		WebUIPort:        8777,
		AutoStart:        false,
	}
}

// appDir 回傳設定檔與 bin/ 所在的資料夾。
// 正常情況是 exe 所在目錄；用 go run 執行時 exe 在系統暫存目錄，
// 那種情況改用目前工作目錄，否則設定會存到一個跑完就消失的地方。
func appDir() string {
	exe, err := os.Executable()
	if err == nil {
		dir := filepath.Dir(exe)
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			dir = resolved
		}
		tmp := os.TempDir()
		if resolvedTmp, err := filepath.EvalSymlinks(tmp); err == nil {
			tmp = resolvedTmp
		}
		if !strings.HasPrefix(strings.ToLower(dir), strings.ToLower(tmp)) {
			return dir
		}
	}
	if cwd, err := os.Getwd(); err == nil {
		return cwd
	}
	return "."
}

func configPath() string {
	return filepath.Join(appDir(), "config.json")
}

// LoadConfig 讀取 config.json。檔案不存在時回傳預設值而非錯誤，
// 因為第一次執行本來就還沒有設定檔，應該讓設定頁開起來讓人填。
func LoadConfig() (*Config, error) {
	cfg := DefaultConfig()
	path := configPath()

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, fmt.Errorf("讀取 %s 失敗: %w", path, err)
	}
	if err := json.Unmarshal(data, cfg); err != nil {
		return DefaultConfig(), fmt.Errorf("解析 %s 失敗: %w", path, err)
	}
	return cfg, nil
}

// Save 把設定寫回 config.json。
//
// 要求 0600 是因為檔案裡有 bot token，但這只在 Unix 上真的生效：
// Windows 用 ACL，Go 只會對應唯讀位元，所以實際權限會是 0644。
// Windows 上的保護來自這個檔案所在資料夾本身的 ACL。
func (c *Config) Save() error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化設定失敗: %w", err)
	}
	data = append(data, '\n')

	path := configPath()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("寫入 %s 失敗: %w", tmp, err)
	}
	// 先寫暫存檔再 rename，避免寫一半斷電留下壞檔
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("置換 %s 失敗: %w", path, err)
	}
	return nil
}

// ApplyEnvOverrides 讓環境變數覆蓋設定檔的值。
// 這樣在伺服器或容器裡不必放 config.json 也能跑（-headless 模式用得到）。
func (c *Config) ApplyEnvOverrides() {
	if v := os.Getenv("DISCORD_BOT_TOKEN"); v != "" {
		c.BotToken = v
	}
	if v := os.Getenv("AI_CHAT_API_URL"); v != "" {
		c.AIChatAPIURL = v
	}
	if v := os.Getenv("AI_CHAT_CHANNEL_ID"); v != "" {
		c.AIChatChannelID = v
	}
	if v := os.Getenv("WEBUI_PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n < 65536 {
			c.WebUIPort = n
		}
	}
}

// Apply 把設定值寫進那些被 handler 直接讀取的 package-level 變數。
func (c *Config) Apply() {
	commandPrefix = c.CommandPrefix
	if commandPrefix == "" {
		commandPrefix = "!"
	}
	MaximumQueueSize = c.MaximumQueueSize
	if MaximumQueueSize <= 0 {
		MaximumQueueSize = 100
	}

	app_name = c.AppName
	session_id = c.SessionID
	user_id = c.UserID
	if user_id == "" {
		user_id = "user"
	}

	api_url = c.AIChatAPIURL
	dc_channel_id = c.AIChatChannelID
	// 只設定了一項時整個停用，否則會在 http.Post 才爆出看不懂的錯
	if api_url == "" || dc_channel_id == "" {
		api_url = ""
		dc_channel_id = ""
	}

	tts_voice = c.TTSVoice
	tts_rate = c.TTSRate
	tts_volume = c.TTSVolume
}

// AIChatEnabled 回報 AI 聊天功能是否齊備。
func (c *Config) AIChatEnabled() bool {
	return c.AIChatAPIURL != "" && c.AIChatChannelID != ""
}

// Problems 回傳會妨礙 bot 啟動的問題；空清單代表可以啟動。
func (c *Config) Problems() []string {
	var problems []string
	if strings.TrimSpace(c.BotToken) == "" {
		problems = append(problems, "Bot Token 還沒填")
	}
	if c.WebUIPort <= 0 || c.WebUIPort > 65535 {
		problems = append(problems, "設定頁的 port 不在 1-65535 範圍內")
	}
	if c.MaxVideoSeconds <= 0 {
		problems = append(problems, "影片長度上限必須大於 0 秒")
	}
	return problems
}

// Warnings 回傳不影響啟動、但使用者應該知道的事。
func (c *Config) Warnings() []string {
	var warnings []string
	if !c.AIChatEnabled() {
		if c.AIChatAPIURL == "" && c.AIChatChannelID == "" {
			warnings = append(warnings, "AI 聊天未設定，只會有音樂功能")
		} else {
			warnings = append(warnings, "AI 聊天的 API URL 與頻道 ID 只填了一項，功能會停用——兩項都要填")
		}
	}
	if c.AIChatEnabled() && c.AppName == "" {
		warnings = append(warnings, "AI 聊天已啟用，但 App Name 空白，對方 API 可能會拒絕")
	}
	return warnings
}

package main

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/TwiN/discord-music-bot/youtube"
	"github.com/bwmarrin/discordgo"
)

// botController 管理 bot 的啟動與停止。
//
// 原本的 main() 是開啟連線後直接 block 等訊號；設定頁需要能隨時
// 啟動與停止，所以把生命週期抽出來由它持有 session。
type botController struct {
	mu        sync.Mutex
	session   *discordgo.Session
	running   bool
	startedAt time.Time
	lastError string
}

var bot = &botController{}

// botStatus 是傳給設定頁的 bot 狀態。
type botStatus struct {
	Running   bool   `json:"running"`
	Uptime    string `json:"uptime"`
	LastError string `json:"last_error"`
}

func (b *botController) Status() botStatus {
	b.mu.Lock()
	defer b.mu.Unlock()

	st := botStatus{Running: b.running, LastError: b.lastError}
	if b.running {
		st.Uptime = time.Since(b.startedAt).Truncate(time.Second).String()
	}
	return st
}

func (b *botController) IsRunning() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.running
}

// Start 套用設定並連上 Discord。
func (b *botController) Start(cfg *Config) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.running {
		return fmt.Errorf("Bot 已經在執行中")
	}
	if problems := cfg.Problems(); len(problems) > 0 {
		return fmt.Errorf("設定還不完整：%s", strings.Join(problems, "、"))
	}

	// 相依套件可能是剛剛才一鍵下載的，每次啟動都重新確保 bin/ 在 PATH 裡
	prependBinToPath()
	cfg.Apply()

	for _, w := range cfg.Warnings() {
		log.Printf("提醒: %s", w)
	}

	youtubeService = youtube.NewService(cfg.MaxVideoSeconds)

	session, err := discordgo.New("Bot " + cfg.BotToken)
	if err != nil {
		b.lastError = err.Error()
		return fmt.Errorf("建立 Discord session 失敗: %w", err)
	}

	session.Identify.Intents = discordgo.IntentsGuilds |
		discordgo.IntentsGuildVoiceStates |
		discordgo.IntentsGuildMessages
	session.AddHandler(messageHandler)

	if err := session.Open(); err != nil {
		b.lastError = err.Error()
		// 4004 就是 token 被 Discord 拒絕，這是最常見的失敗原因
		if strings.Contains(err.Error(), "4004") {
			return fmt.Errorf("Discord 拒絕了這個 Bot Token，請確認有沒有填錯或已被 reset: %w", err)
		}
		return fmt.Errorf("連線到 Discord 失敗: %w", err)
	}

	b.session = session
	b.running = true
	b.startedAt = time.Now()
	b.lastError = ""

	log.Println("Bot 已上線")
	return nil
}

// Stop 中斷所有語音連線並關閉 session。
func (b *botController) Stop() error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.running || b.session == nil {
		return fmt.Errorf("Bot 並未在執行")
	}

	// 先讓各伺服器的播放迴圈收手，再切語音連線，
	// 否則 worker 還會對已關閉的連線寫資料
	guildsMutex.Lock()
	for id, activeGuild := range guilds {
		if activeGuild != nil && activeGuild.UserActions != nil {
			activeGuild.UserActions.Stop()
		}
		delete(guilds, id)
	}
	guildsMutex.Unlock()

	b.session.Lock()
	for guildID, vc := range b.session.VoiceConnections {
		if vc != nil {
			if err := vc.Disconnect(); err != nil {
				log.Printf("中斷語音連線失敗 (guild %s): %v", guildID, err)
			}
		}
	}
	b.session.Unlock()

	err := b.session.Close()
	b.session = nil
	b.running = false

	if err != nil {
		b.lastError = err.Error()
		return fmt.Errorf("關閉連線時發生錯誤: %w", err)
	}

	log.Println("Bot 已停止")
	return nil
}

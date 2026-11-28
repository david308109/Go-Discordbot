package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/TwiN/discord-music-bot/core"
	"github.com/TwiN/discord-music-bot/youtube"
	"github.com/bwmarrin/discordgo"
)

// 這些變數被訊息處理流程直接讀取。實際值由 config.json 經
// Config.Apply() 填入，這裡的初始值只是設定載入前的保險值。
var (
	commandPrefix    = "!"
	MaximumQueueSize = 100

	guilds         = make(map[string]*core.ActiveGuild)
	guildNames     = make(map[string]string)
	guildsMutex    = sync.RWMutex{}
	youtubeService *youtube.Service

	// AI 聊天（api_url 與 dc_channel_id 兩項都有值才會啟用）
	api_url       string
	dc_channel_id string
	app_name      string
	session_id    string
	user_id       = "user"

	// 語音合成（edge-tts-go 的參數）
	tts_voice  = "zh-TW-HsiaoChenNeural"
	tts_rate   = "+0%"
	tts_volume = "+0%"
)

func main() {
	headless := flag.Bool("headless", false,
		"不開畫面，直接依現有設定啟動 Bot（給伺服器或排程使用）")
	useBrowser := flag.Bool("browser", false,
		"用預設瀏覽器開設定頁，而不是原生視窗")
	noWindow := flag.Bool("no-window", false,
		"只啟動設定服務，不開任何畫面")
	flag.Parse()

	installLogCapture()

	cfg, err := LoadConfig()
	if err != nil {
		// 設定檔壞掉不該讓程式打不開，改用預設值繼續，讓使用者在頁面上修
		log.Printf("載入設定失敗，改用預設值: %v", err)
	}
	cfg.ApplyEnvOverrides()
	cfg.Apply()

	// 必須在任何 exec.LookPath / exec.Command 之前，
	// 讓自備的 bin/ 優先於系統 PATH
	prependBinToPath()

	if *headless {
		runHeadless(cfg)
		return
	}

	// 設定服務在背景跑，畫面只是它的前端
	url, err := StartWebUI(cfg)
	if err != nil {
		log.Fatalf("%v", err)
	}
	log.Printf("設定頁: %s", url)

	switch {
	case *noWindow:
		waitForSignal()
	case *useBrowser:
		openBrowser(url)
		waitForSignal()
	default:
		if err := openAppWindow(url, "Go-Discordbot"); err != nil {
			// 沒有 WebView2 執行環境時不要就這樣死掉，退回瀏覽器還是能用
			log.Printf("%v，改用瀏覽器開啟", err)
			openBrowser(url)
			waitForSignal()
		}
	}

	// 視窗關掉（或收到終止訊號）就把 Bot 一起收乾淨
	shutdown()
}

// runHeadless 是沒有畫面的執行模式：啟動 Bot 並等終止訊號。
func runHeadless(cfg *Config) {
	if err := bot.Start(cfg); err != nil {
		log.Fatalf("啟動失敗: %v", err)
	}
	waitForSignal()
	fmt.Println("收到結束訊號，正在停止…")
	shutdown()
}

func waitForSignal() {
	sc := make(chan os.Signal, 1)
	signal.Notify(sc, syscall.SIGINT, syscall.SIGTERM, os.Interrupt)
	<-sc
}

// shutdown 在程式結束前讓 Bot 乾淨地離開語音頻道並關閉連線。
func shutdown() {
	if !bot.IsRunning() {
		return
	}
	if err := bot.Stop(); err != nil {
		log.Printf("停止 Bot 時發生錯誤: %v", err)
	}
}

// 訊息處理
func messageHandler(s *discordgo.Session, m *discordgo.MessageCreate) {
	if m.Author.Bot || m.Author.ID == s.State.User.ID {
		return
	}

	log.Printf("收到訊息: %s, 用戶: %s, 文字頻道ID: %s", m.Content, m.Author.Username, m.ChannelID)

	if strings.HasPrefix(m.Content, commandPrefix) {
		command := strings.Replace(strings.Split(m.Content, " ")[0], commandPrefix, "", 1)
		query := strings.TrimSpace(strings.Replace(m.Content, fmt.Sprintf("%s%s", commandPrefix, command), "", 1))
		command = strings.ToLower(command)
		guildsMutex.Lock()
		activeGuild := guilds[m.GuildID]
		guildsMutex.Unlock()
		switch command {
		case "youtube", "yt", "play":
			HandleYoutubeCommand(s, activeGuild, m, query)
		case "skip":
			if activeGuild != nil && activeGuild.UserActions != nil {
				activeGuild.UserActions.Skip()
			}
		case "stop":
			if activeGuild != nil && activeGuild.UserActions != nil {
				activeGuild.UserActions.Stop()
			} else {
				// If queue is nil and the user still wrote !stop, it's possible that there's a VC still active
				s.Lock()
				if s.VoiceConnections[m.GuildID] != nil {
					log.Printf("[%s] Force disconnecting VC (!stop was called and queue was already nil)", GetGuildNameByID(s, m.GuildID))
					s.VoiceConnections[m.GuildID].Disconnect()
				}
				s.Unlock()
			}
		case "health":
			latency := s.HeartbeatLatency()
			_, _ = s.ChannelMessageSend(m.ChannelID, fmt.Sprintf("Heartbeat latency: %s", latency))
		}
	}
	if m.ChannelID == dc_channel_id {
		guildsMutex.Lock()
		activeGuild := guilds[m.GuildID]
		guildsMutex.Unlock()
		text, err := Chat_Gemini(s, m)
		if err != "success" {
			log.Printf(text, err)
			_, _ = s.ChannelMessageSend(m.ChannelID, text+err)
		} else {
			messageContent := "<@" + m.Author.ID + ">" + " " + text
			_, _ = s.ChannelMessageSend(m.ChannelID, messageContent)
			HandleEdgeTTSCommand(s, activeGuild, m, text)
		}
	}
}

// 找用戶在哪個語音頻道
func GetVoiceChannelWhereMessageAuthorIs(s *discordgo.Session, m *discordgo.MessageCreate) (string, error) {
	// 獲取發送消息的用戶
	guild, err := s.State.Guild(m.GuildID)
	if err != nil {
		return "", err
	}
	for _, voiceState := range guild.VoiceStates {
		if voiceState.UserID == m.Author.ID {
			return voiceState.ChannelID, nil
		}
	}
	return "", errors.New("找不到語音頻道。")
}

// 取得伺服器名稱
func GetGuildNameByID(bot *discordgo.Session, guildID string) string {
	guildName, ok := guildNames[guildID]
	if !ok {
		guild, err := bot.Guild(guildID)
		if err != nil {
			// Failed to get the guild? Whatever, we'll just use the guild id
			guildNames[guildID] = guildID
			return guildID
		}
		guildNames[guildID] = guild.Name
		return guild.Name
	}
	return guildName
}

// joinVoiceChannelWithTimeout 加入語音頻道並設置超時退出
func joinVoiceChannelWithTimeout(s *discordgo.Session, guildID, channelID string, timeout time.Duration) (*discordgo.VoiceConnection, error) {
	voiceConn, err := s.ChannelVoiceJoin(guildID, channelID, false, false)
	if err != nil {
		return nil, err
	}

	// 建立一個完成信號通道
	done := make(chan struct{})

	go func() {
		timer := time.NewTimer(timeout) // 設定超時計時器
		defer timer.Stop()

		// 等待時間結束
		<-timer.C

		log.Println("超過指定時間，退出語音頻道。")
		voiceConn.Disconnect() // 自動退出語音頻道

		// 通知完成
		close(done)
	}()

	return voiceConn, nil
}

// 播放音樂
func HandleYoutubeCommand(s *discordgo.Session, activeGuild *core.ActiveGuild, m *discordgo.MessageCreate, query string) {
	if activeGuild != nil {
		if activeGuild.IsMediaQueueFull() {
			_, _ = s.ChannelMessageSend(m.ChannelID, "The queue is full!")
			return
		}
	} else {
		activeGuild = core.NewActiveGuild(GetGuildNameByID(s, m.GuildID))
		guildsMutex.Lock()
		guilds[m.GuildID] = activeGuild
		guildsMutex.Unlock()
	}
	// Find the voice channel the user is in
	voiceChannelId, err := GetVoiceChannelWhereMessageAuthorIs(s, m)
	if err != nil {
		log.Printf("[%s] Failed to find voice channel where message author is located: %s", activeGuild.Name, err.Error())
		_ = s.MessageReactionAdd(m.ChannelID, m.ID, "❌")
		_, _ = s.ChannelMessageSend(m.ChannelID, err.Error())
		return
	} else {
		log.Printf("[%s] Found user %s in voice channel %s", activeGuild.Name, m.Author.Username, voiceChannelId)
		_ = s.MessageReactionAdd(m.ChannelID, m.ID, "✅")
	}
	log.Printf("[%s] Searching for \"%s\"", activeGuild.Name, query)
	botMessage, _ := s.ChannelMessageSend(m.ChannelID, fmt.Sprintf(":mag: Searching for `%s`...", query))
	media, err := youtubeService.SearchAndDownload(query)
	if err != nil {
		log.Printf("[%s] Unable to find video for query \"%s\": %s", activeGuild.Name, query, err.Error())
		_, _ = s.ChannelMessageSend(m.ChannelID, fmt.Sprintf("Unable to find video for query `%s`: %s", query, err.Error()))
		return
	}
	log.Printf("[%s] Successfully searched for and extracted audio from video with title \"%s\" to \"%s\"", activeGuild.Name, media.Title, media.FilePath)
	botMessage, _ = s.ChannelMessageEdit(botMessage.ChannelID, botMessage.ID, fmt.Sprintf(":white_check_mark: Found matching video titled `%s`!", media.Title))
	go func(s *discordgo.Session, m *discordgo.Message) {
		time.Sleep(5 * time.Second)
		_ = s.ChannelMessageDelete(botMessage.ChannelID, botMessage.ID)
	}(s, botMessage)
	// Add song to guild queue
	createNewWorker := false
	if !activeGuild.IsStreaming() {
		log.Printf("[%s] Preparing for streaming", activeGuild.Name)
		activeGuild.PrepareForStreaming(MaximumQueueSize)
		// If the channel was nil, it means that there was no worker
		createNewWorker = true
	}
	activeGuild.EnqueueMedia(media)
	log.Printf("[%s] Added media with title \"%s\" to queue at position %d", activeGuild.Name, media.Title, activeGuild.MediaQueueSize())
	_, _ = s.ChannelMessageSendEmbed(m.ChannelID, &discordgo.MessageEmbed{
		URL:         media.URL,
		Title:       media.Title,
		Description: fmt.Sprintf("Position in queue: %d", activeGuild.MediaQueueSize()),
		Thumbnail: &discordgo.MessageEmbedThumbnail{
			URL: media.Thumbnail,
		},
	})
	if createNewWorker {
		log.Printf("[%s] Starting worker", activeGuild.Name)
		go func() {
			err = worker(s, activeGuild, m.GuildID, voiceChannelId)

			if err != nil {
				log.Printf("[%s] Failed to start worker: %s", activeGuild.Name, err.Error())
				_, _ = s.ChannelMessageSend(m.ChannelID, fmt.Sprintf("❌ Unable to start voice worker: %s", err.Error()))
				_ = os.Remove(media.FilePath)
				return
			}
		}()
	}
}

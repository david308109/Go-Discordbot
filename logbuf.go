package main

import (
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"time"
)

// logEntry 是設定頁上顯示的一行 log。
type logEntry struct {
	Seq  int64  `json:"seq"`
	Time string `json:"time"`
	Text string `json:"text"`
}

// logBuffer 是一個固定大小的環狀緩衝區，保留最近的 log 供設定頁讀取。
// 每一行有單調遞增的 Seq，前端只要記住看過的最大 Seq 就能增量取新的，
// 不必每次重傳整份 log。
type logBuffer struct {
	mu      sync.Mutex
	entries []logEntry
	nextSeq int64
	maxLine int
	partial string
}

func newLogBuffer(maxLine int) *logBuffer {
	return &logBuffer{maxLine: maxLine, nextSeq: 1}
}

// Write 讓 logBuffer 可以當成 io.Writer 掛到 log 套件上。
func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	// log 套件通常一次寫一整行，但不保證；累積到換行才切一筆
	b.partial += string(p)
	for {
		idx := strings.IndexByte(b.partial, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimRight(b.partial[:idx], "\r")
		b.partial = b.partial[idx+1:]
		b.appendLocked(line)
	}
	return len(p), nil
}

// stripLogPrefix 去掉 log 套件自己加的 "2006/01/02 15:04:05 " 前綴。
// 設定頁已經自己顯示時間，不去掉會變成雙重時間戳。
func stripLogPrefix(line string) string {
	const n = len("2006/01/02 15:04:05 ")
	if len(line) < n {
		return line
	}
	if line[4] == '/' && line[7] == '/' && line[10] == ' ' &&
		line[13] == ':' && line[16] == ':' && line[19] == ' ' {
		return line[n:]
	}
	return line
}

func (b *logBuffer) appendLocked(line string) {
	b.entries = append(b.entries, logEntry{
		Seq:  b.nextSeq,
		Time: time.Now().Format("15:04:05"),
		Text: stripLogPrefix(line),
	})
	b.nextSeq++
	if len(b.entries) > b.maxLine {
		// 保留最後 maxLine 筆，複製到新 slice 避免底層陣列無限成長
		keep := make([]logEntry, b.maxLine)
		copy(keep, b.entries[len(b.entries)-b.maxLine:])
		b.entries = keep
	}
}

// Add 直接寫入一行（本程式自己要告知使用者的訊息走這裡，
// 不經過 log 套件就不會重複印到 stderr）。
func (b *logBuffer) Add(line string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.appendLocked(line)
}

// Since 回傳 Seq 大於 after 的所有行，以及目前的最大 Seq。
func (b *logBuffer) Since(after int64) ([]logEntry, int64) {
	b.mu.Lock()
	defer b.mu.Unlock()

	out := make([]logEntry, 0, len(b.entries))
	for _, e := range b.entries {
		if e.Seq > after {
			out = append(out, e)
		}
	}
	return out, b.nextSeq - 1
}

// logs 是全域的 log 緩衝區。
var logs = newLogBuffer(500)

// installLogCapture 讓 log 套件同時寫到 stderr 與緩衝區。
// 保留 stderr 是為了 -headless 模式與從終端機執行時還看得到輸出。
func installLogCapture() {
	log.SetOutput(io.MultiWriter(os.Stderr, logs))
}

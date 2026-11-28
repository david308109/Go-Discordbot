//go:build windows

package main

import (
	"fmt"
	"log"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")

	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware            = user32.NewProc("SetProcessDPIAware")
	procSystemParametersInfo          = user32.NewProc("SystemParametersInfoW")
	procGetDpiForSystem               = user32.NewProc("GetDpiForSystem")
	procGetWindowRect                 = user32.NewProc("GetWindowRect")
	procIsIconic                      = user32.NewProc("IsIconic")
)

type rect struct {
	Left, Top, Right, Bottom int32
}

// setDPIAware 告訴 Windows 這個程式會自己處理高 DPI。
//
// 不做這件事的話，在縮放不是 100% 的螢幕上，Windows 會把視窗以
// 邏輯解析度畫好再點陣拉伸到實際解析度，結果就是字體模糊。
// go-webview2 不處理這件事，所以要自己來，而且必須在建立任何視窗之前。
//
// 三種 API 依 Windows 版本由新到舊嘗試，不需要嵌入 manifest 檔。
func setDPIAware() {
	// Windows 10 1703+：每個螢幕各自感知，拖到不同縮放的螢幕也會重算
	if procSetProcessDpiAwarenessContext.Find() == nil {
		// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = (HANDLE)-4
		const perMonitorV2 = ^uintptr(3)
		if ret, _, _ := procSetProcessDpiAwarenessContext.Call(perMonitorV2); ret != 0 {
			return
		}
	}

	// Windows 8.1+：回傳 HRESULT，S_OK 是 0
	if p := windows.NewLazySystemDLL("shcore.dll").NewProc("SetProcessDpiAwareness"); p.Find() == nil {
		const processPerMonitorDPIAware = 2
		if ret, _, _ := p.Call(processPerMonitorDPIAware); ret == 0 {
			return
		}
	}

	// Vista+：只有「整個系統一個 DPI」的粗略模式，但比完全不設好
	if procSetProcessDPIAware.Find() == nil {
		procSetProcessDPIAware.Call()
	}
}

// workArea 回傳主螢幕扣掉工作列之後的可用區域大小（實體像素）。
func workArea() (int, int, bool) {
	const spiGetWorkArea = 0x0030
	var r rect
	if procSystemParametersInfo.Find() != nil {
		return 0, 0, false
	}
	ret, _, _ := procSystemParametersInfo.Call(
		spiGetWorkArea, 0, uintptr(unsafe.Pointer(&r)), 0)
	if ret == 0 {
		return 0, 0, false
	}
	w := int(r.Right - r.Left)
	h := int(r.Bottom - r.Top)
	if w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

// dpiScale 回傳系統的縮放倍率，例如 125% 會得到 1.25。
func dpiScale() float64 {
	if procGetDpiForSystem.Find() == nil {
		if dpi, _, _ := procGetDpiForSystem.Call(); dpi > 0 {
			return float64(dpi) / 96.0
		}
	}
	return 1.0
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// initialWindowSize 決定視窗要開多大（實體像素）。
//
// 設定裡存有上次的尺寸就用它，否則依螢幕與 DPI 算一個合適的大小：
// 設定頁的內容大約需要 900x720 CSS 像素才不會擠，而 DPI-aware 之後
// CSS 像素會被乘上縮放倍率，所以要換算成實體像素。
// 最後一律夾在螢幕工作區之內，避免視窗比螢幕還大或跑到看不見的地方。
func initialWindowSize() (int, int) {
	const (
		wantCSSWidth  = 900
		wantCSSHeight = 720
		minWidth      = 700
		minHeight     = 520
	)

	workW, workH, ok := workArea()
	if !ok {
		// 問不到就用一個保守值，後面的夾擠邏輯仍然成立
		workW, workH = 1280, 800
	}

	// 不要佔滿整個工作區，留點邊
	maxW := workW * 92 / 100
	maxH := workH * 92 / 100

	cfg := getConfig()
	if cfg.WindowWidth > 0 && cfg.WindowHeight > 0 {
		// 使用者自己調過的尺寸：照用，但仍不能超出目前螢幕
		// （例如上次接了大螢幕，這次只有筆電螢幕）
		return clampInt(cfg.WindowWidth, minWidth, maxW),
			clampInt(cfg.WindowHeight, minHeight, maxH)
	}

	scale := dpiScale()
	w := int(float64(wantCSSWidth) * scale)
	h := int(float64(wantCSSHeight) * scale)
	return clampInt(w, minWidth, maxW), clampInt(h, minHeight, maxH)
}

// sizeTracker 在視窗存活期間持續記錄它的大小。
//
// go-webview2 沒有提供視窗事件，而 Run() 返回時視窗已經銷毀、
// 問不到尺寸了，所以改成定期取樣，關閉後存最後一次的有效值。
type sizeTracker struct {
	mu   sync.Mutex
	w, h int
}

func (t *sizeTracker) set(w, h int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.w, t.h = w, h
}

func (t *sizeTracker) get() (int, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.w, t.h
}

func (t *sizeTracker) run(hwnd uintptr, stop <-chan struct{}) {
	ticker := time.NewTicker(700 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			// 最小化時 GetWindowRect 會回傳 -32000 這種無意義的值
			if procIsIconic.Find() == nil {
				if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
					continue
				}
			}
			var r rect
			ret, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
			if ret == 0 {
				continue
			}
			w := int(r.Right - r.Left)
			h := int(r.Bottom - r.Top)
			if w > 200 && h > 200 {
				t.set(w, h)
			}
		}
	}
}

// openAppWindow 開一個原生視窗來顯示設定頁。
//
// 用的是 Windows 內建的 WebView2：頁面內容跟瀏覽器版完全一樣，
// 但有自己的視窗、自己的工作列項目，沒有網址列與分頁。
// go-webview2 是純 Go 的（透過 syscall 載入 WebView2），
// 所以不需要 CGO，也不影響單一 exe 的建置方式。
//
// 這個函式會一直執行到使用者關閉視窗才返回。
func openAppWindow(url, title string) error {
	// GUI 的訊息迴圈必須固定在同一個 OS 執行緒上
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// 必須在建立視窗之前
	setDPIAware()

	width, height := initialWindowSize()

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		// DataPath 留空會用預設位置存 WebView2 的快取
		AutoFocus: true,
		WindowOptions: webview2.WindowOptions{
			Title:  title,
			Width:  uint(width),
			Height: uint(height),
			Center: true,
		},
	})
	if w == nil {
		// 幾乎只會發生在沒有 WebView2 執行環境的機器上（舊版 Windows 10）
		return fmt.Errorf("無法建立 WebView2 視窗，這台電腦可能沒有安裝 WebView2 執行環境")
	}
	defer w.Destroy()

	// 視窗至少要能縮到這麼小還看得到內容
	w.SetSize(700, 520, webview2.HintMin)

	tracker := &sizeTracker{w: width, h: height}
	stop := make(chan struct{})
	if hwnd := uintptr(w.Window()); hwnd != 0 {
		go tracker.run(hwnd, stop)
	}

	w.Navigate(url)
	w.Run()

	close(stop)
	rememberWindowSize(tracker.get())
	return nil
}

// rememberWindowSize 把視窗最後的大小寫回設定，讓下次開啟沿用。
func rememberWindowSize(w, h int) {
	if w <= 0 || h <= 0 {
		return
	}
	cfg := getConfig()
	if cfg.WindowWidth == w && cfg.WindowHeight == h {
		return
	}
	cfg.WindowWidth = w
	cfg.WindowHeight = h
	if err := cfg.Save(); err != nil {
		// 存不起來不影響這次使用，只是下次不會記得
		log.Printf("記住視窗大小失敗: %v", err)
		return
	}
	setConfig(&cfg)
}

package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// depSpec 描述一個本程式需要的外部執行檔。
//
// 三者都是被「裸名」從 PATH 尋找的（ffmpeg 與 edge-tts-go 用
// exec.Command，yt-dlp 用 exec.LookPath），而且前兩者的查找發生在
// 相依 library 內部，我們改不了。所以下載到 bin/ 之後，唯一能讓它們
// 被找到的方式就是把 bin/ 插進 PATH。
type depSpec struct {
	Key      string // 內部識別用
	Exe      string // 要在 PATH 裡找的名字（不含 .exe）
	Desc     string
	Required bool
	Repo     string                 // GitHub owner/repo
	Match    func(name string) bool // 從 release assets 裡挑出要下載的檔案
	Extract  string                 // raw | zip | targz
	Member   func(name string) bool // 壓縮檔內要取出的那個檔
	SizeHint string
}

func depSpecs() []depSpec {
	return []depSpec{
		{
			Key:      "ffmpeg",
			Exe:      "ffmpeg",
			Desc:     "音訊轉檔與串流（播放音樂必須）",
			Required: true,
			Repo:     "GyanD/codexffmpeg",
			Match:    func(n string) bool { return strings.HasSuffix(n, "essentials_build.zip") },
			Extract:  "zip",
			Member:   func(n string) bool { return strings.HasSuffix(strings.ToLower(n), "/bin/ffmpeg.exe") },
			SizeHint: "約 119 MB",
		},
		{
			Key:      "yt-dlp",
			Exe:      "yt-dlp",
			Desc:     "YouTube 搜尋與下載（播放音樂必須）",
			Required: true,
			Repo:     "yt-dlp/yt-dlp",
			Match:    func(n string) bool { return strings.EqualFold(n, "yt-dlp.exe") },
			Extract:  "raw",
			SizeHint: "約 24 MB",
		},
		{
			Key:      "edge-tts-go",
			Exe:      "edge-tts-go",
			Desc:     "文字轉語音（只有 AI 聊天的語音回覆需要）",
			Required: false,
			Repo:     "wujunwei928/edge-tts-go",
			Match: func(n string) bool {
				return strings.Contains(n, "windows-amd64") && strings.HasSuffix(n, ".tar.gz")
			},
			Extract: "targz",
			Member: func(n string) bool {
				base := strings.ToLower(path.Base(n))
				return base == "edge-tts-go.exe" || base == "edge-tts-go"
			},
			SizeHint: "約 7 MB",
		},
	}
}

// binDir 是一鍵下載的存放位置。
func binDir() string {
	return filepath.Join(appDir(), "bin")
}

func exeName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// prependBinToPath 把 bin/ 插到 PATH 最前面。
// 必須在任何 exec.LookPath / exec.Command 之前呼叫。
func prependBinToPath() {
	dir := binDir()
	current := os.Getenv("PATH")
	if current == "" {
		os.Setenv("PATH", dir)
		return
	}
	sep := string(os.PathListSeparator)
	if current == dir || strings.HasPrefix(current, dir+sep) {
		return
	}
	os.Setenv("PATH", dir+sep+current)
}

// depStatus 是傳給設定頁的單一相依套件狀態。
type depStatus struct {
	Key      string `json:"key"`
	Exe      string `json:"exe"`
	Desc     string `json:"desc"`
	Required bool   `json:"required"`
	Found    bool   `json:"found"`
	Path     string `json:"path"`
	Local    bool   `json:"local"`
	SizeHint string `json:"size_hint"`
	Source   string `json:"source"`
}

// checkDeps 回報每個相依套件找不找得到，以及是本程式下載的還是系統原有的。
func checkDeps() []depStatus {
	bin := binDir()
	specs := depSpecs()
	out := make([]depStatus, 0, len(specs))
	for _, spec := range specs {
		st := depStatus{
			Key:      spec.Key,
			Exe:      spec.Exe,
			Desc:     spec.Desc,
			Required: spec.Required,
			SizeHint: spec.SizeHint,
			Source:   "github.com/" + spec.Repo,
		}
		if p, err := exec.LookPath(spec.Exe); err == nil {
			if abs, absErr := filepath.Abs(p); absErr == nil {
				p = abs
			}
			st.Found = true
			st.Path = p
			st.Local = strings.HasPrefix(strings.ToLower(p), strings.ToLower(bin))
		}
		out = append(out, st)
	}
	return out
}

// ---------- 下載工作狀態 ----------

type depJob struct {
	Key     string `json:"key"`
	Status  string `json:"status"` // running | done | error
	Percent int    `json:"percent"`
	Message string `json:"message"`
}

var (
	jobsMu sync.Mutex
	jobs   = map[string]*depJob{}
)

func jobSnapshot() map[string]depJob {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	out := make(map[string]depJob, len(jobs))
	for k, v := range jobs {
		out[k] = *v
	}
	return out
}

func jobSet(key, status, msg string, percent int) {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	jobs[key] = &depJob{Key: key, Status: status, Message: msg, Percent: percent}
}

func jobRunning(key string) bool {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	j, ok := jobs[key]
	return ok && j.Status == "running"
}

// StartDepDownload 在背景下載並安裝一個相依套件。
func StartDepDownload(key string) error {
	var spec *depSpec
	for _, s := range depSpecs() {
		if s.Key == key {
			found := s
			spec = &found
			break
		}
	}
	if spec == nil {
		return fmt.Errorf("未知的套件: %s", key)
	}
	if runtime.GOOS != "windows" {
		return fmt.Errorf("一鍵下載目前只支援 Windows；請自行安裝 %s 並確認它在 PATH 中", spec.Exe)
	}
	if jobRunning(key) {
		return fmt.Errorf("%s 正在下載中", spec.Exe)
	}

	jobSet(key, "running", "準備中…", 0)
	go func(s depSpec) {
		if err := installDep(s); err != nil {
			jobSet(s.Key, "error", err.Error(), 0)
			logs.Add(fmt.Sprintf("下載 %s 失敗: %v", s.Exe, err))
			return
		}
		jobSet(s.Key, "done", "安裝完成", 100)
		logs.Add(fmt.Sprintf("%s 已安裝到 %s", s.Exe, binDir()))
	}(*spec)
	return nil
}

// ---------- GitHub release 查詢 ----------

type ghAsset struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"` // 形如 sha256:abc…，GitHub 不一定提供
	URL    string `json:"browser_download_url"`
}

type ghRelease struct {
	TagName string    `json:"tag_name"`
	Assets  []ghAsset `json:"assets"`
}

var httpClient = &http.Client{Timeout: 30 * time.Minute}

// newRequest 建立一個限定 GitHub 網域的 https 請求。
// 下載網址來自 release API 的回應，所以要擋住被導去其他主機的可能。
func newRequest(method, rawURL string) (*http.Request, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("網址無法解析: %w", err)
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("拒絕非 https 的網址: %s", rawURL)
	}
	host := strings.ToLower(u.Hostname())
	if host != "github.com" && host != "api.github.com" && !strings.HasSuffix(host, ".githubusercontent.com") {
		return nil, fmt.Errorf("拒絕非 GitHub 網域的下載來源: %s", host)
	}
	req, err := http.NewRequest(method, rawURL, nil)
	if err != nil {
		return nil, err
	}
	// 通用名稱，不帶任何可識別本機或使用者的資訊
	req.Header.Set("User-Agent", "go-discordbot-setup")
	return req, nil
}

func fetchLatestRelease(repo string) (*ghRelease, error) {
	req, err := newRequest(http.MethodGet, "https://api.github.com/repos/"+repo+"/releases/latest")
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("查詢 %s 的最新版本失敗: %w", repo, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("查詢 %s 的最新版本失敗: HTTP %d", repo, resp.StatusCode)
	}

	var rel ghRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rel); err != nil {
		return nil, fmt.Errorf("解析 %s 的版本資訊失敗: %w", repo, err)
	}
	return &rel, nil
}

// ---------- 下載與安裝 ----------

func installDep(spec depSpec) error {
	jobSet(spec.Key, "running", "查詢最新版本…", 0)
	rel, err := fetchLatestRelease(spec.Repo)
	if err != nil {
		return err
	}

	var asset *ghAsset
	for i := range rel.Assets {
		if spec.Match(rel.Assets[i].Name) {
			asset = &rel.Assets[i]
			break
		}
	}
	if asset == nil {
		return fmt.Errorf("%s 的 %s 版裡找不到適用於 Windows 的檔案", spec.Repo, rel.TagName)
	}

	if err := os.MkdirAll(binDir(), 0o755); err != nil {
		return fmt.Errorf("建立 %s 失敗: %w", binDir(), err)
	}

	tmpFile, err := os.CreateTemp(binDir(), "download-*.part")
	if err != nil {
		return fmt.Errorf("建立暫存檔失敗: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() {
		tmpFile.Close()
		os.Remove(tmpPath)
	}()

	jobSet(spec.Key, "running", fmt.Sprintf("下載 %s（%s）…", asset.Name, rel.TagName), 0)
	sum, err := downloadTo(tmpFile, asset, spec.Key)
	if err != nil {
		return err
	}

	// GitHub 有給 sha256 就驗，確認下載到的位元組跟它公布的一致
	if want, ok := parseSHA256(asset.Digest); ok {
		if !strings.EqualFold(sum, want) {
			return fmt.Errorf("檔案校驗失敗：sha256 不符（預期 %s，實際 %s）", want, sum)
		}
		logs.Add(fmt.Sprintf("%s：sha256 校驗通過", asset.Name))
	} else {
		logs.Add(fmt.Sprintf("%s：GitHub 未提供 sha256，略過校驗", asset.Name))
	}

	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("關閉暫存檔失敗: %w", err)
	}

	jobSet(spec.Key, "running", "解壓縮與安裝…", 100)
	target := filepath.Join(binDir(), exeName(spec.Exe))

	switch spec.Extract {
	case "raw":
		err = replaceExe(tmpPath, target)
	case "zip":
		err = installFromZip(tmpPath, target, spec.Member)
	case "targz":
		err = installFromTarGz(tmpPath, target, spec.Member)
	default:
		err = fmt.Errorf("未知的解壓方式: %s", spec.Extract)
	}
	if err != nil {
		return err
	}

	// 安裝完確認真的找得到了
	prependBinToPath()
	if _, lookErr := exec.LookPath(spec.Exe); lookErr != nil {
		return fmt.Errorf("已寫入 %s，但 PATH 中仍找不到 %s: %w", target, spec.Exe, lookErr)
	}
	return nil
}

func parseSHA256(digest string) (string, bool) {
	const prefix = "sha256:"
	if !strings.HasPrefix(digest, prefix) {
		return "", false
	}
	v := strings.TrimPrefix(digest, prefix)
	if len(v) != 64 {
		return "", false
	}
	return v, true
}

// downloadTo 把 asset 寫進 dst，邊寫邊回報進度，並回傳內容的 sha256。
func downloadTo(dst io.Writer, asset *ghAsset, jobKey string) (string, error) {
	req, err := newRequest(http.MethodGet, asset.URL)
	if err != nil {
		return "", err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("下載 %s 失敗: %w", asset.Name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下載 %s 失敗: HTTP %d", asset.Name, resp.StatusCode)
	}

	total := asset.Size
	if total <= 0 {
		total = resp.ContentLength
	}

	hasher := sha256.New()
	counter := &progressWriter{total: total, jobKey: jobKey, name: asset.Name}

	if _, err := io.Copy(io.MultiWriter(dst, hasher, counter), resp.Body); err != nil {
		return "", fmt.Errorf("下載 %s 中斷: %w", asset.Name, err)
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// progressWriter 只負責數位元組並更新工作狀態。
type progressWriter struct {
	written    int64
	total      int64
	jobKey     string
	name       string
	lastReport time.Time
}

func (p *progressWriter) Write(b []byte) (int, error) {
	p.written += int64(len(b))
	// 限制更新頻率，不然每個區塊都去搶一次鎖
	if time.Since(p.lastReport) < 300*time.Millisecond {
		return len(b), nil
	}
	p.lastReport = time.Now()

	percent := 0
	msg := fmt.Sprintf("下載 %s… %.1f MB", p.name, float64(p.written)/(1<<20))
	if p.total > 0 {
		percent = int(p.written * 100 / p.total)
		if percent > 100 {
			percent = 100
		}
		msg = fmt.Sprintf("下載 %s… %.1f / %.1f MB",
			p.name, float64(p.written)/(1<<20), float64(p.total)/(1<<20))
	}
	jobSet(p.jobKey, "running", msg, percent)
	return len(b), nil
}

// replaceExe 把 src 搬到 target。
// Windows 上正在執行的檔案無法覆蓋，所以 rename 失敗要給看得懂的提示。
func replaceExe(src, target string) error {
	os.Remove(target)
	if err := os.Rename(src, target); err != nil {
		return fmt.Errorf("寫入 %s 失敗（若 Bot 正在執行，請先停止再試）: %w", target, err)
	}
	return os.Chmod(target, 0o755)
}

func installFromZip(tmpPath, target string, member func(string) bool) error {
	zr, err := zip.OpenReader(tmpPath)
	if err != nil {
		return fmt.Errorf("開啟 zip 失敗: %w", err)
	}
	defer zr.Close()

	for _, f := range zr.File {
		name := strings.ReplaceAll(f.Name, "\\", "/")
		if !member(name) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("讀取 zip 內的 %s 失敗: %w", f.Name, err)
		}
		defer rc.Close()
		return writeExtracted(rc, target)
	}
	return fmt.Errorf("zip 裡找不到需要的執行檔")
}

func installFromTarGz(tmpPath, target string, member func(string) bool) error {
	f, err := os.Open(tmpPath)
	if err != nil {
		return fmt.Errorf("開啟下載檔失敗: %w", err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("解開 gzip 失敗: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("讀取 tar 失敗: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := strings.ReplaceAll(hdr.Name, "\\", "/")
		if !member(name) {
			continue
		}
		return writeExtracted(tr, target)
	}
	return fmt.Errorf("壓縮檔裡找不到需要的執行檔")
}

// writeExtracted 先寫到暫存檔再置換，避免解壓到一半就蓋掉舊的可用檔案。
func writeExtracted(r io.Reader, target string) error {
	tmp, err := os.CreateTemp(filepath.Dir(target), "extract-*.part")
	if err != nil {
		return fmt.Errorf("建立暫存檔失敗: %w", err)
	}
	tmpPath := tmp.Name()

	// 壓縮檔來自網路，限制解出的大小，避免被超大壓縮比塞爆磁碟
	const maxSize = 512 << 20
	written, err := io.Copy(tmp, io.LimitReader(r, maxSize+1))
	if err == nil && written > maxSize {
		err = fmt.Errorf("解出的檔案超過 %d MB，已中止", maxSize>>20)
	}
	if err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("解壓縮失敗: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("關閉暫存檔失敗: %w", err)
	}

	if err := replaceExe(tmpPath, target); err != nil {
		os.Remove(tmpPath)
		return err
	}
	return nil
}

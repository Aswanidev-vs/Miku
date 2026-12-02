package update

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Config struct {
	CurrentVersion string
	RepoOwner      string
	RepoName       string
}

type UpdateService struct {
	config     Config
	httpClient *http.Client
	apiBaseURL string
	cachePath  string

	// Check state is separate from download state so a slow network request
	// cannot block progress polling or download cancellation paths.
	checkMu          sync.Mutex
	cachedUpdate     *UpdateInfo
	cachedAt         time.Time
	etag             string
	rateLimitedUntil time.Time
	forcedCheckedAt  time.Time

	// Download progress tracking
	downloadProgress int64
	downloadTotal    int64
	downloadActive   bool
	mu               sync.Mutex

	// Integrity tracking for the most recent update flow. expectedSHA256 is
	// populated by CheckForUpdate when a checksum sidecar is published;
	// downloadedSHA256 is computed during DownloadUpdate.
	expectedSHA256   string
	downloadedSHA256 string
}

const forcedUpdateCooldown = 30 * time.Second

type updateCheckCache struct {
	Info             *UpdateInfo `json:"info"`
	ETag             string      `json:"etag,omitempty"`
	CheckedAt        time.Time   `json:"checkedAt"`
	RateLimitedUntil time.Time   `json:"rateLimitedUntil,omitempty"`
	ForcedCheckedAt  time.Time   `json:"forcedCheckedAt,omitempty"`
}

type GitHubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
	ContentType        string `json:"content_type"`
}

type GitHubRelease struct {
	TagName    string        `json:"tag_name"`
	Name       string        `json:"name"`
	Prerelease bool          `json:"prerelease"`
	Draft      bool          `json:"draft"`
	Assets     []GitHubAsset `json:"assets"`
}

type UpdateInfo struct {
	Available   bool   `json:"available"`
	CurrentVer  string `json:"currentVersion"`
	LatestVer   string `json:"latestVersion"`
	DownloadURL string `json:"downloadUrl"`
	AssetName   string `json:"assetName"`
	AssetSize   int64  `json:"assetSize"`
	ReleaseName string `json:"releaseName"`
	// SHA256 is the expected hex-encoded SHA-256 of the download asset, when
	// a checksum sidecar is published alongside it. Empty means "unverified".
	SHA256 string `json:"sha256"`
}

func NewUpdateService(config Config) (*UpdateService, error) {
	service := &UpdateService{
		config: config,
		httpClient: &http.Client{
			Timeout: 60 * time.Second,
		},
		cachePath: updateCheckCachePath(config),
	}
	service.loadUpdateCheckCache()
	return service, nil
}

func (s *UpdateService) GetCurrentVersion() string {
	return s.config.CurrentVersion
}

func (s *UpdateService) GetDownloadProgress() (downloaded int64, total int64, active bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.downloadProgress, s.downloadTotal, s.downloadActive
}

func (s *UpdateService) CheckForUpdate() (*UpdateInfo, error) {
	return s.checkForUpdate(false)
}

// ForceCheckForUpdate performs an immediate conditional request for an
// explicit user request, while still using the saved ETag and respecting all
// safety windows.
func (s *UpdateService) ForceCheckForUpdate() (*UpdateInfo, error) {
	return s.checkForUpdate(true)
}

func (s *UpdateService) checkForUpdate(force bool) (*UpdateInfo, error) {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()

	now := time.Now()
	s.mu.Lock()
	if s.rateLimitedUntil.After(now) {
		until := s.rateLimitedUntil
		s.mu.Unlock()
		return nil, githubRateLimitError(until)
	}
	if force && !s.forcedCheckedAt.IsZero() && now.Before(s.forcedCheckedAt.Add(forcedUpdateCooldown)) {
		until := s.forcedCheckedAt.Add(forcedUpdateCooldown)
		s.mu.Unlock()
		return nil, githubUpdateCooldownError(until)
	}
	etag := s.etag
	if force {
		s.forcedCheckedAt = now
	}
	s.mu.Unlock()
	if force {
		s.saveUpdateCheckCache()
	}

	baseURL := strings.TrimRight(s.apiBaseURL, "/")
	if baseURL == "" {
		baseURL = "https://api.github.com"
	}
	url := fmt.Sprintf(
		"%s/repos/%s/%s/releases?per_page=100",
		baseURL,
		s.config.RepoOwner, s.config.RepoName,
	)

	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("network error: %w", err)
	}
	defer resp.Body.Close()

	if isGitHubRateLimited(resp) {
		until := githubRateLimitUntil(resp, now)
		s.mu.Lock()
		s.rateLimitedUntil = until
		s.mu.Unlock()
		s.saveUpdateCheckCache()
		return nil, githubRateLimitError(until)
	}

	if resp.StatusCode == http.StatusNotModified {
		s.mu.Lock()
		info := cloneUpdateInfo(s.cachedUpdate)
		if info != nil {
			info.CurrentVer = s.config.CurrentVersion
			info.Available = info.LatestVer != "" && CompareVersions(info.LatestVer, s.config.CurrentVersion) > 0
			s.cachedUpdate = cloneUpdateInfo(info)
			s.expectedSHA256 = info.SHA256
			s.cachedAt = now
			s.rateLimitedUntil = time.Time{}
			if responseETag := strings.TrimSpace(resp.Header.Get("ETag")); responseETag != "" {
				s.etag = responseETag
			}
		}
		s.mu.Unlock()
		if info == nil {
			return nil, fmt.Errorf("GitHub returned 304 without a cached release check")
		}
		s.saveUpdateCheckCache()
		return info, nil
	}

	if resp.StatusCode == http.StatusNotFound {
		return s.cacheUpdateCheck(&UpdateInfo{
			Available:  false,
			CurrentVer: s.config.CurrentVersion,
		}, resp.Header.Get("ETag"), now), nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API returned %d", resp.StatusCode)
	}

	var releases []GitHubRelease
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		return nil, fmt.Errorf("failed to parse release: %w", err)
	}
	release := selectUpdateRelease(releases, s.config.CurrentVersion)

	info := &UpdateInfo{
		Available:  false,
		CurrentVer: s.config.CurrentVersion,
	}
	if release == nil {
		return s.cacheUpdateCheck(info, resp.Header.Get("ETag"), now), nil
	}
	info.LatestVer = release.TagName
	info.ReleaseName = release.Name

	if CompareVersions(release.TagName, s.config.CurrentVersion) > 0 {
		info.Available = true

		selectedAsset := selectUpdateAsset(release.Assets, runtime.GOOS)
		if selectedAsset != nil {
			info.DownloadURL = selectedAsset.BrowserDownloadURL
			info.AssetName = selectedAsset.Name
			info.AssetSize = selectedAsset.Size
		}

		// Best-effort: look for a published checksum sidecar and fetch the
		// expected SHA-256 for the selected asset. Missing sidecar keeps the
		// flow working (verification is skipped), so existing releases without
		// checksums are not broken.
		if selectedAsset != nil {
			if hash := s.fetchExpectedSHA256(release.Assets, selectedAsset.Name); hash != "" {
				info.SHA256 = hash
				s.mu.Lock()
				s.expectedSHA256 = hash
				s.mu.Unlock()
			}
		}
	}

	return s.cacheUpdateCheck(info, resp.Header.Get("ETag"), now), nil
}

func cloneUpdateInfo(info *UpdateInfo) *UpdateInfo {
	if info == nil {
		return nil
	}
	copy := *info
	return &copy
}

func (s *UpdateService) cacheUpdateCheck(info *UpdateInfo, etag string, checkedAt time.Time) *UpdateInfo {
	s.mu.Lock()
	s.cachedUpdate = cloneUpdateInfo(info)
	s.cachedAt = checkedAt
	s.etag = strings.TrimSpace(etag)
	s.rateLimitedUntil = time.Time{}
	s.expectedSHA256 = info.SHA256
	cached := cloneUpdateInfo(s.cachedUpdate)
	s.mu.Unlock()
	s.saveUpdateCheckCache()
	return cached
}

func updateCheckCachePath(config Config) string {
	owner := strings.NewReplacer("/", "-", "\\", "-", " ", "-").Replace(config.RepoOwner)
	repo := strings.NewReplacer("/", "-", "\\", "-", " ", "-").Replace(config.RepoName)
	return filepath.Join(filepath.Dir(GetDownloadDir()), fmt.Sprintf("update-check-%s-%s.json", owner, repo))
}

func (s *UpdateService) loadUpdateCheckCache() {
	if s.cachePath == "" {
		return
	}
	data, err := os.ReadFile(s.cachePath)
	if err != nil {
		return
	}
	var cached updateCheckCache
	if err := json.Unmarshal(data, &cached); err != nil ||
		(cached.Info == nil && cached.RateLimitedUntil.IsZero()) {
		return
	}
	s.mu.Lock()
	s.cachedUpdate = cloneUpdateInfo(cached.Info)
	s.cachedAt = cached.CheckedAt
	s.etag = strings.TrimSpace(cached.ETag)
	s.rateLimitedUntil = cached.RateLimitedUntil
	s.forcedCheckedAt = cached.ForcedCheckedAt
	if cached.Info != nil {
		s.expectedSHA256 = cached.Info.SHA256
	}
	s.mu.Unlock()
}

func (s *UpdateService) saveUpdateCheckCache() {
	if s.cachePath == "" {
		return
	}
	s.mu.Lock()
	cached := updateCheckCache{
		Info:             cloneUpdateInfo(s.cachedUpdate),
		ETag:             s.etag,
		CheckedAt:        s.cachedAt,
		RateLimitedUntil: s.rateLimitedUntil,
		ForcedCheckedAt:  s.forcedCheckedAt,
	}
	s.mu.Unlock()
	if cached.Info == nil && cached.RateLimitedUntil.IsZero() && cached.ForcedCheckedAt.IsZero() {
		return
	}

	if err := os.MkdirAll(filepath.Dir(s.cachePath), 0700); err != nil {
		return
	}
	data, err := json.Marshal(cached)
	if err != nil {
		return
	}
	if err := os.WriteFile(s.cachePath, data, 0600); err != nil {
		return
	}
	_ = os.Chmod(s.cachePath, 0600)
}

func isGitHubRateLimited(resp *http.Response) bool {
	if resp.StatusCode == http.StatusTooManyRequests {
		return true
	}
	return resp.StatusCode == http.StatusForbidden &&
		(resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "")
}

func githubRateLimitUntil(resp *http.Response, now time.Time) time.Time {
	if retryAfter := strings.TrimSpace(resp.Header.Get("Retry-After")); retryAfter != "" {
		if seconds, err := strconv.Atoi(retryAfter); err == nil && seconds > 0 {
			return now.Add(time.Duration(seconds) * time.Second)
		}
		if retryAt, err := http.ParseTime(retryAfter); err == nil && retryAt.After(now) {
			return retryAt
		}
	}
	if reset := strings.TrimSpace(resp.Header.Get("X-RateLimit-Reset")); reset != "" {
		if unix, err := strconv.ParseInt(reset, 10, 64); err == nil {
			resetAt := time.Unix(unix, 0)
			if resetAt.After(now) {
				return resetAt
			}
		}
	}
	return now.Add(time.Minute)
}

func githubRateLimitError(until time.Time) error {
	wait := time.Until(until).Round(time.Second)
	if wait < time.Second {
		wait = time.Second
	}
	return fmt.Errorf("GitHub update checks are rate limited; retry in %s", wait)
}

func githubUpdateCooldownError(until time.Time) error {
	wait := time.Until(until).Round(time.Second)
	if wait < time.Second {
		wait = time.Second
	}
	return fmt.Errorf("please wait %s before checking for updates again", wait)
}

func selectUpdateRelease(releases []GitHubRelease, currentVersion string) *GitHubRelease {
	allowPrereleases := isPrereleaseVersion(currentVersion)
	var selected *GitHubRelease
	for i := range releases {
		release := &releases[i]
		releaseIsPrerelease := release.Prerelease || isPrereleaseVersion(release.TagName)
		if release.Draft || (!allowPrereleases && releaseIsPrerelease) {
			continue
		}
		if selected == nil || CompareVersions(release.TagName, selected.TagName) > 0 {
			selected = release
		}
	}
	return selected
}

func isPrereleaseVersion(version string) bool {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	return strings.Contains(version, "-")
}

// updateFileExtension returns the distributable file extension supported by
// the current runtime. Releases can contain both Android and desktop assets,
// so the updater must never choose an asset for another platform.
func updateFileExtension(goos string) string {
	switch goos {
	case "android":
		return ".apk"
	case "windows":
		return ".exe"
	default:
		return ""
	}
}

func selectUpdateAsset(assets []GitHubAsset, goos string) *GitHubAsset {
	extension := updateFileExtension(goos)
	if extension == "" {
		return nil
	}

	for i := range assets {
		asset := &assets[i]
		name := strings.ToLower(asset.Name)
		if strings.HasSuffix(name, extension) && !strings.Contains(name, "unsigned") {
			return asset
		}
	}
	return nil
}

// fetchExpectedSHA256 looks for a checksum sidecar published alongside the
// release assets and returns the hex-encoded SHA-256 for assetName. It supports
// per-asset "<asset>.sha256" files as well as aggregate "SHA256SUMS"/
// "checksums.txt" files. Returns "" when no usable checksum is found.
func (s *UpdateService) fetchExpectedSHA256(assets []GitHubAsset, assetName string) string {
	lowerAsset := strings.ToLower(assetName)
	for _, a := range assets {
		name := strings.ToLower(a.Name)
		// Per-asset sidecar: "<asset>.sha256"
		if name == lowerAsset+".sha256" || name == lowerAsset+".sha256.txt" {
			if h := s.downloadText(a.BrowserDownloadURL); h != "" {
				if hash := firstToken(h); isValidSHA256(hash) {
					return hash
				}
			}
		}
		// Aggregate checksum files.
		if name == "sha256sums" || name == "sha256sums.txt" ||
			name == "checksums.txt" || name == "sha256.txt" {
			content := s.downloadText(a.BrowserDownloadURL)
			for _, line := range strings.Split(content, "\n") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					fname := strings.TrimPrefix(fields[1], "*")
					if strings.EqualFold(fname, assetName) {
						if isValidSHA256(fields[0]) {
							return fields[0]
						}
					}
				}
			}
		}
	}
	return ""
}

func (s *UpdateService) downloadText(url string) string {
	resp, err := s.httpClient.Get(url)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return ""
	}
	return string(b)
}

func firstToken(s string) string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

func isValidSHA256(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

// CompareVersions compares semantic versions, including prerelease labels.
func CompareVersions(a, b string) int {
	va, prea := parseVersion(a)
	vb, preb := parseVersion(b)
	for i := 0; i < 3; i++ {
		if va[i] != vb[i] {
			return va[i] - vb[i]
		}
	}
	if len(prea) == 0 && len(preb) == 0 {
		return 0
	}
	if len(prea) == 0 {
		return 1
	}
	if len(preb) == 0 {
		return -1
	}
	for i := 0; i < len(prea) && i < len(preb); i++ {
		if prea[i] == preb[i] {
			continue
		}
		return comparePrereleaseIdentifier(prea[i], preb[i])
	}
	if len(prea) < len(preb) {
		return -1
	}
	if len(prea) > len(preb) {
		return 1
	}
	return 0
}

func parseVersion(version string) ([3]int, []string) {
	var core [3]int
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	version = strings.SplitN(version, "+", 2)[0]
	parts := strings.SplitN(version, "-", 2)
	for i, part := range strings.Split(parts[0], ".") {
		if i >= len(core) {
			break
		}
		fmt.Sscanf(part, "%d", &core[i])
	}
	if len(parts) == 1 || parts[1] == "" {
		return core, nil
	}
	return core, strings.Split(parts[1], ".")
}

func comparePrereleaseIdentifier(a, b string) int {
	aNumber, aErr := strconv.Atoi(a)
	bNumber, bErr := strconv.Atoi(b)
	if aErr == nil && bErr == nil {
		if aNumber < bNumber {
			return -1
		}
		if aNumber > bNumber {
			return 1
		}
		return 0
	}
	if aErr == nil {
		return -1
	}
	if bErr == nil {
		return 1
	}
	if a < b {
		return -1
	}
	return 1
}

func (s *UpdateService) DownloadUpdate(downloadURL string, expectedSHA256 ...string) (string, error) {
	expected := ""
	if len(expectedSHA256) > 0 {
		expected = strings.TrimSpace(expectedSHA256[0])
	}
	if expected == "" {
		s.mu.Lock()
		expected = s.expectedSHA256
		s.mu.Unlock()
	}

	resp, err := s.httpClient.Get(downloadURL)
	if err != nil {
		return "", fmt.Errorf("download failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download returned status %d", resp.StatusCode)
	}

	tmpDir := GetDownloadDir()
	os.MkdirAll(tmpDir, 0700)

	tmpFile, err := os.CreateTemp(tmpDir, "miku-update-*"+updateFileExtension(runtime.GOOS))
	if err != nil {
		return "", fmt.Errorf("failed to create temp file: %w", err)
	}

	total := resp.ContentLength
	if total <= 0 {
		total = -1
	}

	// Track progress internally
	s.mu.Lock()
	s.downloadProgress = 0
	s.downloadTotal = total
	s.downloadActive = true
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		s.downloadActive = false
		s.mu.Unlock()
	}()

	buf := make([]byte, 64*1024) // 64KB buffer for better throughput
	var downloaded int64
	hasher := sha256.New()

	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, writeErr := tmpFile.Write(buf[:n]); writeErr != nil {
				tmpFile.Close()
				os.Remove(tmpFile.Name())
				return "", fmt.Errorf("write failed: %w", writeErr)
			}
			hasher.Write(buf[:n])
			downloaded += int64(n)
			s.mu.Lock()
			s.downloadProgress = downloaded
			s.mu.Unlock()
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			tmpFile.Close()
			os.Remove(tmpFile.Name())
			return "", fmt.Errorf("read failed: %w", readErr)
		}
	}

	tmpFile.Close()
	computed := hex.EncodeToString(hasher.Sum(nil))

	s.mu.Lock()
	s.downloadedSHA256 = computed
	s.mu.Unlock()

	// Verify integrity when an expected hash is available. On mismatch the
	// downloaded file is removed and an error is returned, so a tampered
	// payload never reaches the installer.
	if expected != "" && !strings.EqualFold(expected, computed) {
		os.Remove(tmpFile.Name())
		return "", fmt.Errorf("checksum mismatch: expected %s, got %s", expected, computed)
	}

	return tmpFile.Name(), nil
}

func GetDownloadDir() string {
	switch runtime.GOOS {
	case "android":
		candidates := []string{
			"/data/data/com.wails.app/files/miku/updates",
			"/sdcard/Android/data/com.wails.app/files/miku/updates",
		}
		for _, c := range candidates {
			if err := os.MkdirAll(c, 0700); err == nil {
				return c
			}
		}
	case "windows":
		if dir, err := os.UserCacheDir(); err == nil {
			return filepath.Join(dir, "Miku", "updates")
		}
	default:
		if dir, err := os.UserCacheDir(); err == nil {
			return filepath.Join(dir, "Miku", "updates")
		}
	}
	return filepath.Join(os.TempDir(), "miku-updates")
}

func (s *UpdateService) CleanupDownloads() {
	dir := GetDownloadDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		os.Remove(filepath.Join(dir, e.Name()))
	}
}

func (s *UpdateService) InstallUpdate(updatePath string, expectedSHA256 ...string) error {
	expected := ""
	if len(expectedSHA256) > 0 {
		expected = strings.TrimSpace(expectedSHA256[0])
	}
	if expected == "" {
		s.mu.Lock()
		expected = s.expectedSHA256
		s.mu.Unlock()
	}

	// Verify integrity of the artifact before handing it to the OS installer.
	// When an expected hash is known, enforce it; otherwise at least confirm
	// the file is non-empty and readable.
	if info, err := os.Stat(updatePath); err != nil || info.Size() == 0 {
		return fmt.Errorf("update file missing or empty: %w", err)
	}
	if expected != "" {
		computed, err := fileSHA256(updatePath)
		if err != nil {
			return fmt.Errorf("failed to hash update file: %w", err)
		}
		if !strings.EqualFold(expected, computed) {
			return fmt.Errorf("checksum mismatch before install: expected %s, got %s", expected, computed)
		}
	}

	switch runtime.GOOS {
	case "windows":
		return openFile(updatePath)
	case "darwin":
		return openFile(updatePath)
	case "linux":
		return openFile(updatePath)
	case "android":
		return installAndroidAPK(updatePath)
	default:
		return fmt.Errorf("auto-install not supported on %s — please install manually", runtime.GOOS)
	}
}

func openFile(path string) error {
	var cmd string
	var args []string

	switch runtime.GOOS {
	case "windows":
		// Packaged Wails apps may not inherit System32 in PATH, so invoking
		// `cmd /c start` can fail with "cmd executable not found". Explorer is
		// the native file opener and can be resolved independently of PATH.
		cmd = filepath.Join(os.Getenv("WINDIR"), "explorer.exe")
		if os.Getenv("WINDIR") == "" {
			cmd = `C:\Windows\explorer.exe`
		}
		args = []string{path}
	case "darwin":
		cmd = "open"
		args = []string{path}
	default:
		cmd = "xdg-open"
		args = []string{path}
	}

	execCmd := exec.Command(cmd, args...)
	return execCmd.Start()
}

// fileSHA256 returns the hex-encoded SHA-256 of the file at path.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func installAndroidAPK(apkPath string) error {
	// Try using Android's package installer via am start
	// This works on most Android devices
	cmd := exec.Command("am", "start",
		"-a", "android.intent.action.VIEW",
		"-d", "file://"+apkPath,
		"-t", "application/vnd.android.package-archive",
		"--grant-read-uri-permission",
	)
	err := cmd.Run()
	if err != nil {
		// Fallback: try opening with default file handler
		cmd2 := exec.Command("am", "start",
			"-a", "android.intent.action.VIEW",
			"-d", "file://"+apkPath,
		)
		return cmd2.Run()
	}
	return nil
}

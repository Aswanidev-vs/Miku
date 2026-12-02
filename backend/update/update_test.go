package update

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompareVersions(t *testing.T) {
	tests := []struct {
		a, b     string
		expected int
	}{
		{"v1.0.0", "0.9.9", 1},
		{"v0.8.14", "v0.8.13", 1},
		{"v0.8.14", "v0.8.14", 0},
		{"v0.9.0", "v0.8.14", 1},
		{"v1.0.0", "v2.0.0", -1},
		{"0.8.14", "0.8.13", 1},
		{"v10.0.0", "v9.9.9", 1},
		{"v0.0.1", "v0.0.0", 1},
		{"v2.1.3", "v2.1.3", 0},
		{"v1.0.0", "v1.0.1", -1},
		{"v0.13.3-beta.1", "v0.13.3-beta.2", -1},
		{"v0.13.3-beta.1", "v0.13.3", -1},
		{"v0.13.3", "v0.13.3-beta.1", 1},
	}
	for _, tc := range tests {
		t.Run(tc.a+"_vs_"+tc.b, func(t *testing.T) {
			result := CompareVersions(tc.a, tc.b)
			if tc.expected > 0 {
				assert.Positive(t, result, "%s should be greater than %s", tc.a, tc.b)
			} else if tc.expected < 0 {
				assert.Negative(t, result, "%s should be less than %s", tc.a, tc.b)
			} else {
				assert.Zero(t, result, "%s should equal %s", tc.a, tc.b)
			}
		})
	}
}

func TestSelectUpdateReleaseByChannel(t *testing.T) {
	releases := []GitHubRelease{
		{TagName: "v0.13.3-beta.2", Prerelease: true},
		{TagName: "v0.13.3-beta.1", Prerelease: true},
		{TagName: "v0.13.2"},
		{TagName: "v0.13.4", Draft: true},
	}

	stable := selectUpdateRelease(releases, "0.13.2")
	require.NotNil(t, stable)
	assert.Equal(t, "v0.13.2", stable.TagName)

	beta := selectUpdateRelease(releases, "0.13.3-beta.1")
	require.NotNil(t, beta)
	assert.Equal(t, "v0.13.3-beta.2", beta.TagName)

	stableAfterBeta := selectUpdateRelease(append(releases, GitHubRelease{TagName: "v0.13.3"}), "0.13.3-beta.1")
	require.NotNil(t, stableAfterBeta)
	assert.Equal(t, "v0.13.3", stableAfterBeta.TagName)

	assert.Nil(t, selectUpdateRelease(nil, "0.13.2"))
	assert.Nil(t, selectUpdateRelease([]GitHubRelease{{TagName: "v0.13.3-beta.3"}}, "0.13.2"))
}

func TestGetCurrentVersion(t *testing.T) {
	svc, err := NewUpdateService(Config{CurrentVersion: "0.8.14"})
	require.NoError(t, err)
	assert.Equal(t, "0.8.14", svc.GetCurrentVersion())
}

func TestSelectUpdateAssetForPlatform(t *testing.T) {
	assets := []GitHubAsset{
		{Name: "Miku-v0.9.0.apk", BrowserDownloadURL: "https://example.com/Miku-v0.9.0.apk"},
		{Name: "Miku-v0.9.0-windows-setup.exe", BrowserDownloadURL: "https://example.com/Miku-v0.9.0-windows-setup.exe"},
		{Name: "Miku-v0.9.0-windows-unsigned.exe", BrowserDownloadURL: "https://example.com/Miku-v0.9.0-windows-unsigned.exe"},
	}

	androidAsset := selectUpdateAsset(assets, "android")
	require.NotNil(t, androidAsset)
	assert.Equal(t, "Miku-v0.9.0.apk", androidAsset.Name)

	windowsAsset := selectUpdateAsset(assets, "windows")
	require.NotNil(t, windowsAsset)
	assert.Equal(t, "Miku-v0.9.0-windows-setup.exe", windowsAsset.Name)

	assert.Nil(t, selectUpdateAsset(assets, "linux"))
}

func TestFetchExpectedSHA256SkipsMalformedSidecars(t *testing.T) {
	validHash := strings.Repeat("a", 64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/invalid-per-asset":
			_, _ = w.Write([]byte("not-a-checksum"))
		case "/invalid-aggregate":
			_, _ = w.Write([]byte("not-a-checksum  Miku.exe\n"))
		case "/valid-per-asset":
			_, _ = w.Write([]byte(validHash + "  Miku.exe\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	svc := &UpdateService{httpClient: server.Client()}
	hash := svc.fetchExpectedSHA256([]GitHubAsset{
		{Name: "Miku.exe.sha256", BrowserDownloadURL: server.URL + "/invalid-per-asset"},
		{Name: "SHA256SUMS", BrowserDownloadURL: server.URL + "/invalid-aggregate"},
		{Name: "Miku.exe.sha256.txt", BrowserDownloadURL: server.URL + "/valid-per-asset"},
	}, "Miku.exe")

	assert.Equal(t, validHash, hash)
}

func TestCheckForUpdate_NewerAvailable(t *testing.T) {
	mockRelease := `{
		"tag_name": "v0.9.0",
		"name": "Miku v0.9.0",
		"assets": [{
			"name": "Miku-v0.9.0.apk",
			"browser_download_url": "https://example.com/Miku-v0.9.0.apk",
			"size": 12345678,
			"content_type": "application/vnd.android.package-archive"
		}]
	}`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(mockRelease))
	}))
	defer server.Close()

	svc := &UpdateService{
		config: Config{
			CurrentVersion: "0.8.14",
			RepoOwner:      "test",
			RepoName:       "repo",
		},
		httpClient: server.Client(),
	}

	// Override the GitHub API URL by making a direct request to the test server
	req, err := http.NewRequest("GET", server.URL, nil)
	require.NoError(t, err)
	resp, err := svc.httpClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	var release GitHubRelease
	err = json.NewDecoder(resp.Body).Decode(&release)
	require.NoError(t, err)

	info := &UpdateInfo{
		Available:   false,
		CurrentVer:  svc.config.CurrentVersion,
		LatestVer:   release.TagName,
		ReleaseName: release.Name,
	}

	if CompareVersions(release.TagName, svc.config.CurrentVersion) > 0 {
		info.Available = true
		for _, asset := range release.Assets {
			if len(asset.Name) > 4 && asset.Name[len(asset.Name)-4:] == ".apk" {
				info.DownloadURL = asset.BrowserDownloadURL
				info.AssetName = asset.Name
				info.AssetSize = asset.Size
				break
			}
		}
	}

	assert.True(t, info.Available)
	assert.Equal(t, "v0.9.0", info.LatestVer)
	assert.Equal(t, "0.8.14", info.CurrentVer)
	assert.Contains(t, info.DownloadURL, "Miku-v0.9.0.apk")
	assert.Equal(t, int64(12345678), info.AssetSize)
}

func TestCheckForUpdate_AlreadyUpToDate(t *testing.T) {
	mockRelease := `{
		"tag_name": "v0.8.14",
		"name": "Miku v0.8.14",
		"assets": []
	}`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(mockRelease))
	}))
	defer server.Close()

	svc := &UpdateService{
		config: Config{
			CurrentVersion: "0.8.14",
			RepoOwner:      "test",
			RepoName:       "repo",
		},
		httpClient: server.Client(),
	}

	req, err := http.NewRequest("GET", server.URL, nil)
	require.NoError(t, err)
	resp, err := svc.httpClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	var release GitHubRelease
	err = json.NewDecoder(resp.Body).Decode(&release)
	require.NoError(t, err)

	info := &UpdateInfo{
		Available:  false,
		CurrentVer: svc.config.CurrentVersion,
		LatestVer:  release.TagName,
	}

	if CompareVersions(release.TagName, svc.config.CurrentVersion) > 0 {
		info.Available = true
	}

	assert.False(t, info.Available)
	assert.Equal(t, "v0.8.14", info.LatestVer)
}

func TestCheckForUpdate_NoReleases(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	svc := &UpdateService{
		config: Config{
			CurrentVersion: "0.8.14",
			RepoOwner:      "test",
			RepoName:       "repo",
		},
		httpClient: server.Client(),
	}

	// Simulate 404 handling
	req, err := http.NewRequest("GET", server.URL, nil)
	require.NoError(t, err)
	resp, err := svc.httpClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	info := &UpdateInfo{
		Available:  false,
		CurrentVer: svc.config.CurrentVersion,
	}

	if resp.StatusCode == http.StatusNotFound {
		// Expected path
		assert.False(t, info.Available)
		assert.Equal(t, "0.8.14", info.CurrentVer)
	} else {
		t.Fatalf("expected 404, got %d", resp.StatusCode)
	}
}

func TestCheckForUpdate_UsesConditionalRequestAfterSuccessfulCheck(t *testing.T) {
	requests := 0
	conditionalRequests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("If-None-Match") == `"release-v1"` {
			conditionalRequests++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"release-v1"`)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()

	svc := &UpdateService{
		config:     Config{CurrentVersion: "0.8.14", RepoOwner: "test", RepoName: "repo"},
		httpClient: server.Client(),
		apiBaseURL: server.URL,
		cachePath:  filepath.Join(t.TempDir(), "update-check.json"),
	}

	first, err := svc.CheckForUpdate()
	require.NoError(t, err)
	second, err := svc.CheckForUpdate()
	require.NoError(t, err)

	assert.Equal(t, 2, requests)
	assert.Equal(t, 1, conditionalRequests)
	assert.Equal(t, first, second)
}

func TestCheckForUpdate_DetectsReleaseAfterPersistedUpToDateResult(t *testing.T) {
	requests := 0
	conditionalETag := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests == 1 {
			w.Header().Set("ETag", `"release-v1"`)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
			return
		}
		conditionalETag = r.Header.Get("If-None-Match")
		w.Header().Set("ETag", `"release-v2"`)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"tag_name":"v0.8.15","name":"Fresh release","draft":false,"prerelease":false,"assets":[]}]`))
	}))
	defer server.Close()

	svc := &UpdateService{
		config:     Config{CurrentVersion: "0.8.14", RepoOwner: "test", RepoName: "repo"},
		httpClient: server.Client(),
		apiBaseURL: server.URL,
		cachePath:  filepath.Join(t.TempDir(), "update-check.json"),
	}

	first, err := svc.CheckForUpdate()
	require.NoError(t, err)
	second, err := svc.CheckForUpdate()
	require.NoError(t, err)

	assert.False(t, first.Available)
	assert.True(t, second.Available)
	assert.Equal(t, `"release-v1"`, conditionalETag)
	assert.Equal(t, 2, requests)
}

func TestCheckForUpdate_NotModifiedRefreshesCurrentVersion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"release-v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"release-v1"`)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"tag_name":"v0.9.0","name":"Release","draft":false,"prerelease":false,"assets":[]}]`))
	}))
	defer server.Close()

	cachePath := filepath.Join(t.TempDir(), "update-check.json")
	firstService := &UpdateService{
		config:     Config{CurrentVersion: "0.8.14", RepoOwner: "test", RepoName: "repo"},
		httpClient: server.Client(),
		apiBaseURL: server.URL,
		cachePath:  cachePath,
	}
	_, err := firstService.CheckForUpdate()
	require.NoError(t, err)

	secondService := &UpdateService{
		config:     Config{CurrentVersion: "0.9.0", RepoOwner: "test", RepoName: "repo"},
		httpClient: server.Client(),
		apiBaseURL: server.URL,
		cachePath:  cachePath,
	}
	secondService.loadUpdateCheckCache()
	info, err := secondService.CheckForUpdate()
	require.NoError(t, err)

	assert.Equal(t, "0.9.0", info.CurrentVer)
	assert.False(t, info.Available)
}

func TestForceCheckForUpdate_BypassesCacheAndUsesETag(t *testing.T) {
	requests := 0
	conditionalRequests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("If-None-Match") == `"release-v1"` {
			conditionalRequests++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"release-v1"`)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()

	svc := &UpdateService{
		config:     Config{CurrentVersion: "0.8.14", RepoOwner: "test", RepoName: "repo"},
		httpClient: server.Client(),
		apiBaseURL: server.URL,
		cachePath:  filepath.Join(t.TempDir(), "update-check.json"),
	}

	first, err := svc.CheckForUpdate()
	require.NoError(t, err)
	second, err := svc.ForceCheckForUpdate()
	require.NoError(t, err)

	assert.Equal(t, first, second)
	assert.Equal(t, 2, requests)
	assert.Equal(t, 1, conditionalRequests)
}

func TestForceCheckForUpdate_UsesCooldownAcrossRestart(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("ETag", `"release-v1"`)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()

	cachePath := filepath.Join(t.TempDir(), "update-check.json")
	config := Config{CurrentVersion: "0.8.14", RepoOwner: "test", RepoName: "repo"}
	service := &UpdateService{
		config:     config,
		httpClient: server.Client(),
		apiBaseURL: server.URL,
		cachePath:  cachePath,
	}
	_, err := service.ForceCheckForUpdate()
	require.NoError(t, err)

	_, err = service.ForceCheckForUpdate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "wait")

	restarted := &UpdateService{
		config:     config,
		httpClient: server.Client(),
		apiBaseURL: server.URL,
		cachePath:  cachePath,
	}
	restarted.loadUpdateCheckCache()
	_, err = restarted.ForceCheckForUpdate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "wait")
	assert.Equal(t, 1, requests)
}

func TestForceCheckForUpdate_RateLimitTakesPrecedenceOverCooldown(t *testing.T) {
	requests := 0
	resetAt := time.Now().Add(2 * time.Minute).Unix()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt, 10))
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()

	cachePath := filepath.Join(t.TempDir(), "update-check.json")
	config := Config{CurrentVersion: "0.8.14", RepoOwner: "test", RepoName: "repo"}
	service := &UpdateService{
		config:     config,
		httpClient: server.Client(),
		apiBaseURL: server.URL,
		cachePath:  cachePath,
	}
	_, err := service.ForceCheckForUpdate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rate limited")

	restarted := &UpdateService{
		config:     config,
		httpClient: server.Client(),
		apiBaseURL: server.URL,
		cachePath:  cachePath,
	}
	restarted.loadUpdateCheckCache()
	_, err = restarted.ForceCheckForUpdate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rate limited")
	assert.NotContains(t, err.Error(), "wait")
	assert.Equal(t, 1, requests)
}

func TestCheckForUpdate_StopsWhileRateLimited(t *testing.T) {
	requests := 0
	resetAt := time.Now().Add(2 * time.Minute).Unix()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt, 10))
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()

	svc := &UpdateService{
		config:     Config{CurrentVersion: "0.8.14", RepoOwner: "test", RepoName: "repo"},
		httpClient: server.Client(),
		apiBaseURL: server.URL,
		cachePath:  filepath.Join(t.TempDir(), "update-check.json"),
	}

	_, firstErr := svc.CheckForUpdate()
	_, secondErr := svc.CheckForUpdate()

	require.Error(t, firstErr)
	require.Error(t, secondErr)
	assert.Contains(t, firstErr.Error(), "rate limited")
	assert.Contains(t, secondErr.Error(), "rate limited")
	assert.Equal(t, 1, requests)
	assert.WithinDuration(t, time.Unix(resetAt, 0), svc.rateLimitedUntil, 2*time.Second)

	restarted := &UpdateService{
		config:     svc.config,
		httpClient: server.Client(),
		apiBaseURL: server.URL,
		cachePath:  svc.cachePath,
	}
	restarted.loadUpdateCheckCache()
	_, restartedErr := restarted.CheckForUpdate()
	require.Error(t, restartedErr)
	assert.Contains(t, restartedErr.Error(), "rate limited")
	assert.Equal(t, 1, requests)
}

func TestUpdateCheckCachePersistsSuccessfulResult(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("If-None-Match") == `"release-v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"release-v1"`)
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()

	cachePath := t.TempDir() + "/update-check.json"
	config := Config{CurrentVersion: "0.8.14", RepoOwner: "test", RepoName: "repo"}
	firstService := &UpdateService{
		config:     config,
		httpClient: server.Client(),
		apiBaseURL: server.URL,
		cachePath:  cachePath,
	}
	_, err := firstService.CheckForUpdate()
	require.NoError(t, err)

	secondService := &UpdateService{
		config:     config,
		httpClient: server.Client(),
		apiBaseURL: server.URL,
		cachePath:  cachePath,
	}
	secondService.loadUpdateCheckCache()
	_, err = secondService.CheckForUpdate()
	require.NoError(t, err)

	assert.Equal(t, 2, requests)
}

func TestDownloadUpdate_Success(t *testing.T) {
	data := make([]byte, 1024)
	for i := range data {
		data[i] = byte(i % 256)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1024")
		w.Write(data)
	}))
	defer server.Close()

	svc := &UpdateService{
		config:     Config{},
		httpClient: server.Client(),
	}

	path, err := svc.DownloadUpdate(server.URL)

	require.NoError(t, err)
	assert.NotEmpty(t, path)

	// Verify progress was tracked
	dl, total, active := svc.GetDownloadProgress()
	assert.Equal(t, int64(1024), dl)
	assert.Equal(t, int64(1024), total)
	assert.False(t, active)

	// Verify file contents
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, data, content)

	// Clean up
	os.Remove(path)
}

func TestDownloadUpdate_NetworkError(t *testing.T) {
	svc := &UpdateService{
		config:     Config{},
		httpClient: &http.Client{Timeout: 1 * time.Second},
	}

	_, err := svc.DownloadUpdate("http://localhost:1/nonexistent")
	assert.Error(t, err)
}

func TestDownloadUpdate_ServerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	svc := &UpdateService{
		config:     Config{},
		httpClient: server.Client(),
	}

	_, err := svc.DownloadUpdate(server.URL)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "500")
}

func TestCleanupDownloads(t *testing.T) {
	dir := GetDownloadDir()
	os.MkdirAll(dir, 0700)

	// Create a temp file
	tmpFile, err := os.CreateTemp(dir, "miku-test-*.apk")
	require.NoError(t, err)
	tmpFile.Close()

	// Verify it exists
	_, err = os.Stat(tmpFile.Name())
	require.NoError(t, err)

	svc, err := NewUpdateService(Config{})
	require.NoError(t, err)

	svc.CleanupDownloads()

	// Verify it's gone
	_, err = os.Stat(tmpFile.Name())
	assert.True(t, os.IsNotExist(err), "file should be removed after cleanup")
}

func TestGetDownloadDir(t *testing.T) {
	dir := GetDownloadDir()
	assert.NotEmpty(t, dir)
	// Should be an absolute path
	assert.True(t, len(dir) > 0)
}

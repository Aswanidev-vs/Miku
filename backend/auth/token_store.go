package auth

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

const (
	tokenFileName = "anilist_token.json"
)

type TokenData struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	TokenType    string `json:"token_type"`
	ExpiresAt    int64  `json:"expires_at"`
}

type TokenStore struct {
	mu       sync.RWMutex
	data     *TokenData
	filePath string
}

func NewTokenStore() (*TokenStore, error) {
	var configDir string
	var err error

	// Wails exposes the app-private files directory on mobile. It survives
	// process death and avoids relying on a platform-specific working directory.
	if mobilePath := application.Mobile.StoragePath(); mobilePath != "" {
		configDir = mobilePath
	} else {
		switch runtime.GOOS {
		case "android":
			configDir = firstWritableDir([]string{
				"/data/data/com.wails.app/files",
				"/data/user/0/com.wails.app/files",
				"/sdcard/Android/data/com.wails.app/files",
			})
			if configDir == "" {
				configDir = os.TempDir()
			}
		case "ios":
			configDir, err = os.UserHomeDir()
			if err != nil {
				configDir = os.TempDir()
			}
			configDir = filepath.Join(configDir, "Documents")
		default:
			configDir, err = os.UserConfigDir()
			if err != nil {
				configDir = os.TempDir()
			}
		}
	}

	appDir := filepath.Join(configDir, "miku")
	// Try to create directory, but don't fail if we can't
	if mkdirErr := os.MkdirAll(appDir, 0700); mkdirErr != nil {
		// If we can't create the directory, use temp directory
		appDir = filepath.Join(os.TempDir(), "miku")
		os.MkdirAll(appDir, 0700)
	}

	ts := &TokenStore{
		filePath: filepath.Join(appDir, tokenFileName),
	}
	if _, statErr := os.Stat(ts.filePath); os.IsNotExist(statErr) {
		migrateLegacyToken(ts.filePath)
	}
	ts.load()

	return ts, nil
}

func firstWritableDir(candidates []string) string {
	for _, candidate := range candidates {
		if isWritableDir(candidate) {
			return candidate
		}
	}
	return ""
}

func isWritableDir(path string) bool {
	if path == "" {
		return false
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return false
	}
	probe, err := os.CreateTemp(path, ".miku-write-test-*")
	if err != nil {
		return false
	}
	name := probe.Name()
	probe.Close()
	os.Remove(name)
	return true
}

func migrateLegacyToken(targetPath string) {
	candidates := []string{}
	addCandidate := func(path string) {
		if path == "" || path == targetPath {
			return
		}
		for _, candidate := range candidates {
			if candidate == path {
				return
			}
		}
		candidates = append(candidates, path)
	}

	// Older Android builds selected the process working directory or a temp
	// directory. Keep those tokens available after moving to Wails storage.
	if runtime.GOOS == "android" {
		if wd, err := os.Getwd(); err == nil {
			addCandidate(filepath.Join(wd, "miku", tokenFileName))
		}
		for _, dir := range []string{
			"/data/data/com.wails.app/files",
			"/data/user/0/com.wails.app/files",
			"/sdcard/Android/data/com.wails.app/files",
			os.TempDir(),
		} {
			addCandidate(filepath.Join(dir, "miku", tokenFileName))
		}
	}

	for _, sourcePath := range candidates {
		data, err := os.ReadFile(sourcePath)
		if err != nil {
			continue
		}
		var token TokenData
		if err := json.Unmarshal(data, &token); err != nil || token.AccessToken == "" {
			continue
		}
		if err := writeTokenFile(targetPath, data); err == nil {
			return
		}
	}
}

func (ts *TokenStore) load() {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	data, err := os.ReadFile(ts.filePath)
	if err != nil {
		ts.data = &TokenData{}
		return
	}

	var token TokenData
	if err := json.Unmarshal(data, &token); err != nil {
		ts.data = &TokenData{}
		return
	}

	ts.data = &token
}

func (ts *TokenStore) Get() *TokenData {
	ts.mu.RLock()
	defer ts.mu.RUnlock()

	if ts.data == nil {
		return nil
	}

	if ts.data.AccessToken == "" {
		return nil
	}

	return ts.data
}

func (ts *TokenStore) Save(token *TokenData) error {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	data, err := json.MarshalIndent(token, "", "  ")
	if err != nil {
		return err
	}

	if err := writeTokenFile(ts.filePath, data); err != nil {
		return err
	}

	ts.data = token
	return nil
}

// writeTokenFile replaces the token file only after the complete JSON payload
// has been written. This prevents a process kill during Save from leaving a
// truncated file that looks like a logout on the next launch.
func writeTokenFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), ".anilist-token-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	if err := os.Rename(tmpPath, path); err != nil {
		// Windows does not replace an existing file during Rename.
		if runtime.GOOS != "windows" {
			return err
		}
		if removeErr := os.Remove(path); removeErr != nil && !os.IsNotExist(removeErr) {
			return err
		}
		return os.Rename(tmpPath, path)
	}
	return nil
}

func (ts *TokenStore) Clear() error {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	ts.data = &TokenData{}

	// Try to remove file, but don't fail
	os.Remove(ts.filePath)
	return nil
}

func (ts *TokenStore) IsExpired() bool {
	token := ts.Get()
	if token == nil {
		return true
	}

	return token.ExpiresAt <= time.Now().Unix()
}

package templates

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/latifangren/droidspaces-webui/internal/model"
)

var officialRepoURL = "https://raw.githubusercontent.com/Droidspaces/Droidspaces-rootfs-builder/main/rootfs.json"

type officialRootfsEntry struct {
	Author       string `json:"author"`
	Name         string `json:"name"`
	Distro       string `json:"distro"`
	Description  string `json:"description"`
	Architecture string `json:"architecture"`
	File         string `json:"file"`
	DownloadURL  string `json:"download_url"`
	SHA256       string `json:"sha256"`
	SizeBytes    int64  `json:"size_bytes"`
	Version      string `json:"version"`
	BuildDate    string `json:"build_date"`
}

var (
	officialCacheLock  sync.RWMutex
	officialCached     []model.TemplateInfo
	officialLastFetch  time.Time
	officialRefreshing bool
	officialEmbedded   []model.TemplateInfo
	officialEmbedOnce  sync.Once
)

// officialRefreshInterval is how long a fetched catalog stays fresh.
var officialRefreshInterval = 1 * time.Hour

// GetOfficialTemplates returns pre-built official Droidspaces rootfs
// templates without ever blocking on the network: it serves the last
// fetched catalog (or the embedded fallback before the first fetch) and
// refreshes a stale catalog in a background goroutine, guarded so only
// one refresh runs at a time. Listing templates must stay instant even
// when GitHub is unreachable.
func GetOfficialTemplates() []model.TemplateInfo {
	officialCacheLock.RLock()
	cached := officialCached
	stale := len(cached) == 0 || time.Since(officialLastFetch) >= officialRefreshInterval
	officialCacheLock.RUnlock()

	if stale {
		refreshOfficialInBackground()
	}
	if len(cached) == 0 {
		cached = embeddedOfficialTemplates()
	}
	res := make([]model.TemplateInfo, len(cached))
	copy(res, cached)
	return res
}

func refreshOfficialInBackground() {
	officialCacheLock.Lock()
	if officialRefreshing {
		officialCacheLock.Unlock()
		return
	}
	officialRefreshing = true
	officialCacheLock.Unlock()

	go func() {
		defer func() {
			officialCacheLock.Lock()
			officialRefreshing = false
			officialCacheLock.Unlock()
		}()
		entries := fetchOfficialEntries()
		var templates []model.TemplateInfo
		for _, entry := range entries {
			if entry.Architecture != "aarch64" && entry.Architecture != "" {
				continue
			}
			templates = append(templates, convertOfficialEntry(entry))
		}
		if len(templates) == 0 {
			return
		}
		officialCacheLock.Lock()
		officialCached = templates
		officialLastFetch = time.Now()
		officialCacheLock.Unlock()
	}()
}

// embeddedOfficialTemplates parses the bundled catalog snapshot once.
func embeddedOfficialTemplates() []model.TemplateInfo {
	officialEmbedOnce.Do(func() {
		var entries []officialRootfsEntry
		if err := json.Unmarshal([]byte(embeddedOfficialRootfsJSON), &entries); err != nil {
			log.Printf("[templates] Failed to parse embedded official rootfs JSON: %v", err)
			return
		}
		for _, entry := range entries {
			if entry.Architecture != "aarch64" && entry.Architecture != "" {
				continue
			}
			officialEmbedded = append(officialEmbedded, convertOfficialEntry(entry))
		}
	})
	return officialEmbedded
}

func fetchOfficialEntries() []officialRootfsEntry {
	client := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequest("GET", officialRepoURL, nil)
	if err == nil {
		req.Header.Set("User-Agent", "Droidspaces-WebUI/1.0")
		resp, err := client.Do(req)
		if err == nil && resp.StatusCode == http.StatusOK {
			defer resp.Body.Close()
			var entries []officialRootfsEntry
			if err := json.NewDecoder(resp.Body).Decode(&entries); err == nil && len(entries) > 0 {
				return entries
			}
		}
	}

	// Offline or unreachable: caller keeps serving the previous cache
	// (or the embedded snapshot before the first successful fetch).
	return nil
}

func convertOfficialEntry(entry officialRootfsEntry) model.TemplateInfo {
	slug := strings.ToLower(entry.File)
	slug = strings.ReplaceAll(slug, " ", "-")
	slug = strings.ReplaceAll(slug, "_", "-")
	id := "official-" + slug

	nameLower := strings.ToLower(entry.Name)
	distroLower := strings.ToLower(entry.Distro)

	category := "server"
	environment := "Headless Server (CLI)"
	initSys := "systemd (PID 1)"
	minRAM := "256 MB"

	if strings.Contains(nameLower, "xfce") {
		category = "desktop"
		environment = "Desktop GUI (XFCE / Anland / Termux:X11)"
		minRAM = "1 GB"
	} else if strings.Contains(nameLower, "bspwm") {
		category = "desktop"
		environment = "Desktop GUI (Touch Catppuccin bspwm)"
		minRAM = "768 MB"
	} else if distroLower == "openwrt" {
		category = "network"
		environment = "Router (iptables-legacy + fw3 for Android)"
		initSys = "procd"
		minRAM = "64 MB"
	} else if strings.Contains(nameLower, "minimal") {
		environment = "Minimal Headless Server"
		minRAM = "128 MB"
	} else if strings.Contains(nameLower, "base") {
		environment = "Base Server (Docker + Dev Tools)"
		minRAM = "512 MB"
	}

	if distroLower == "alpine" || distroLower == "artix" {
		initSys = "openrc"
	}

	sizeMB := int(entry.SizeBytes / (1024 * 1024))
	if sizeMB == 0 && entry.SizeBytes > 0 {
		sizeMB = 1
	}

	desc := fmt.Sprintf("[OFFICIAL DROIDSPACES] %s", entry.Description)

	return model.TemplateInfo{
		ID:          id,
		Name:        entry.Name,
		Distro:      distroLower,
		Category:    category,
		Environment: environment,
		InitSystem:  initSys,
		MinRAM:      minRAM,
		Arch:        entry.Architecture,
		Version:     entry.Version,
		URL:         entry.DownloadURL,
		Type:        "tar.xz",
		SizeMB:      sizeMB,
		Description: desc,
		Origin:      "official",
		SHA256:      entry.SHA256,
		Author:      entry.Author,
	}
}

// verifySHA256 checks whether a downloaded file matches the expected hex hash.
func verifySHA256(filePath, expectedHash string) error {
	if expectedHash == "" {
		return nil
	}
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer f.Close()

	hasher := sha256.New()
	if _, err := io.Copy(hasher, f); err != nil {
		return err
	}

	actualHash := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(actualHash, expectedHash) {
		return fmt.Errorf("sha256 mismatch: expected %s, got %s", expectedHash, actualHash)
	}
	return nil
}

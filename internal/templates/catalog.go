package templates

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/latifangren/droidspaces-webui/internal/model"
	"github.com/latifangren/droidspaces-webui/internal/rootfsarchive"
)

var safeTemplateIDRegex = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)

func init() {
	// Android DNS Resolver Fix: Android lacks /etc/resolv.conf, causing Go pure resolver to fail on [::1]:53
	dnsServers := []string{
		"1.1.1.1:53",
		"8.8.8.8:53",
		"8.8.4.4:53",
		"1.0.0.1:53",
	}

	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			d := net.Dialer{Timeout: 4 * time.Second}
			for _, s := range dnsServers {
				if conn, err := d.DialContext(ctx, "udp", s); err == nil {
					return conn, nil
				}
			}
			return d.DialContext(ctx, "udp", "8.8.8.8:53")
		},
	}
}

var (
	downloadLock sync.Mutex
	activeJob    string
	jobProgress  string
	jobError     string
	jobWarning   string
)

// Marker files written into an installed template directory. Installed
// is only claimed for a completed install (marker or a legacy complete
// rootfs layout), never for a partial extraction directory.
const (
	templateMarkerFile  = ".ds-template-installed"
	templateWarningFile = ".ds-template-warning"
)

var defaultCatalog = []model.TemplateInfo{
	{
		ID:          "alpine-3.20",
		Name:        "Alpine Linux 3.20 (Minimal Edge)",
		Distro:      "alpine",
		Category:    "server",
		Environment: "Minimal Headless CLI",
		InitSystem:  "OpenRC",
		MinRAM:      "64 MB",
		Arch:        "aarch64",
		Version:     "3.20.3",
		URL:         "https://dl-cdn.alpinelinux.org/alpine/v3.20/releases/aarch64/alpine-minirootfs-3.20.3-aarch64.tar.gz",
		Type:        "tar.gz",
		SizeMB:      4,
		Description: "[VANILLA / LXC] Ultra-lightweight ~4MB! Sub-second boot, minimal RAM (<20MB). Pure CLI, zero GUI overhead.",
		Origin:      "vanilla",
	},
	{
		ID:          "debian-12",
		Name:        "Debian 12 Bookworm (Full Systemd)",
		Distro:      "debian",
		Category:    "server",
		Environment: "Full Headless Server (Systemd)",
		InitSystem:  "systemd (PID 1)",
		MinRAM:      "256 MB",
		Arch:        "arm64",
		Version:     "12",
		URL:         "https://images.linuxcontainers.org/images/debian/bookworm/arm64/default/20261007_05:24/rootfs.tar.xz",
		Type:        "tar.xz",
		SizeMB:      95,
		Description: "[VANILLA / LXC] Homelab standard with full systemd PID 1 support. Rock-solid stability for containers, databases, and Docker.",
		Origin:      "vanilla",
	},
	{
		ID:          "ubuntu-24.04",
		Name:        "Ubuntu 24.04 LTS Noble Numbat",
		Distro:      "ubuntu",
		Category:    "server",
		Environment: "Full Headless Server (Systemd)",
		InitSystem:  "systemd (PID 1)",
		MinRAM:      "256 MB",
		Arch:        "arm64",
		Version:     "24.04",
		URL:         "https://images.linuxcontainers.org/images/ubuntu/noble/arm64/default/20261007_07:42/rootfs.tar.xz",
		Type:        "tar.xz",
		SizeMB:      115,
		Description: "[VANILLA / LXC] Latest LTS server with modern packages, Python 3.12, systemd, and broad toolchain.",
		Origin:      "vanilla",
	},
	{
		ID:          "arch-linux",
		Name:        "Arch Linux ARM (Rolling Release)",
		Distro:      "arch",
		Category:    "server",
		Environment: "Rolling Headless CLI",
		InitSystem:  "systemd (PID 1)",
		MinRAM:      "256 MB",
		Arch:        "aarch64",
		Version:     "rolling",
		URL:         "https://os.archlinuxarm.org/os/ArchLinuxARM-aarch64-latest.tar.gz",
		Type:        "tar.gz",
		SizeMB:      420,
		Description: "[VANILLA / LXC] Rolling-release distribution with pacman package manager. Bleeding-edge packages for advanced developers.",
		Origin:      "vanilla",
	},
	{
		ID:          "openwrt-23.05",
		Name:        "OpenWrt 23.05 LTS (Stable)",
		Distro:      "openwrt",
		Category:    "network",
		Environment: "Network Appliance (LuCI Web)",
		InitSystem:  "procd",
		MinRAM:      "64 MB",
		Arch:        "arm64",
		Version:     "23.05.5",
		URL:         "https://downloads.openwrt.org/releases/23.05.5/targets/armsr/armv8/openwrt-23.05.5-armsr-armv8-rootfs.tar.gz",
		Type:        "tar.gz",
		SizeMB:      25,
		Description: "[VANILLA / LXC - KERNEL 4.19+] Battle-tested long-term support release. Low RAM footprint, LuCI Web UI on port 80.",
		Origin:      "vanilla",
	},
	{
		ID:          "openwrt-24.10",
		Name:        "OpenWrt 24.10 (Modern Stable)",
		Distro:      "openwrt",
		Category:    "network",
		Environment: "Network Appliance (LuCI Web)",
		InitSystem:  "procd",
		MinRAM:      "64 MB",
		Arch:        "arm64",
		Version:     "24.10.0",
		URL:         "https://downloads.openwrt.org/releases/24.10.0/targets/armsr/armv8/openwrt-24.10.0-armsr-armv8-rootfs.tar.gz",
		Type:        "tar.gz",
		SizeMB:      25,
		Description: "[VANILLA / LXC - KERNEL 5.10+] Updated stack with musl 1.2.5 and fw4 nftables. High stability on Android 12+ GKI devices.",
		Origin:      "vanilla",
	},
	{
		ID:          "openwrt-25.12",
		Name:        "OpenWrt 25.12 (Next-Gen Preview)",
		Distro:      "openwrt",
		Category:    "network",
		Environment: "Network Appliance (LuCI Web)",
		InitSystem:  "procd",
		MinRAM:      "64 MB",
		Arch:        "arm64",
		Version:     "25.12.0",
		URL:         "https://downloads.openwrt.org/releases/25.12.0/targets/armsr/armv8/openwrt-25.12.0-armsr-armv8-rootfs.tar.gz",
		Type:        "tar.gz",
		SizeMB:      28,
		Description: "[VANILLA / LXC - KERNEL 5.15+] Bleeding-edge Next-Gen release with latest toolchain.",
		Origin:      "vanilla",
	},
	{
		ID:          "immortalwrt-24.10",
		Name:        "ImmortalWrt 24.10 (Feature-Packed)",
		Distro:      "openwrt",
		Category:    "network",
		Environment: "Network Appliance (LuCI Web)",
		InitSystem:  "procd",
		MinRAM:      "64 MB",
		Arch:        "arm64",
		Version:     "24.10.0",
		URL:         "https://downloads.immortalwrt.org/releases/24.10.0/targets/armsr/armv8/immortalwrt-24.10.0-armsr-armv8-rootfs.tar.gz",
		Type:        "tar.gz",
		SizeMB:      45,
		Description: "[VANILLA / LXC - KERNEL 5.4+] Popular OpenWrt fork with extensive pre-bundled package feeds.",
		Origin:      "vanilla",
		SHA256:      "10a87f83f5ece1550f2eb36578eef2cae4d3bd1d2621f85fafb785995eb18f32",
	},
}

func GetStorageDir() string {
	if custom := os.Getenv("DROIDSPACES_ROOTFS_DIR"); custom != "" {
		_ = os.MkdirAll(custom, 0755)
		return custom
	}
	dirs := []string{
		"/data/local/Droidspaces/rootfs",
		"/data/adb/droidspaces/rootfs",
		"/var/lib/Droidspaces/rootfs",
		"/tmp/droidspaces/rootfs",
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0755); err == nil {
			return d
		}
	}
	return "/tmp/droidspaces/rootfs"
}

func ListTemplates() []model.TemplateInfo {
	storage := GetStorageDir()

	// Hybrid Mode: Combine official pre-configured Droidspaces rootfs with vanilla LXC templates
	officialList := GetOfficialTemplates()
	res := make([]model.TemplateInfo, 0, len(officialList)+len(defaultCatalog))
	res = append(res, officialList...)
	res = append(res, defaultCatalog...)

	matchedPaths := make(map[string]bool)

	scanDirs := []string{storage}
	for _, d := range []string{"/data/local/Droidspaces/rootfs", "/data/adb/droidspaces/rootfs", "/var/lib/Droidspaces/rootfs"} {
		if d != storage {
			if info, err := os.Stat(d); err == nil && info.IsDir() {
				scanDirs = append(scanDirs, d)
			}
		}
	}

	// 1. Match default catalog templates in scanned rootfs directories
	for sIdx, sDir := range scanDirs {
		for i := range res {
			if res[i].Installed {
				continue
			}
			targetDir := filepath.Join(sDir, res[i].ID)
			distroDir := filepath.Join(sDir, res[i].Distro)

			chosenDir := ""
			if info, err := os.Stat(targetDir); err == nil && info.IsDir() {
				chosenDir = targetDir
			} else if sIdx == 0 {
				if info, err := os.Stat(distroDir); err == nil && info.IsDir() {
					chosenDir = distroDir
				}
			}

			if chosenDir != "" && templateInstalled(chosenDir, res[i].Type) {
				res[i].Installed = true
				if warn, err := os.ReadFile(filepath.Join(chosenDir, templateWarningFile)); err == nil && len(warn) > 0 {
					res[i].Description += " [Warning: " + strings.TrimSpace(string(warn)) + "]"
				}
				matchedPaths[chosenDir] = true
				if res[i].Type == "img" {
					imgFile := filepath.Join(chosenDir, "rootfs.img")
					if _, err := os.Stat(imgFile); err == nil {
						res[i].LocalPath = imgFile
						matchedPaths[imgFile] = true
					} else {
						res[i].LocalPath = chosenDir
					}
				} else {
					res[i].LocalPath = chosenDir
				}
			}
		}
	}

	// 2. Scan for custom / manually unpacked rootfs directories and .img files
	for _, sDir := range scanDirs {
		entries, err := os.ReadDir(sDir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".staging-") || strings.HasPrefix(entry.Name(), ".trash-") {
				continue
			}
			fullPath := filepath.Join(sDir, entry.Name())
			if matchedPaths[fullPath] {
				continue
			}

			if entry.IsDir() {
				matchedPaths[fullPath] = true
				imgFile := filepath.Join(fullPath, "rootfs.img")
				isImg := false
				localPath := fullPath
				rootfsType := "dir"

				if _, err := os.Stat(imgFile); err == nil {
					isImg = true
					localPath = imgFile
					rootfsType = "img"
					matchedPaths[imgFile] = true
				}

				_ = isImg
				initSys := detectInitFromDir(fullPath)
				distro := detectDistroFromName(entry.Name())

				res = append(res, model.TemplateInfo{
					ID:          "local-" + entry.Name(),
					Name:        formatLocalName(entry.Name()),
					Distro:      distro,
					Category:    "custom",
					Environment: "Local RootFS Store",
					InitSystem:  initSys,
					Type:        rootfsType,
					Installed:   true,
					LocalPath:   localPath,
					Description: fmt.Sprintf("Detected RootFS at %s", fullPath),
				})
			} else if strings.HasSuffix(strings.ToLower(entry.Name()), ".img") {
				matchedPaths[fullPath] = true
				baseName := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
				res = append(res, model.TemplateInfo{
					ID:          "img-" + baseName,
					Name:        entry.Name() + " (Disk Image)",
					Distro:      detectDistroFromName(baseName),
					Category:    "custom",
					Environment: "Local RootFS Image",
					InitSystem:  "init",
					Type:        "img",
					Installed:   true,
					LocalPath:   fullPath,
					Description: fmt.Sprintf("Detected RootFS image at %s", fullPath),
				})
			}
		}
	}

	return res
}

func detectInitFromDir(rootfsDir string) string {
	if _, err := os.Stat(filepath.Join(rootfsDir, "etc", "systemd")); err == nil {
		return "systemd"
	}
	if _, err := os.Stat(filepath.Join(rootfsDir, "lib", "systemd", "systemd")); err == nil {
		return "systemd"
	}
	if _, err := os.Stat(filepath.Join(rootfsDir, "etc", "init.d")); err == nil {
		return "openrc"
	}
	if _, err := os.Stat(filepath.Join(rootfsDir, "etc", "inittab")); err == nil {
		return "openrc"
	}
	return "init"
}

func detectDistroFromName(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "alpine"):
		return "alpine"
	case strings.Contains(lower, "ubuntu"):
		return "ubuntu"
	case strings.Contains(lower, "debian"):
		return "debian"
	case strings.Contains(lower, "arch"):
		return "arch"
	case strings.Contains(lower, "kali"):
		return "kali"
	case strings.Contains(lower, "fedora"):
		return "fedora"
	case strings.Contains(lower, "void"):
		return "void"
	case strings.Contains(lower, "steamos") || strings.Contains(lower, "steam"):
		return "steamos"
	case strings.Contains(lower, "immortalwrt") || strings.Contains(lower, "openwrt"):
		return "openwrt"
	default:
		return "linux"
	}
}

func formatLocalName(name string) string {
	parts := strings.Split(name, "-")
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ") + " (Local Store)"
}

func DeleteTemplate(templateID string) error {
	if !safeTemplateIDRegex.MatchString(templateID) || strings.Contains(templateID, "..") {
		return fmt.Errorf("invalid template ID: %s", templateID)
	}

	storage := filepath.Clean(GetStorageDir())
	if strings.HasPrefix(templateID, "local-") {
		name := filepath.Base(strings.TrimPrefix(templateID, "local-"))
		target := filepath.Join(storage, name)
		if !strings.HasPrefix(filepath.Clean(target), storage) {
			return fmt.Errorf("invalid template path")
		}
		return os.RemoveAll(target)
	}
	if strings.HasPrefix(templateID, "img-") {
		name := filepath.Base(strings.TrimPrefix(templateID, "img-"))
		targetDir := filepath.Join(storage, name)
		targetImg := filepath.Join(storage, name+".img")
		if !strings.HasPrefix(filepath.Clean(targetDir), storage) || !strings.HasPrefix(filepath.Clean(targetImg), storage) {
			return fmt.Errorf("invalid template path")
		}
		_ = os.RemoveAll(targetDir)
		return os.Remove(targetImg)
	}
	name := filepath.Base(templateID)
	targetDir := filepath.Join(storage, name)
	if !strings.HasPrefix(filepath.Clean(targetDir), storage) {
		return fmt.Errorf("invalid template path")
	}
	return os.RemoveAll(targetDir)
}

func GetDownloadStatus() (string, string, string) {
	downloadLock.Lock()
	defer downloadLock.Unlock()
	return activeJob, jobProgress, jobError
}

// GetDownloadWarning returns the non-fatal warning of the last completed
// install (e.g. post-extract fixes skipped), or "".
func GetDownloadWarning() string {
	downloadLock.Lock()
	defer downloadLock.Unlock()
	return jobWarning
}

func resolveDownloadURL(t *model.TemplateInfo, client *http.Client) string {
	if !strings.Contains(t.URL, "images.linuxcontainers.org") {
		return t.URL
	}

	distro := t.Distro
	release := "bookworm"
	if distro == "ubuntu" {
		release = "noble"
	}

	prefix := fmt.Sprintf("%s;%s;arm64;default;", distro, release)
	req, err := http.NewRequest("GET", "https://images.linuxcontainers.org/meta/1.0/index-system", nil)
	if err == nil {
		req.Header.Set("User-Agent", "Droidspaces-WebUI/1.0")
		if resp, err := client.Do(req); err == nil && resp.StatusCode == 200 {
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			lines := strings.Split(string(body), "\n")
			for _, line := range lines {
				if strings.HasPrefix(line, prefix) {
					parts := strings.Split(line, ";")
					if len(parts) >= 6 {
						path := parts[5]
						resolved := fmt.Sprintf("https://images.linuxcontainers.org%srootfs.tar.xz", path)
						log.Printf("[templates] Dynamically resolved %s rootfs to %s", t.ID, resolved)
						return resolved
					}
				}
			}
		}
	}

	// Fallback to latest verified build
	if distro == "debian" {
		return "https://images.linuxcontainers.org/images/debian/bookworm/arm64/default/20261007_05:24/rootfs.tar.xz"
	}
	if distro == "ubuntu" {
		return "https://images.linuxcontainers.org/images/ubuntu/noble/arm64/default/20261007_07:42/rootfs.tar.xz"
	}
	return t.URL
}

func extractArchive(archivePath, targetDir, archiveType string) error {
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		return err
	}
	if archiveType == "img" {
		if err := validateExt4Image(archivePath); err != nil {
			return err
		}
		destImg := filepath.Join(targetDir, "rootfs.img")
		if err := os.Rename(archivePath, destImg); err != nil {
			// Cross-filesystem rename: copy, then remove the source.
			if cerr := copyFileBytes(archivePath, destImg); cerr != nil {
				return cerr
			}
			_ = os.Remove(archivePath)
		}
		return nil
	}
	// Jailed extraction only (upstream v7.6.0): no unjailed tar fallback.
	return rootfsarchive.Extract(archivePath, targetDir, archiveType)
}

// validateExt4Image checks the ext2/3/4 magic (0xEF53 at offset 1080)
// so an HTML error page or truncated download is never installed as a
// rootfs image.
func validateExt4Image(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	magic := make([]byte, 2)
	if _, err := f.ReadAt(magic, 1080); err != nil {
		return fmt.Errorf("rootfs image too small or unreadable: %w", err)
	}
	if magic[0] != 0x53 || magic[1] != 0xEF {
		return fmt.Errorf("downloaded file is not an ext4 rootfs image (bad magic)")
	}
	return nil
}

func copyFileBytes(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// templateInstalled reports whether dir holds a completed template: the
// install marker, a valid rootfs.img, or a legacy complete rootfs layout
// (etc plus usr/bin) from installs predating the marker.
func templateInstalled(dir, typ string) bool {
	if _, err := os.Stat(filepath.Join(dir, templateMarkerFile)); err == nil {
		return true
	}
	if typ == "img" {
		return validateExt4Image(filepath.Join(dir, "rootfs.img")) == nil
	}
	if _, err := os.Stat(filepath.Join(dir, "rootfs.img")); err == nil {
		return validateExt4Image(filepath.Join(dir, "rootfs.img")) == nil
	}
	_, etcErr := os.Stat(filepath.Join(dir, "etc"))
	_, usrErr := os.Stat(filepath.Join(dir, "usr"))
	_, binErr := os.Stat(filepath.Join(dir, "bin"))
	return etcErr == nil && (usrErr == nil || binErr == nil)
}

var safeTemplateTypeRegex = regexp.MustCompile(`^(tar\.gz|tar\.xz|tar|img)$`)

// validateTemplateInstall rejects catalog entries (official entries come
// from remote JSON) whose ID or type could escape the rootfs store, and
// non-HTTPS download URLs (loopback HTTP stays allowed for local tests).
func validateTemplateInstall(t *model.TemplateInfo, storage string) (targetDir, tmpArchive string, err error) {
	if !safeTemplateIDRegex.MatchString(t.ID) || strings.Contains(t.ID, "..") {
		return "", "", fmt.Errorf("invalid template ID: %q", t.ID)
	}
	if !safeTemplateTypeRegex.MatchString(t.Type) {
		return "", "", fmt.Errorf("invalid template type: %q", t.Type)
	}
	u, uerr := url.Parse(t.URL)
	if uerr != nil || u.Host == "" {
		return "", "", fmt.Errorf("invalid template URL: %q", t.URL)
	}
	loopback := u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1"
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return "", "", fmt.Errorf("template URL must use HTTPS: %q", t.URL)
	}
	storage = filepath.Clean(storage)
	targetDir = filepath.Join(storage, t.ID)
	tmpArchive = filepath.Join(storage, t.ID+"_temp."+t.Type)
	for _, p := range []string{targetDir, tmpArchive} {
		if !strings.HasPrefix(filepath.Clean(p), storage+string(filepath.Separator)) {
			return "", "", fmt.Errorf("template path escapes rootfs store: %q", p)
		}
	}
	return targetDir, tmpArchive, nil
}

func stagingDir(storage, id string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return filepath.Join(storage, ".staging-"+id+"-"+hex.EncodeToString(b[:]))
}

// swapIntoPlace replaces targetDir with the completed staging dir. The
// old tree is renamed aside first and only deleted after the new tree
// is in place; a failed rename restores it.
func swapIntoPlace(staging, targetDir string) error {
	trash := ""
	if _, err := os.Stat(targetDir); err == nil {
		trash = filepath.Join(filepath.Dir(targetDir),
			".trash-"+filepath.Base(targetDir)+"-"+hex.EncodeToString(randomBytes(6)))
		if err := os.Rename(targetDir, trash); err != nil {
			return fmt.Errorf("moving old template aside: %w", err)
		}
	}
	if err := os.Rename(staging, targetDir); err != nil {
		if trash != "" {
			_ = os.Rename(trash, targetDir)
		}
		return fmt.Errorf("installing template: %w", err)
	}
	if trash != "" {
		_ = os.RemoveAll(trash)
	}
	return nil
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

type progressWriter struct {
	total      int64
	downloaded int64
	lastUpdate time.Time
	onProgress func(downloaded, total int64)
}

func (pw *progressWriter) Write(p []byte) (int, error) {
	n := len(p)
	pw.downloaded += int64(n)
	now := time.Now()
	if now.Sub(pw.lastUpdate) >= 300*time.Millisecond || pw.downloaded == pw.total {
		pw.lastUpdate = now
		if pw.onProgress != nil {
			pw.onProgress(pw.downloaded, pw.total)
		}
	}
	return n, nil
}

func setJobError(errMsg string) {
	log.Printf("[templates] ERROR: %s", errMsg)
	downloadLock.Lock()
	activeJob = ""
	jobProgress = ""
	jobError = errMsg
	downloadLock.Unlock()
}

func findTemplate(templateID string) *model.TemplateInfo {
	for _, item := range GetOfficialTemplates() {
		if item.ID == templateID {
			cpy := item
			return &cpy
		}
	}
	for _, item := range defaultCatalog {
		if item.ID == templateID {
			cpy := item
			return &cpy
		}
	}
	return nil
}

func StartDownload(templateID string) error {
	downloadLock.Lock()
	if activeJob != "" {
		downloadLock.Unlock()
		return fmt.Errorf("job %s already running", activeJob)
	}
	activeJob = templateID
	jobProgress = "Connecting to server..."
	jobError = ""
	jobWarning = ""
	downloadLock.Unlock()

	t := findTemplate(templateID)
	if t == nil {
		downloadLock.Lock()
		activeJob = ""
		downloadLock.Unlock()
		return fmt.Errorf("template %s not found", templateID)
	}
	storage := GetStorageDir()
	targetDir, tmpArchive, verr := validateTemplateInstall(t, storage)
	if verr != nil {
		downloadLock.Lock()
		activeJob = ""
		downloadLock.Unlock()
		return verr
	}

	go func() {

		out, err := os.Create(tmpArchive)
		if err != nil {
			setJobError(fmt.Sprintf("create file failed: %v", err))
			return
		}

		dialer := &net.Dialer{
			Timeout:  15 * time.Second,
			Resolver: net.DefaultResolver,
		}

		tlsConfig := createSecureTLSConfig()
		client := &http.Client{
			Transport: &http.Transport{
				DialContext:     dialer.DialContext,
				TLSClientConfig: tlsConfig,
			},
			Timeout: 30 * time.Minute,
		}

		downloadURL := resolveDownloadURL(t, client)
		log.Printf("[templates] Starting download for %s from %s", t.ID, downloadURL)

		req, err := http.NewRequest("GET", downloadURL, nil)
		if err != nil {
			out.Close()
			_ = os.Remove(tmpArchive)
			setJobError(fmt.Sprintf("create request failed: %v", err))
			return
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 Droidspaces-WebUI/1.0 (Android aarch64)")

		resp, err := client.Do(req)
		if err != nil {
			out.Close()
			_ = os.Remove(tmpArchive)
			setJobError(fmt.Sprintf("download failed: %v", err))
			return
		}
		defer resp.Body.Close()

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			out.Close()
			_ = os.Remove(tmpArchive)
			setJobError(fmt.Sprintf("server returned HTTP %d %s", resp.StatusCode, resp.Status))
			return
		}

		contentLength := resp.ContentLength
		pw := &progressWriter{
			total: contentLength,
			onProgress: func(downloaded, total int64) {
				downloadLock.Lock()
				if total > 0 {
					pct := float64(downloaded) / float64(total) * 100
					jobProgress = fmt.Sprintf("%.1f MB / %.1f MB (%.0f%%)",
						float64(downloaded)/(1024*1024),
						float64(total)/(1024*1024),
						pct)
				} else {
					jobProgress = fmt.Sprintf("%.1f MB downloaded", float64(downloaded)/(1024*1024))
				}
				downloadLock.Unlock()
			},
		}

		if _, err := io.Copy(out, io.TeeReader(resp.Body, pw)); err != nil {
			out.Close()
			_ = os.Remove(tmpArchive)
			setJobError(fmt.Sprintf("streaming failed: %v", err))
			return
		}
		out.Close()

		if t.SHA256 != "" {
			downloadLock.Lock()
			jobProgress = "Verifying SHA-256 integrity..."
			downloadLock.Unlock()
			if err := verifySHA256(tmpArchive, t.SHA256); err != nil {
				_ = os.Remove(tmpArchive)
				setJobError(fmt.Sprintf("integrity verification failed: %v", err))
				return
			}
		}

		log.Printf("[templates] Download complete for %s, extracting to %s", t.ID, targetDir)

		downloadLock.Lock()
		jobProgress = "Extracting archive to rootfs folder..."
		downloadLock.Unlock()

		// Extract into staging and swap only after extraction and fixes:
		// a failed install never leaves a partial tree registered as
		// Installed, and a reinstall never merges into the old tree.
		staging := stagingDir(storage, t.ID)
		if err := extractArchive(tmpArchive, staging, t.Type); err != nil {
			_ = os.Remove(tmpArchive)
			_ = os.RemoveAll(staging)
			setJobError(fmt.Sprintf("extraction failed: %v", err))
			return
		}
		_ = os.Remove(tmpArchive)

		warning := ""
		if t.Type == "img" {
			// Fixes run inside a directory rootfs; for a disk image they
			// would write etc/ beside the image instead of inside it.
			warning = "post-extract fixes skipped for disk image template"
			log.Printf("[templates] %s: %s", t.ID, warning)
		} else if err := applyPostExtractFixes(staging); err != nil {
			warning = fmt.Sprintf("post-extract fixes failed: %v", err)
			log.Printf("[templates] %s: %s", t.ID, warning)
		}
		_ = os.WriteFile(filepath.Join(staging, templateMarkerFile),
			[]byte(t.ID+"\n"), 0644)
		if warning != "" {
			_ = os.WriteFile(filepath.Join(staging, templateWarningFile),
				[]byte(warning+"\n"), 0644)
		}
		if err := swapIntoPlace(staging, targetDir); err != nil {
			_ = os.RemoveAll(staging)
			setJobError(fmt.Sprintf("install failed: %v", err))
			return
		}

		log.Printf("[templates] Successfully installed template: %s", t.ID)

		downloadLock.Lock()
		activeJob = ""
		jobError = ""
		jobWarning = warning
		if warning != "" {
			jobProgress = "Installed with warnings: " + warning
		} else {
			jobProgress = ""
		}
		downloadLock.Unlock()
	}()

	return nil
}

func applyPostExtractFixes(targetDir string) error {
	// The fixes run jailed inside the rootfs, like upstream. There is no
	// host-side fallback writing into the tree: a symlink the archive
	// planted at etc/resolv.conf would otherwise aim that write at the host.
	if err := rootfsarchive.ApplyPostExtractFixes(targetDir); err != nil {
		log.Printf("[templates] post-extract fixes skipped for %s: %v", targetDir, err)
		return err
	}
	log.Printf("[templates] post-extract fixes applied to %s", targetDir)
	return nil
}

var extraCAPaths []string

func createSecureTLSConfig() *tls.Config {
	rootCAs, err := x509.SystemCertPool()
	if err != nil || rootCAs == nil {
		rootCAs = x509.NewCertPool()
	}

	caPaths := append([]string{
		"/etc/ssl/certs/ca-certificates.crt",
		"/etc/pki/tls/certs/ca-bundle.crt",
		"/etc/ssl/ca-bundle.pem",
		"/etc/ssl/cert.pem",
		"/system/etc/security/cacerts",
		"/apex/com.android.conscrypt/cacerts",
		"/data/local/Droidspaces/cacert.pem",
	}, extraCAPaths...)
	for _, caPath := range caPaths {
		if stat, err := os.Stat(caPath); err == nil {
			if !stat.IsDir() {
				if caData, err := os.ReadFile(caPath); err == nil {
					rootCAs.AppendCertsFromPEM(caData)
				}
			} else {
				if entries, err := os.ReadDir(caPath); err == nil {
					for _, entry := range entries {
						if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".0") {
							if certData, err := os.ReadFile(filepath.Join(caPath, entry.Name())); err == nil {
								rootCAs.AppendCertsFromPEM(certData)
							}
						}
					}
				}
			}
		}
	}

	tlsCfg := &tls.Config{
		RootCAs:    rootCAs,
		MinVersion: tls.VersionTLS12,
	}

	if os.Getenv("DSWEB_INSECURE_TLS") == "1" {
		log.Printf("[templates] WARNING: InsecureSkipVerify enabled via DSWEB_INSECURE_TLS=1")
		tlsCfg.InsecureSkipVerify = true
	}

	return tlsCfg
}

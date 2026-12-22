package templates

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestChecksumSourceFor(t *testing.T) {
	cases := []struct {
		url, wantURL, wantAlgo string
		wantOK                 bool
	}{
		{"https://dl-cdn.alpinelinux.org/alpine/v3.20/releases/aarch64/alpine-minirootfs-3.20.3-aarch64.tar.gz",
			"https://dl-cdn.alpinelinux.org/alpine/v3.20/releases/aarch64/alpine-minirootfs-3.20.3-aarch64.tar.gz.sha256", "sha256", true},
		{"https://downloads.openwrt.org/releases/24.10.0/targets/armsr/armv8/openwrt-24.10.0-armsr-armv8-rootfs.tar.gz",
			"https://downloads.openwrt.org/releases/24.10.0/targets/armsr/armv8/sha256sums", "sha256", true},
		{"https://downloads.immortalwrt.org/releases/24.10.0/targets/armsr/armv8/immortalwrt-24.10.0-armsr-armv8-rootfs.tar.gz",
			"https://downloads.immortalwrt.org/releases/24.10.0/targets/armsr/armv8/sha256sums", "sha256", true},
		{"https://images.linuxcontainers.org/images/debian/bookworm/arm64/default/20261218_05:24/rootfs.tar.xz",
			"https://images.linuxcontainers.org/images/debian/bookworm/arm64/default/20261218_05:24/SHA256SUMS", "sha256", true},
		{"https://os.archlinuxarm.org/os/ArchLinuxARM-aarch64-latest.tar.gz",
			"https://os.archlinuxarm.org/os/ArchLinuxARM-aarch64-latest.tar.gz.md5", "md5", true},
		{"https://example.com/rootfs.tar.gz", "", "", false},
	}
	for _, c := range cases {
		spec, ok := checksumSourceFor(c.url)
		if ok != c.wantOK || spec.URL != c.wantURL || spec.Algo != c.wantAlgo {
			t.Errorf("checksumSourceFor(%q) = %+v, %v; want %q %q %v",
				c.url, spec, ok, c.wantURL, c.wantAlgo, c.wantOK)
		}
	}
}

func TestParseChecksumFile(t *testing.T) {
	good := strings.Repeat("a", 64)
	body := good + " *openwrt-rootfs.tar.gz\n" + strings.Repeat("b", 64) + "  other.tar.gz\n"
	got, err := parseChecksumFile(body, "openwrt-rootfs.tar.gz", "sha256")
	if err != nil || got != good {
		t.Errorf("parseChecksumFile = %q, %v", got, err)
	}
	if _, err := parseChecksumFile(body, "missing.tar.gz", "sha256"); err == nil {
		t.Error("parseChecksumFile accepted a missing entry")
	}
	md5body := strings.Repeat("c", 32) + "  ArchLinuxARM-aarch64-latest.tar.gz\n"
	if got, err := parseChecksumFile(md5body, "ArchLinuxARM-aarch64-latest.tar.gz", "md5"); err != nil || got != strings.Repeat("c", 32) {
		t.Errorf("parseChecksumFile md5 = %q, %v", got, err)
	}
}

// archiveServer serves an archive with Range support plus a sha256sums
// file, counting archive GETs.
func archiveServer(t *testing.T, archive []byte, sumsBody string, gets *atomic.Int32) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/rootfs.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		w.Header().Set("ETag", `"v1"`)
		http.ServeContent(w, r, "rootfs.tar.gz", time.Unix(0, 0), bytes.NewReader(archive))
	})
	mux.HandleFunc("/sha256sums", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(sumsBody))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func testDownloadRequest(ts *httptest.Server, dir string) downloadRequest {
	return downloadRequest{
		TemplateID: "test-tpl",
		Type:       "tar.gz",
		URL:        ts.URL + "/rootfs.tar.gz",
		Dest:       filepath.Join(dir, "test-tpl_temp.tar.gz"),
		CacheDir:   filepath.Join(dir, archiveCacheDirName),
		Checksum:   checksumSpec{URL: ts.URL + "/sha256sums", Algo: "sha256"},
		HasSource:  true,
	}
}

func TestDownloadChecksumMismatchRejected(t *testing.T) {
	archive := []byte("not the real rootfs")
	var gets atomic.Int32
	ts := archiveServer(t, archive, strings.Repeat("0", 64)+"  rootfs.tar.gz\n", &gets)
	dir := t.TempDir()
	req := testDownloadRequest(ts, dir)
	err := downloadVerifiedArchive(ts.Client(), req)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("mismatch download = %v, want checksum mismatch", err)
	}
	if _, err := os.Stat(req.Dest); !os.IsNotExist(err) {
		t.Error("mismatched archive was kept")
	}
	if _, err := os.Stat(filepath.Join(req.CacheDir, "test-tpl.tar.gz")); !os.IsNotExist(err) {
		t.Error("mismatched archive was cached")
	}
}

func TestDownloadCacheHitSkipsDownload(t *testing.T) {
	archive := bytes.Repeat([]byte("rootfs!"), 1000)
	var gets atomic.Int32
	ts := archiveServer(t, archive, sha256Hex(archive)+"  rootfs.tar.gz\n", &gets)
	dir := t.TempDir()
	req := testDownloadRequest(ts, dir)
	if err := downloadVerifiedArchive(ts.Client(), req); err != nil {
		t.Fatalf("first download: %v", err)
	}
	if gets.Load() != 1 {
		t.Fatalf("archive GETs = %d, want 1", gets.Load())
	}
	// Reinstall: dest gone, cache present, checksum still matches.
	_ = os.Remove(req.Dest)
	if err := downloadVerifiedArchive(ts.Client(), req); err != nil {
		t.Fatalf("cache-hit download: %v", err)
	}
	if gets.Load() != 1 {
		t.Errorf("archive GETs after cache hit = %d, want still 1", gets.Load())
	}
	got, err := os.ReadFile(req.Dest)
	if err != nil || !bytes.Equal(got, archive) {
		t.Errorf("cached archive content mismatch: %v", err)
	}
}

func TestDownloadResume(t *testing.T) {
	archive := bytes.Repeat([]byte("0123456789"), 500) // 5000 bytes
	var rangeSeen atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("/rootfs.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		rangeSeen.Store(r.Header.Get("Range"))
		w.Header().Set("ETag", `"v1"`)
		http.ServeContent(w, r, "rootfs.tar.gz", time.Unix(0, 0), bytes.NewReader(archive))
	})
	mux.HandleFunc("/sha256sums", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%s  rootfs.tar.gz\n", sha256Hex(archive))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	dir := t.TempDir()
	req := testDownloadRequest(ts, dir)
	// Seed a partial download from an interrupted attempt.
	if err := os.WriteFile(req.Dest, archive[:2000], 0644); err != nil {
		t.Fatal(err)
	}
	part := fmt.Sprintf(`{"url":%q,"etag":"\"v1\"","total":%d}`, req.URL, len(archive))
	if err := os.WriteFile(req.Dest+".part.json", []byte(part), 0644); err != nil {
		t.Fatal(err)
	}
	if err := downloadVerifiedArchive(ts.Client(), req); err != nil {
		t.Fatalf("resume download: %v", err)
	}
	if got := rangeSeen.Load(); got != "bytes=2000-" {
		t.Errorf("Range header = %v, want bytes=2000-", got)
	}
	got, err := os.ReadFile(req.Dest)
	if err != nil || !bytes.Equal(got, archive) {
		t.Errorf("resumed archive mismatch: %v", err)
	}
	if _, err := os.Stat(req.Dest + ".part.json"); !os.IsNotExist(err) {
		t.Error("partial metadata not cleaned after success")
	}
}

func TestDownloadResumeServerIgnoresRange(t *testing.T) {
	archive := []byte("full archive body")
	mux := http.NewServeMux()
	mux.HandleFunc("/rootfs.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		// No Range support: always 200 with the whole body.
		w.Header().Set("Content-Length", fmt.Sprint(len(archive)))
		_, _ = w.Write(archive)
	})
	mux.HandleFunc("/sha256sums", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%s  rootfs.tar.gz\n", sha256Hex(archive))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	dir := t.TempDir()
	req := testDownloadRequest(ts, dir)
	if err := os.WriteFile(req.Dest, []byte("stale partial junk"), 0644); err != nil {
		t.Fatal(err)
	}
	part := fmt.Sprintf(`{"url":%q,"total":%d}`, req.URL, len(archive))
	if err := os.WriteFile(req.Dest+".part.json", []byte(part), 0644); err != nil {
		t.Fatal(err)
	}
	if err := downloadVerifiedArchive(ts.Client(), req); err != nil {
		t.Fatalf("range-ignored download: %v", err)
	}
	got, _ := os.ReadFile(req.Dest)
	if !bytes.Equal(got, archive) {
		t.Errorf("archive after range-ignored restart = %q", got)
	}
}

func TestArchiveCacheEviction(t *testing.T) {
	oldCap := archiveCacheMaxBytes
	archiveCacheMaxBytes = 3000
	defer func() { archiveCacheMaxBytes = oldCap }()

	dir := t.TempDir()
	cacheDir := filepath.Join(dir, archiveCacheDirName)
	for i, id := range []string{"old", "mid", "new"} {
		src := filepath.Join(dir, id+".bin")
		if err := os.WriteFile(src, bytes.Repeat([]byte("x"), 1500), 0644); err != nil {
			t.Fatal(err)
		}
		meta := &archiveCacheMeta{TemplateID: id, Type: "tar.gz", Size: 1500}
		if err := storeInCache(cacheDir, src, meta); err != nil {
			t.Fatal(err)
		}
		// Make LRU order deterministic.
		meta.LastUsed = time.Unix(int64(1000+i), 0)
		_, metaPath := archiveCachePaths(cacheDir, id, "tar.gz")
		_ = writeCacheMeta(metaPath, meta)
		_ = evictArchiveCache(cacheDir, id+".tar.gz")
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "old.tar.gz")); !os.IsNotExist(err) {
		t.Error("oldest cache entry was not evicted")
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "new.tar.gz")); err != nil {
		t.Error("newest cache entry missing")
	}
}

// TestOfficialTemplatesNonBlocking: a slow catalog server must not block
// listing; the embedded snapshot is served and refresh happens behind it.
func TestOfficialTemplatesNonBlocking(t *testing.T) {
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		_, _ = w.Write([]byte(`[]`))
	}))
	defer ts.Close()
	defer close(release)

	oldURL := officialRepoURL
	officialRepoURL = ts.URL
	defer func() { officialRepoURL = oldURL }()

	officialCacheLock.Lock()
	oldCached, oldFetch := officialCached, officialLastFetch
	officialCached, officialLastFetch = nil, time.Time{}
	officialCacheLock.Unlock()
	defer func() {
		officialCacheLock.Lock()
		officialCached, officialLastFetch = oldCached, oldFetch
		officialCacheLock.Unlock()
	}()

	start := time.Now()
	list := GetOfficialTemplates()
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Errorf("GetOfficialTemplates blocked for %v on a slow catalog server", elapsed)
	}
	if len(list) == 0 {
		t.Error("embedded fallback not served while refresh is pending")
	}
	// Second call while refresh is in flight: still instant, no double fetch.
	start = time.Now()
	_ = GetOfficialTemplates()
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Errorf("second GetOfficialTemplates blocked for %v", elapsed)
	}
}

func TestListTemplatesSkipsArchiveCache(t *testing.T) {
	storage := t.TempDir()
	t.Setenv("DROIDSPACES_ROOTFS_DIR", storage)
	cacheDir := filepath.Join(storage, archiveCacheDirName)
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "alpine-3.20.tar.gz"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, tpl := range ListTemplates() {
		if tpl.ID == "local-"+archiveCacheDirName {
			t.Error("archive cache directory listed as a local template")
		}
	}
}

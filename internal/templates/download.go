package templates

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Template archive downloads are verified against the checksum the
// upstream itself publishes next to the archive, fetched at download
// time. That covers rolling/latest URLs a pinned hash cannot: the
// archive and its checksum move together upstream. Patterns verified
// against the live servers (2026-12-22):
//
//   - Alpine:      <archive>.sha256          (dl-cdn.alpinelinux.org)
//   - OpenWrt /
//     ImmortalWrt: sha256sums in the same directory (downloads.*.org)
//   - LXC images:  SHA256SUMS in the build directory
//     (images.linuxcontainers.org)
//   - Arch ARM:    <archive>.md5             (os.archlinuxarm.org; the
//     only checksum upstream publishes besides a GPG signature, which
//     this daemon has no keyring to verify — MD5 here is an integrity
//     check against corruption and mirror tampering over HTTPS, not a
//     signature)
//   - Official Droidspaces: SHA256 pinned in the catalog JSON itself.
//
// A template with a pinned SHA256 is verified against the pin. A known
// upstream checksum source that cannot be fetched or parsed fails the
// download closed (a previously verified cache entry may still be used
// offline). Hosts with no known checksum source fall back to HTTPS only
// and say so in the log; no checksum URL is invented for them.
type checksumSpec struct {
	URL      string // where to fetch the expected hash; "" when pinned
	Algo     string // "sha256" or "md5"
	Expected string // pinned hash, when the catalog carries one
}

// checksumSourceFor derives the upstream checksum location for a
// download URL, or ok=false when the host publishes none we know of.
func checksumSourceFor(downloadURL string) (spec checksumSpec, ok bool) {
	u, err := url.Parse(downloadURL)
	if err != nil {
		return checksumSpec{}, false
	}
	host := strings.ToLower(u.Hostname())
	dir := path.Dir(u.Path)
	switch {
	case host == "dl-cdn.alpinelinux.org" || strings.HasSuffix(host, ".alpinelinux.org"):
		return checksumSpec{URL: downloadURL + ".sha256", Algo: "sha256"}, true
	case host == "downloads.openwrt.org" || host == "downloads.immortalwrt.org":
		return checksumSpec{URL: u.Scheme + "://" + u.Host + dir + "/sha256sums", Algo: "sha256"}, true
	case host == "images.linuxcontainers.org":
		return checksumSpec{URL: u.Scheme + "://" + u.Host + dir + "/SHA256SUMS", Algo: "sha256"}, true
	case host == "os.archlinuxarm.org":
		return checksumSpec{URL: downloadURL + ".md5", Algo: "md5"}, true
	}
	return checksumSpec{}, false
}

// parseChecksumFile extracts the hash for fileName from a checksum file
// body ("<hash>  <name>", "<hash> *<name>", or a bare hash line).
func parseChecksumFile(body, fileName, algo string) (string, error) {
	wantLen := map[string]int{"sha256": 64, "md5": 32}[algo]
	var bare string
	for _, line := range strings.Split(body, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 0 || len(fields[0]) != wantLen {
			continue
		}
		if _, err := hex.DecodeString(fields[0]); err != nil {
			continue
		}
		if len(fields) == 1 {
			bare = strings.ToLower(fields[0])
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if path.Base(name) == fileName {
			return strings.ToLower(fields[0]), nil
		}
	}
	if bare != "" {
		return bare, nil
	}
	return "", fmt.Errorf("no %s checksum for %s in checksum file", algo, fileName)
}

func hashFile(filePath, algo string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var h hash.Hash
	switch algo {
	case "sha256":
		h = sha256.New()
	case "md5":
		h = md5.New()
	default:
		return "", fmt.Errorf("unsupported checksum algorithm %q", algo)
	}
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// fetchExpectedChecksum resolves a spec to the expected hash, fetching
// the upstream checksum file when the hash is not pinned.
func fetchExpectedChecksum(client *http.Client, spec checksumSpec, downloadURL string) (string, error) {
	if spec.Expected != "" {
		return strings.ToLower(spec.Expected), nil
	}
	req, err := http.NewRequest("GET", spec.URL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Droidspaces-WebUI/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetching %s checksum: %w", spec.Algo, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fetching %s checksum: HTTP %d from %s", spec.Algo, resp.StatusCode, spec.URL)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	u, _ := url.Parse(downloadURL)
	return parseChecksumFile(string(body), path.Base(u.Path), spec.Algo)
}

// --- Archive cache ---------------------------------------------------
//
// Verified archives are kept under <storage>/.archive-cache so a
// reinstall or repair does not download hundreds of MB again. A cache
// entry is only reused when its content still hashes to the checksum it
// was verified against (pinned, or the upstream checksum fetched fresh
// — so a rolling update is picked up), or, for hosts with no checksum
// source, when the server still reports the same ETag/Last-Modified
// and size. Total cache size is capped; least-recently-used entries go
// first.

const archiveCacheDirName = ".archive-cache"

var archiveCacheMaxBytes int64 = 3 << 30 // 3 GiB

type archiveCacheMeta struct {
	TemplateID   string    `json:"template_id"`
	URL          string    `json:"url"`
	Type         string    `json:"type"`
	SHA256       string    `json:"sha256"` // computed archive hash
	ChecksumAlgo string    `json:"checksum_algo,omitempty"`
	Checksum     string    `json:"checksum,omitempty"` // expected hash it verified against
	ETag         string    `json:"etag,omitempty"`
	LastModified string    `json:"last_modified,omitempty"`
	Size         int64     `json:"size"`
	StoredAt     time.Time `json:"stored_at"`
	LastUsed     time.Time `json:"last_used"`
}

func archiveCachePaths(cacheDir, templateID, typ string) (archive, meta string) {
	base := filepath.Join(cacheDir, templateID+"."+typ)
	return base, base + ".json"
}

func readCacheMeta(metaPath string) (*archiveCacheMeta, error) {
	data, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, err
	}
	var m archiveCacheMeta
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

func writeCacheMeta(metaPath string, m *archiveCacheMeta) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(metaPath, data, 0644)
}

// storeInCache links (or copies) a verified archive into the cache and
// evicts least-recently-used entries until the cap holds. The archive
// just stored is never evicted by its own store.
func storeInCache(cacheDir, archivePath string, meta *archiveCacheMeta) error {
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		return err
	}
	dst, metaPath := archiveCachePaths(cacheDir, meta.TemplateID, meta.Type)
	if filepath.Clean(dst) != filepath.Clean(archivePath) {
		_ = os.Remove(dst)
		if err := os.Link(archivePath, dst); err != nil {
			if err := copyFileBytes(archivePath, dst); err != nil {
				return err
			}
		}
	}
	now := time.Now()
	meta.StoredAt = now
	meta.LastUsed = now
	if err := writeCacheMeta(metaPath, meta); err != nil {
		return err
	}
	return evictArchiveCache(cacheDir, meta.TemplateID+"."+meta.Type)
}

func evictArchiveCache(cacheDir, keep string) error {
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		return nil
	}
	type item struct {
		base     string
		size     int64
		lastUsed time.Time
	}
	var items []item
	var total int64
	for _, e := range entries {
		if e.IsDir() || strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		it := item{base: e.Name(), size: info.Size()}
		if m, err := readCacheMeta(filepath.Join(cacheDir, e.Name()+".json")); err == nil {
			it.lastUsed = m.LastUsed
		}
		items = append(items, it)
		total += it.size
	}
	sort.Slice(items, func(i, j int) bool { return items[i].lastUsed.Before(items[j].lastUsed) })
	for _, it := range items {
		if total <= archiveCacheMaxBytes {
			break
		}
		if it.base == keep {
			continue
		}
		_ = os.Remove(filepath.Join(cacheDir, it.base))
		_ = os.Remove(filepath.Join(cacheDir, it.base+".json"))
		total -= it.size
		log.Printf("[templates] evicted cached archive %s (cache over %d bytes)", it.base, archiveCacheMaxBytes)
	}
	return nil
}

// --- Resumable download ----------------------------------------------

type partialMeta struct {
	URL   string `json:"url"`
	ETag  string `json:"etag,omitempty"`
	Total int64  `json:"total,omitempty"`
}

// downloadRequest is one verified archive download.
type downloadRequest struct {
	TemplateID string
	Type       string
	URL        string
	Dest       string // partial/final archive path (resumed when present)
	CacheDir   string
	PinnedSHA  string // catalog-pinned sha256, "" when none
	Checksum   checksumSpec
	HasSource  bool // an upstream checksum source is known
	OnProgress func(downloaded, total int64)
}

// downloadVerifiedArchive returns the path of a checksum-verified
// archive at req.Dest, from cache when possible, otherwise by a
// resumable download. A checksum mismatch deletes the archive and its
// partial state: it is never installed and never cached.
func downloadVerifiedArchive(client *http.Client, req downloadRequest) error {
	cacheArchive, cacheMetaPath := archiveCachePaths(req.CacheDir, req.TemplateID, req.Type)
	meta, _ := readCacheMeta(cacheMetaPath)

	// Resolve the expected checksum first: pinned, else upstream.
	var expected, algo string
	var checksumErr error
	switch {
	case req.PinnedSHA != "":
		expected, algo = strings.ToLower(req.PinnedSHA), "sha256"
	case req.HasSource:
		algo = req.Checksum.Algo
		expected, checksumErr = fetchExpectedChecksum(client, req.Checksum, req.URL)
	}

	// Cache hit: content still hashes to the expected checksum. When the
	// upstream checksum cannot be fetched (offline), a cache entry that
	// was verified when stored and still hashes to that checksum is
	// reused — its content is proven, only freshness is not.
	if meta != nil {
		if _, err := os.Stat(cacheArchive); err == nil {
			want, wantAlgo := expected, algo
			if want == "" && checksumErr != nil && meta.Checksum != "" {
				want, wantAlgo = meta.Checksum, meta.ChecksumAlgo
			}
			if want != "" {
				if got, err := hashFile(cacheArchive, wantAlgo); err == nil && got == want {
					log.Printf("[templates] cache hit for %s (verified %s)", req.TemplateID, wantAlgo)
					meta.LastUsed = time.Now()
					_ = writeCacheMeta(cacheMetaPath, meta)
					return linkOrCopy(cacheArchive, req.Dest)
				}
			} else if !req.HasSource && req.PinnedSHA == "" && meta.URL == req.URL {
				if cacheStillCurrent(client, req.URL, meta) {
					log.Printf("[templates] cache hit for %s (ETag unchanged)", req.TemplateID)
					meta.LastUsed = time.Now()
					_ = writeCacheMeta(cacheMetaPath, meta)
					return linkOrCopy(cacheArchive, req.Dest)
				}
			}
		}
	}
	if checksumErr != nil {
		return fmt.Errorf("cannot verify %s download: %w", req.TemplateID, checksumErr)
	}
	if !req.HasSource && req.PinnedSHA == "" {
		log.Printf("[templates] WARNING: no upstream checksum source known for %s; HTTPS only", req.URL)
	}

	etag, lastModified, size, err := downloadResumable(client, req)
	if err != nil {
		return err
	}

	if expected != "" {
		got, err := hashFile(req.Dest, algo)
		if err != nil {
			return err
		}
		if got != expected {
			_ = os.Remove(req.Dest)
			_ = os.Remove(req.Dest + ".part.json")
			return fmt.Errorf("%s checksum mismatch for %s: expected %s, got %s; archive discarded",
				algo, req.TemplateID, expected, got)
		}
	}
	sha, err := hashFile(req.Dest, "sha256")
	if err != nil {
		return err
	}
	newMeta := &archiveCacheMeta{
		TemplateID: req.TemplateID, URL: req.URL, Type: req.Type,
		SHA256: sha, ChecksumAlgo: algo, Checksum: expected,
		ETag: etag, LastModified: lastModified, Size: size,
	}
	if err := storeInCache(req.CacheDir, req.Dest, newMeta); err != nil {
		log.Printf("[templates] caching %s archive failed (continuing): %v", req.TemplateID, err)
	}
	return nil
}

func cacheStillCurrent(client *http.Client, rawURL string, meta *archiveCacheMeta) bool {
	req, err := http.NewRequest("HEAD", rawURL, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", "Droidspaces-WebUI/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	if meta.ETag != "" && resp.Header.Get("ETag") == meta.ETag {
		return true
	}
	return meta.LastModified != "" &&
		resp.Header.Get("Last-Modified") == meta.LastModified &&
		resp.ContentLength == meta.Size
}

func linkOrCopy(src, dst string) error {
	_ = os.Remove(dst)
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	return copyFileBytes(src, dst)
}

// downloadResumable downloads req.URL to req.Dest, resuming a partial
// file from an earlier attempt with a Range request when the server
// supports it. A server answering 200 to a Range request restarts the
// download cleanly. The partial file and its sidecar metadata survive
// stream errors so the next attempt can resume; they are removed on
// success and on definitive HTTP errors.
func downloadResumable(client *http.Client, req downloadRequest) (etag, lastModified string, size int64, err error) {
	metaPath := req.Dest + ".part.json"
	var offset int64
	var part partialMeta
	if info, serr := os.Stat(req.Dest); serr == nil && info.Size() > 0 {
		if data, rerr := os.ReadFile(metaPath); rerr == nil &&
			json.Unmarshal(data, &part) == nil && part.URL == req.URL {
			offset = info.Size()
			if part.Total > 0 && offset > part.Total {
				// Longer than the archive itself: corrupt partial.
				_ = os.Remove(req.Dest)
				offset = 0
			} else if part.Total > 0 && offset == part.Total {
				// A previous attempt finished the body but died before
				// verification; the caller verifies the checksum.
				return part.ETag, "", offset, nil
			}
		} else {
			// Partial file of unknown provenance: never append to it.
			_ = os.Remove(req.Dest)
		}
	}

	httpReq, err := http.NewRequest("GET", req.URL, nil)
	if err != nil {
		return "", "", 0, err
	}
	httpReq.Header.Set("User-Agent", "Mozilla/5.0 Droidspaces-WebUI/1.0 (Android aarch64)")
	if offset > 0 {
		httpReq.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		if part.ETag != "" {
			httpReq.Header.Set("If-Range", part.ETag)
		}
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return "", "", 0, fmt.Errorf("download failed: %w", err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusPartialContent && offset > 0:
		// Confirm the server resumed where we asked.
		start, total := parseContentRange(resp.Header.Get("Content-Range"))
		if start != offset {
			return "", "", 0, fmt.Errorf("server resumed at %d, expected %d; partial kept for retry", start, offset)
		}
		part.Total = total
		log.Printf("[templates] resuming %s at %d bytes", req.TemplateID, offset)
	case resp.StatusCode == http.StatusOK:
		offset = 0 // fresh download, or Range ignored: restart cleanly
		part = partialMeta{URL: req.URL}
		if resp.ContentLength > 0 {
			part.Total = resp.ContentLength
		}
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && offset > 0:
		// Already complete; checksum verification decides.
		return part.ETag, "", offset, nil
	default:
		_ = os.Remove(req.Dest)
		_ = os.Remove(metaPath)
		return "", "", 0, fmt.Errorf("server returned HTTP %d %s", resp.StatusCode, resp.Status)
	}
	part.ETag = resp.Header.Get("ETag")
	lastModified = resp.Header.Get("Last-Modified")
	if data, merr := json.Marshal(part); merr == nil {
		_ = os.WriteFile(metaPath, data, 0644)
	}

	flags := os.O_CREATE | os.O_WRONLY
	if offset > 0 {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	out, err := os.OpenFile(req.Dest, flags, 0644)
	if err != nil {
		return "", "", 0, fmt.Errorf("create file failed: %w", err)
	}
	pw := &progressWriter{total: part.Total, downloaded: offset, onProgress: req.OnProgress}
	_, copyErr := io.Copy(out, io.TeeReader(resp.Body, pw))
	closeErr := out.Close()
	if copyErr != nil {
		// Keep the partial file: the next attempt resumes from here.
		return "", "", 0, fmt.Errorf("streaming failed (partial kept for resume): %w", copyErr)
	}
	if closeErr != nil {
		return "", "", 0, closeErr
	}
	info, err := os.Stat(req.Dest)
	if err != nil {
		return "", "", 0, err
	}
	if part.Total > 0 && info.Size() != part.Total {
		return "", "", 0, fmt.Errorf("download incomplete: got %d of %d bytes (partial kept for resume)",
			info.Size(), part.Total)
	}
	_ = os.Remove(metaPath)
	return part.ETag, lastModified, info.Size(), nil
}

// parseContentRange parses "bytes <start>-<end>/<total>".
func parseContentRange(v string) (start, total int64) {
	v = strings.TrimSpace(strings.TrimPrefix(v, "bytes "))
	rangePart, totalPart, ok := strings.Cut(v, "/")
	if !ok {
		return -1, 0
	}
	startStr, _, _ := strings.Cut(rangePart, "-")
	start, err := strconv.ParseInt(strings.TrimSpace(startStr), 10, 64)
	if err != nil {
		return -1, 0
	}
	if totalPart != "*" {
		total, _ = strconv.ParseInt(strings.TrimSpace(totalPart), 10, 64)
	}
	return start, total
}

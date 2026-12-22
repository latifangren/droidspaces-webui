// Package rootfsarchive unpacks rootfs archives the way upstream
// Droidspaces-OSS v7.6.0 does: tar runs jailed inside the destination tree
// (rootfs_jail.sh), so no path or symlink in the archive can lead a file
// outside it and nothing from the archive ever runs on the host.
//
// There is deliberately no unjailed fallback. If the bundled BusyBox or the
// jail script is missing, extraction fails closed with ErrJailUnavailable
// instead of unpacking an untrusted archive as root on the host.
package rootfsarchive

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ErrJailUnavailable means the jailed extractor cannot be set up.
var ErrJailUnavailable = errors.New("jailed rootfs extraction unavailable")

// IDMAPBase is the host uid/gid an unprivileged container's root maps to
// (upstream DS_IDMAP_BASE). Its users 0..65535 are host
// IDMAPBase..IDMAPBase+65535.
const IDMAPBase = 1024000000

var busyBoxCandidates = []string{
	"/data/local/Droidspaces/bin/busybox",
	"/data/adb/modules/droidspaces/bin/busybox",
	"/data/adb/ksu/bin/busybox",
	"/data/adb/magisk/busybox",
}

// BusyBoxPath returns the bundled BusyBox, or "" when none is installed.
// DSWEB_BUSYBOX overrides the search (host development and tests).
func BusyBoxPath() string {
	if p := os.Getenv("DSWEB_BUSYBOX"); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		return ""
	}
	for _, c := range busyBoxCandidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	if p, err := exec.LookPath("busybox"); err == nil {
		return p
	}
	return ""
}

var scriptDirs = []string{
	"/data/local/Droidspaces/bin",
	"/data/adb/modules/droidspaces",
	"/data/adb/modules/droidspaces/bin",
	"deploy/magisk",
	".",
}

// ScriptPath finds a bundled upstream helper script by name, or "".
// DSWEB_SCRIPT_DIR overrides the search (host development and tests).
func ScriptPath(name string) string {
	dirs := scriptDirs
	if d := os.Getenv("DSWEB_SCRIPT_DIR"); d != "" {
		dirs = []string{d}
	}
	for _, d := range dirs {
		p := filepath.Join(d, name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func shellPath() string {
	if _, err := os.Stat("/system/bin/sh"); err == nil {
		return "/system/bin/sh"
	}
	return "sh"
}

// tarFlag maps an archive kind to the BusyBox tar decompression flag.
// tar decompresses itself so a corrupt stream fails the extraction,
// instead of a decompressor ahead of it in a pipe failing alone.
func tarFlag(kind string) (string, error) {
	switch strings.ToLower(kind) {
	case "tar.gz", "tgz", "gz":
		return "-xzpf", nil
	case "tar.xz", "txz", "xz":
		return "-xJpf", nil
	case "tar", "":
		return "-xpf", nil
	default:
		return "", fmt.Errorf("unsupported archive type %q", kind)
	}
}

// KindFromName derives the archive kind from a file name.
func KindFromName(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		return "tar.gz"
	case strings.HasSuffix(lower, ".tar.xz"), strings.HasSuffix(lower, ".txz"):
		return "tar.xz"
	default:
		return "tar"
	}
}

// Extract unpacks archivePath into destDir with tar jailed in destDir.
// The archive's host header members (container.config, container.env) are
// excluded: they describe the exporting host, and extracting them would
// leave its settings and secrets in the guest's root. Owners are taken as
// the numbers in the archive, never looked up by name in a passwd the same
// archive is still writing.
func Extract(archivePath, destDir, kind string) error {
	flag, err := tarFlag(kind)
	if err != nil {
		return err
	}
	destDir, err = cleanDestDir(destDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(destDir, 0755); err != nil {
		return err
	}
	bb := BusyBoxPath()
	jail := ScriptPath("rootfs_jail.sh")
	if bb == "" || jail == "" {
		return fmt.Errorf("%w: busybox=%q rootfs_jail.sh=%q; refusing to unpack unjailed",
			ErrJailUnavailable, bb, jail)
	}
	archivePath, err = cleanArchivePath(archivePath)
	if err != nil {
		return err
	}
	if err := validate(archivePath, bb); err != nil {
		return err
	}

	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	cmd := exec.Command(shellPath(), jail, destDir, "tar", flag, "-",
		"--numeric-owner",
		"--exclude=container.config", "--exclude=./container.config",
		"--exclude=container.env", "--exclude=./container.env")
	cmd.Stdin = f
	cmd.Env = append(os.Environ(), "BUSYBOX_PATH="+bb)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("jailed extraction failed: %w (output: %s)",
			err, strings.TrimSpace(string(out)))
	}
	return nil
}

// cleanArchivePath resolves archivePath to an absolute, cleaned path and
// requires an existing regular file: the extractor only ever opens an
// archive the operator already placed on disk, never a device, pipe, or
// directory a crafted name could point at.
func cleanArchivePath(archivePath string) (string, error) {
	abs, err := filepath.Abs(archivePath)
	if err != nil {
		return "", fmt.Errorf("invalid archive path %q: %w", archivePath, err)
	}
	abs = filepath.Clean(abs)
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("archive not found at %s", abs)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("archive %s is not a regular file", abs)
	}
	return abs, nil
}

// cleanDestDir resolves destDir to an absolute, cleaned path and refuses
// the filesystem root: the jail chroots into this tree, so it must be a
// container rootfs directory, never / itself.
func cleanDestDir(destDir string) (string, error) {
	abs, err := filepath.Abs(destDir)
	if err != nil {
		return "", fmt.Errorf("invalid destination %q: %w", destDir, err)
	}
	abs = filepath.Clean(abs)
	if abs == string(filepath.Separator) {
		return "", fmt.Errorf("refusing to extract a rootfs into /")
	}
	return abs, nil
}

// validate confirms the archive actually contains a Linux rootfs, without
// extracting it. A missing validator fails closed, like upstream: the
// rootfs is later run as root, so an unverified one is never installed.
func validate(archivePath, bb string) error {
	script := ScriptPath("validate_rootfs.sh")
	if script == "" {
		return fmt.Errorf("%w: validate_rootfs.sh not found; refusing to install an unverified rootfs",
			ErrJailUnavailable)
	}
	cmd := exec.Command(shellPath(), script, archivePath)
	cmd.Env = append(os.Environ(), "BUSYBOX_PATH="+bb)
	if out, err := cmd.CombinedOutput(); err != nil {
		reason := strings.TrimSpace(string(out))
		if reason == "" {
			reason = "archive does not look like a Linux rootfs"
		}
		return fmt.Errorf("rootfs validation failed: %s", reason)
	}
	return nil
}

// ApplyPostExtractFixes runs the bundled post_extract_fixes.sh jailed in
// the freshly extracted rootfs, exactly as upstream does: the script text
// is handed to the jail's own BusyBox ash, so no program from the archive
// runs and every path it touches resolves inside the tree.
func ApplyPostExtractFixes(destDir string) error {
	destDir, err := cleanDestDir(destDir)
	if err != nil {
		return err
	}
	bb := BusyBoxPath()
	jail := ScriptPath("rootfs_jail.sh")
	script := ScriptPath("post_extract_fixes.sh")
	if bb == "" || jail == "" || script == "" {
		return fmt.Errorf("%w: busybox=%q rootfs_jail.sh=%q post_extract_fixes.sh=%q",
			ErrJailUnavailable, bb, jail, script)
	}
	text, err := os.ReadFile(script)
	if err != nil {
		return err
	}
	cmd := exec.Command(shellPath(), jail, destDir, "ash", "-c", string(text),
		"fixes", "/", machineID())
	cmd.Env = append(os.Environ(), "BUSYBOX_PATH="+bb)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("post-extract fixes failed: %w (output: %s)",
			err, strings.TrimSpace(string(out)))
	}
	return nil
}

// machineID returns a fresh UUID for the rootfs /etc/machine-id. The jail
// has no /proc, so the value is generated out here and passed in.
func machineID() string {
	if data, err := os.ReadFile("/proc/sys/kernel/random/uuid"); err == nil {
		if id := strings.TrimSpace(string(data)); id != "" {
			return id
		}
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

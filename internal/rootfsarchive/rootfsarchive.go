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
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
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
	// No PATH fallback: a BusyBox found through the daemon's PATH is not
	// the bundled one, and running it as root would weaken fail-closed.
	// Host development sets DSWEB_BUSYBOX explicitly.
	return ""
}

// Only absolute bundle locations on device. Relative cwd fallbacks
// (deploy/magisk, .) would let a planted script in the daemon's working
// directory run as root; host development sets DSWEB_SCRIPT_DIR.
var scriptDirs = []string{
	"/data/local/Droidspaces/bin",
	"/data/adb/modules/droidspaces",
	"/data/adb/modules/droidspaces/bin",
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

// Extract unpacks archivePath into destDir with tar jailed in a staging
// sibling of destDir, in a single pass over the archive: the member list
// streams past while tar extracts, the extracted tree is validated as a
// Linux rootfs, and only then are its entries moved into destDir. A
// hostile or invalid archive therefore never leaves a partial tree in
// destDir, and the archive is read once instead of being validated,
// listed, and extracted in three passes.
//
// The archive's host header members (container.config, container.env) are
// excluded: they describe the exporting host, and extracting them would
// leave its settings and secrets in the guest's root. A hardlink alias to
// an excluded header fails inside tar (its target was never extracted),
// which refuses the whole archive. Owners are taken as the numbers in
// the archive, never looked up by name in a passwd the same archive is
// still writing.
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
	// The magic bytes decide the decompressor, not the file name: a plain
	// .tar backup must not be fed to zcat because of its extension, and a
	// misnamed archive must still unpack as what it actually is.
	if detected, derr := detectKind(archivePath); derr == nil && detected != "" {
		if f, ferr := tarFlag(detected); ferr == nil {
			flag = f
		}
	}
	if err := checkFreeSpace(archivePath, destDir); err != nil {
		return err
	}

	staging, err := os.MkdirTemp(filepath.Dir(destDir), ".ds-extract-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)

	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	// -v streams member names on stdout while extracting: one pass both
	// unpacks and proves what was unpacked. Header members must never
	// appear (they are excluded); if one does, refuse the archive.
	verboseFlag := strings.Replace(flag, "pf", "pvf", 1)
	ctx, cancel := context.WithTimeout(context.Background(), extractTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, shellPath(), jail, staging, "tar", verboseFlag, "-",
		"--numeric-owner",
		"--exclude=container.config", "--exclude=./container.config",
		"--exclude=container.env", "--exclude=./container.env")
	cmd.Stdin = f
	cmd.Env = append(os.Environ(), "BUSYBOX_PATH="+bb)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr := &cappedBuffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	headerLeaked := ""
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		name := strings.TrimPrefix(strings.TrimSpace(scanner.Text()), "./")
		if name == "container.config" || name == "container.env" {
			headerLeaked = name
		}
	}
	runErr := cmd.Wait()
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("jailed extraction timed out after %s", extractTimeout)
	}
	if runErr != nil {
		return fmt.Errorf("jailed extraction failed: %w (output: %s)",
			runErr, strings.TrimSpace(stderr.buf.String()))
	}
	if headerLeaked != "" {
		return fmt.Errorf("archive header member %s was extracted despite exclusion, refusing", headerLeaked)
	}
	if err := validateExtractedRootfs(staging); err != nil {
		return err
	}
	return moveTreeInto(staging, destDir)
}

// validateExtractedRootfs confirms an extracted tree looks like a Linux
// rootfs: top-level bin, sbin, etc and usr (merged-usr symlinks count,
// Lstat does not follow them), or a top-level nix/ store for NixOS. A
// single wrapping top-level directory fails, as it would extract to the
// wrong layout anyway. This replaces the old validate_rootfs.sh pre-pass
// over the archive; the bundled script stays for upstream parity but the
// extractor no longer reads the archive twice.
func validateExtractedRootfs(dir string) error {
	if _, err := os.Lstat(filepath.Join(dir, "nix")); err == nil {
		return nil
	}
	var missing []string
	for _, name := range []string{"bin", "sbin", "etc", "usr"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("archive does not look like a Linux rootfs: missing top-level %s",
			strings.Join(missing, ", "))
	}
	return nil
}

// moveTreeInto renames every entry of staging into destDir, replacing
// same-named entries. Staging is a sibling of destDir, so renames stay
// on one filesystem and preserve owners, modes and symlinks exactly.
func moveTreeInto(staging, destDir string) error {
	entries, err := os.ReadDir(staging)
	if err != nil {
		return err
	}
	for _, e := range entries {
		dst := filepath.Join(destDir, e.Name())
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
		if err := os.Rename(filepath.Join(staging, e.Name()), dst); err != nil {
			return fmt.Errorf("installing extracted %s: %w", e.Name(), err)
		}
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
	if out, err := runCapped(cmd, fixesTimeout); err != nil {
		return fmt.Errorf("post-extract fixes failed: %w (output: %s)",
			err, strings.TrimSpace(out))
	}
	return nil
}

// ApplyPostExtractFixesToImage loop-mounts an ext4 rootfs image and runs
// the post-extract fixes jailed inside the mountpoint, so the fixes land
// in the image instead of in a stray etc/ beside it. The mount options
// mirror sparsemgr.sh (which has no mount-only command); the image is
// always unmounted again, including when the fixes fail. A mount that
// cannot be made is an error the caller surfaces as a warning, never a
// silent success.
func ApplyPostExtractFixesToImage(imgPath string) error {
	imgPath, err := cleanArchivePath(imgPath)
	if err != nil {
		return err
	}
	bb := BusyBoxPath()
	if bb == "" {
		return fmt.Errorf("%w: busybox not found; cannot mount rootfs image", ErrJailUnavailable)
	}
	mountpoint, err := os.MkdirTemp(filepath.Dir(imgPath), ".ds-imgmnt-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(mountpoint)

	mount := exec.Command(bb, "mount", "-t", "ext4",
		"-o", "loop,rw,nosuid,nodev,noatime,nodiratime,data=ordered,commit=30",
		imgPath, mountpoint)
	if out, err := runCapped(mount, time.Minute); err != nil {
		// System mount as fallback, same order sparsemgr.sh tries.
		_ = os.MkdirAll(mountpoint, 0755)
		mount = exec.Command("mount", "-t", "ext4",
			"-o", "loop,rw,nosuid,nodev,noatime,nodiratime,data=ordered,commit=30",
			imgPath, mountpoint)
		if out2, err2 := runCapped(mount, time.Minute); err2 != nil {
			return fmt.Errorf("mounting rootfs image failed: %v (%s); system mount: %v (%s)",
				err, strings.TrimSpace(out), err2, strings.TrimSpace(out2))
		}
	}
	defer func() {
		umount := exec.Command(bb, "umount", mountpoint)
		if _, err := runCapped(umount, time.Minute); err != nil {
			_ = exec.Command("umount", mountpoint).Run()
		}
	}()
	return ApplyPostExtractFixes(mountpoint)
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

// Timeouts bound every bundled-script run: a hung tar must not lock a
// download job or a restore request forever. Output is capped so a
// chatty or hostile archive cannot grow daemon memory without bound.
var (
	validateTimeout = 10 * time.Minute // header-config read
	extractTimeout  = 30 * time.Minute
	fixesTimeout    = 5 * time.Minute
)

const maxCommandOutput = 64 * 1024

type cappedBuffer struct{ buf bytes.Buffer }

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := maxCommandOutput - c.buf.Len(); room > 0 {
		if len(p) > room {
			c.buf.Write(p[:room])
		} else {
			c.buf.Write(p)
		}
	}
	return len(p), nil
}

func runCapped(cmd *exec.Cmd, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd2 := exec.CommandContext(ctx, cmd.Path, cmd.Args[1:]...)
	cmd2.Stdin = cmd.Stdin
	cmd2.Env = cmd.Env
	cmd2.Dir = cmd.Dir
	out := &cappedBuffer{}
	cmd2.Stdout = out
	cmd2.Stderr = out
	err := cmd2.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return out.buf.String(), fmt.Errorf("timed out after %s", timeout)
	}
	return out.buf.String(), err
}

// detectKind identifies the archive format from its magic bytes: gzip,
// xz, or a plain tar (ustar marker at offset 257, or an all-zero first
// block for an empty archive). Returns "" when unknown.
func detectKind(archivePath string) (string, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	switch {
	case n >= 2 && head[0] == 0x1f && head[1] == 0x8b:
		return "tar.gz", nil
	case n >= 6 && bytes.Equal(head[:6], []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}):
		return "tar.xz", nil
	case n >= 265 && string(head[257:262]) == "ustar":
		return "tar", nil
	case n == 512 && bytes.Equal(head, make([]byte, 512)):
		return "tar", nil
	}
	return "", nil
}

// checkFreeSpace refuses extraction when the destination filesystem has
// less free space than the (compressed) archive size. That is a floor,
// not a guarantee against decompression bombs, but it catches the
// common "storage already full" case before tar starts writing. Where
// free space cannot be determined portably, extraction proceeds.
func checkFreeSpace(archivePath, destDir string) error {
	info, err := os.Stat(archivePath)
	if err != nil {
		return nil
	}
	free, ok := freeSpaceBytes(destDir)
	if !ok {
		return nil
	}
	if free < uint64(info.Size()) {
		return fmt.Errorf("not enough free space to extract: archive is %d bytes, only %d free at %s",
			info.Size(), free, destDir)
	}
	return nil
}

// headerConfigAllowlist is the set of container.config keys a restore may
// inherit from a backup archive. Identity and host-specific keys (name,
// hostname, rootfs_path, uuid, static_nat_ip, env_file, run_at_boot) are
// deliberately absent: the restored container gets fresh ones, and
// container.env (secrets) is never inherited at all.
var headerConfigAllowlist = map[string]bool{
	"unprivileged": true, "net_mode": true, "net": true,
	"gateway": true, "gateway_container": true, "gateway_net": true,
	"gateway_iface": true, "gateway_bridge": true, "upstream": true,
	"dns": true, "dns_servers": true, "disable_ipv6": true,
	"port": true, "ports": true, "port_forwards": true,
	"binds": true, "bind_mounts": true,
	"memory_limit": true, "cpus": true, "cpu_quota": true,
	"cpu_period": true, "cpuset_cpus": true, "pids_limit": true,
	"custom_init": true, "privileged": true,
	"enable_hw_access": true, "enable_android_storage": true,
	"enable_gpu_mode": true, "enable_termux_x11": true,
	"enable_anland": true, "enable_virgl": true,
	"enable_pulseaudio": true, "enable_x11": true,
	"allow_sandboxing": true, "allow_swap": true, "allow_userns": true,
	"force_cgroupv1": true, "selinux_permissive": true,
	"volatile_mode": true, "macvlan_mode": true, "macvlan_parent": true,
}

// ReadHeaderConfig reads the container.config header member of a backup
// archive without extracting anything, returning only allowlisted keys.
// A missing header returns an empty map and no error. The member is
// size-capped and values with control characters are dropped.
func ReadHeaderConfig(archivePath, kind string) (map[string]string, error) {
	archivePath, err := cleanArchivePath(archivePath)
	if err != nil {
		return nil, err
	}
	if detected, derr := detectKind(archivePath); derr == nil && detected != "" {
		kind = detected
	}
	bb := BusyBoxPath()
	if bb == "" {
		return nil, fmt.Errorf("%w: busybox not found", ErrJailUnavailable)
	}
	var decomp string
	switch strings.ToLower(kind) {
	case "tar.gz", "tgz", "gz":
		decomp = "zcat"
	case "tar.xz", "txz", "xz":
		decomp = "xzcat"
	default:
		decomp = "cat"
	}
	ctx, cancel := context.WithTimeout(context.Background(), validateTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bb, decomp, archivePath)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	tr := tar.NewReader(stdout)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return map[string]string{}, nil
		}
		if err != nil {
			return nil, fmt.Errorf("reading backup header: %w", err)
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		if name != "container.config" || hdr.Typeflag != tar.TypeReg {
			continue
		}
		if hdr.Size > 64*1024 {
			return nil, fmt.Errorf("backup container.config header too large (%d bytes)", hdr.Size)
		}
		data, err := io.ReadAll(io.LimitReader(tr, 64*1024))
		if err != nil {
			return nil, err
		}
		return parseHeaderConfig(string(data)), nil
	}
}

func parseHeaderConfig(text string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if !headerConfigAllowlist[key] || len(value) > 4096 {
			continue
		}
		if strings.ContainsAny(value, "\x00\r\n") {
			continue
		}
		out[key] = value
	}
	return out
}

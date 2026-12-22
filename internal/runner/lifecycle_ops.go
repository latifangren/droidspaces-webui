package runner

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/latifangren/droidspaces-webui/internal/config"
	"github.com/latifangren/droidspaces-webui/internal/model"
	"github.com/latifangren/droidspaces-webui/internal/rootfsarchive"
)

var (
	safeContainerNameRegex = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	backupsDir             = "/data/local/Droidspaces/Backups"
)

// GetBackupsDir returns directory where backups reside, supporting env overrides and fallbacks.
func GetBackupsDir() string {
	if custom := os.Getenv("DROIDSPACES_BACKUPS_DIR"); custom != "" {
		_ = os.MkdirAll(custom, 0755)
		return custom
	}
	if backupsDir != "" && backupsDir != "/data/local/Droidspaces/Backups" {
		_ = os.MkdirAll(backupsDir, 0755)
		return backupsDir
	}
	dirs := []string{
		"/data/local/Droidspaces/Backups",
		"/data/adb/droidspaces/Backups",
		"/var/lib/Droidspaces/Backups",
		"/tmp/droidspaces/Backups",
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0755); err == nil {
			return d
		}
	}
	return "/tmp/droidspaces/Backups"
}
func generateUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// AllocateUnusedNATIP scans all existing container configurations and returns
// a guaranteed conflict-free IP address in the 172.28.0.0/16 subnet.
func (c *Client) AllocateUnusedNATIP() (string, error) {
	usedIPs := make(map[string]bool)
	dirs := config.GetContainersDirs()
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			cfg, err := config.ReadContainerConfig(e.Name())
			if err == nil && cfg["static_nat_ip"] != "" {
				usedIPs[cfg["static_nat_ip"]] = true
			}
		}
	}

	// Try allocating from 172.28.1.2 up to 172.28.254.254
	for octet2 := 1; octet2 <= 254; octet2++ {
		for octet3 := 2; octet3 <= 254; octet3++ {
			ip := fmt.Sprintf("172.28.%d.%d", octet2, octet3)
			if !usedIPs[ip] {
				return ip, nil
			}
		}
	}
	return "", fmt.Errorf("no available IP addresses in 172.28.0.0/16 subnet")
}

// Clone creates an exact, independent duplicate of a container with conflict prevention.
// It assigns a new unique NAT IP, unique UUID, removes conflicting host ports,
// and copies the rootfs with sparse preservation.
func (c *Client) Clone(sourceName, targetName string, autoStart bool) error {
	if !safeContainerNameRegex.MatchString(sourceName) {
		return fmt.Errorf("invalid source container name: %s", sourceName)
	}
	if !safeContainerNameRegex.MatchString(targetName) {
		return fmt.Errorf("invalid target container name: %s (must be alphanumeric, _ or -)", targetName)
	}
	if sourceName == targetName {
		return fmt.Errorf("source and target container names cannot be identical")
	}

	// 1. Verify source exists
	srcCfg, err := config.ReadContainerConfig(sourceName)
	if err != nil {
		return fmt.Errorf("source container %s config not found: %w", sourceName, err)
	}

	// Cloning a running container copies a moving tree; the copy would
	// be inconsistent and its machine-id/SSH keys duplicated live.
	if c.IsRunning(sourceName) {
		return fmt.Errorf("source container %s is running; stop it before cloning", sourceName)
	}

	// 2. Verify target does NOT exist
	dirs := config.GetContainersDirs()
	if len(dirs) == 0 {
		return fmt.Errorf("no containers directory configured")
	}
	targetDir := filepath.Join(dirs[0], targetName)
	if _, err := os.Stat(targetDir); err == nil {
		return fmt.Errorf("target container %s already exists", targetName)
	}

	// Flush filesystem buffer
	syncFileSystem()

	if err := os.MkdirAll(targetDir, 0755); err != nil {
		return fmt.Errorf("failed to create target container directory: %w", err)
	}

	// 3. Duplicate rootfs
	srcRootFS := srcCfg["rootfs_path"]
	if srcRootFS == "" {
		_ = os.RemoveAll(targetDir)
		return fmt.Errorf("source container has no rootfs_path configured")
	}

	var targetRootFS string
	if strings.HasSuffix(srcRootFS, ".img") {
		// Sparse image clone. Owner/mode/sparseness must survive: an
		// unprivileged image cloned with plain copy would come back
		// root-owned and the backend would refuse to start it.
		targetImg := filepath.Join(targetDir, "rootfs.img")
		if err := copyPreserving(srcRootFS, targetImg, true); err != nil {
			_ = os.RemoveAll(targetDir)
			return fmt.Errorf("failed to clone sparse rootfs image: %w", err)
		}
		targetRootFS = targetImg
	} else {
		// Directory rootfs (dedicated or template store): clone into a
		// dedicated container rootfs folder for isolation.
		targetRootFSDir := filepath.Join(targetDir, "rootfs")
		if err := os.MkdirAll(targetRootFSDir, 0755); err != nil {
			_ = os.RemoveAll(targetDir)
			return err
		}
		if err := copyPreserving(srcRootFS+"/.", targetRootFSDir, false); err != nil {
			_ = os.RemoveAll(targetDir)
			return fmt.Errorf("failed to clone rootfs directory: %w", err)
		}
		regenerateMachineID(targetRootFSDir)
		targetRootFS = targetRootFSDir
	}

	// 4. Allocate unique IP
	newIP, err := c.AllocateUnusedNATIP()
	if err != nil {
		_ = os.RemoveAll(targetDir)
		return fmt.Errorf("failed to allocate free NAT IP: %w", err)
	}

	// 5. Construct clean container.config
	newConfig := make(map[string]string)
	for k, v := range srcCfg {
		newConfig[k] = v
	}
	newConfig["name"] = targetName
	newConfig["hostname"] = targetName
	newConfig["rootfs_path"] = targetRootFS
	newConfig["static_nat_ip"] = newIP
	newConfig["uuid"] = generateUUID()
	newConfig["run_at_boot"] = "0"
	newConfig["run_at_boot_priority"] = "0"
	delete(newConfig, "port")
	delete(newConfig, "ports")

	var cfgContent strings.Builder
	cfgContent.WriteString("# Droidspaces Container Configuration (Cloned)\n")
	for k, v := range newConfig {
		cfgContent.WriteString(fmt.Sprintf("%s=%s\n", k, v))
	}
	cfgFile := filepath.Join(targetDir, "container.config")
	if err := config.WriteConfigFile(cfgFile, []byte(cfgContent.String()), 0644); err != nil {
		_ = os.RemoveAll(targetDir)
		return fmt.Errorf("failed to write cloned container config: %w", err)
	}

	config.InvalidateCache(targetName)

	if autoStart {
		return c.Start(model.StartRequest{Name: targetName})
	}
	return nil
}

// Restore extracts a .tar.gz backup archive into a container.
// If overwrite is false, it restores as a brand new isolated container with an auto-allocated IP.
// If overwrite is true, it safely stops the existing container and replaces its rootfs.
func (c *Client) Restore(req model.RestoreRequest) error {
	if !safeContainerNameRegex.MatchString(req.TargetName) {
		return fmt.Errorf("invalid target container name: %s", req.TargetName)
	}
	cleanFilename := filepath.Base(req.Filename)
	if !strings.HasSuffix(cleanFilename, ".tar.gz") && !strings.HasSuffix(cleanFilename, ".tar") {
		return fmt.Errorf("invalid archive format: must be .tar.gz or .tar")
	}

	bDir := filepath.Clean(GetBackupsDir())
	backupPath := filepath.Join(bDir, cleanFilename)
	if backupPath != filepath.Clean(backupPath) ||
		!strings.HasPrefix(backupPath, bDir+string(filepath.Separator)) {
		return fmt.Errorf("invalid backup filename: %s", req.Filename)
	}
	if _, err := os.Stat(backupPath); err != nil {
		return fmt.Errorf("backup archive not found at %s", backupPath)
	}

	dirs := config.GetContainersDirs()
	if len(dirs) == 0 {
		return fmt.Errorf("no containers directory configured")
	}
	targetDir := filepath.Join(dirs[0], req.TargetName)

	// Jailed extraction only (upstream v7.6.0): a backup archive is still
	// an archive, and restore unpacks it as root.
	kind := rootfsarchive.KindFromName(cleanFilename)
	extractTar := func(destDir string) error {
		return rootfsarchive.Extract(backupPath, destDir, kind)
	}

	// Inherit allowlisted settings from the backup's container.config
	// header (unprivileged above all: a shifted rootfs restored with a
	// privileged config is refused by the backend). container.env and
	// identity keys are never inherited.
	header, err := rootfsarchive.ReadHeaderConfig(backupPath, kind)
	if err != nil {
		return fmt.Errorf("reading backup config header: %w", err)
	}

	writeNewConfig := func(rootfsPath string) error {
		newIP, err := c.AllocateUnusedNATIP()
		if err != nil {
			return fmt.Errorf("failed to allocate free NAT IP: %w", err)
		}
		cfg := map[string]string{}
		for k, v := range header {
			cfg[k] = v
		}
		// Fresh identity and safe defaults win over the header.
		cfg["name"] = req.TargetName
		cfg["hostname"] = req.TargetName
		cfg["rootfs_path"] = rootfsPath
		if cfg["net_mode"] == "" && cfg["net"] == "" {
			cfg["net_mode"] = "nat"
		}
		cfg["static_nat_ip"] = newIP
		cfg["uuid"] = generateUUID()
		cfg["run_at_boot"] = "0"
		cfg["run_at_boot_priority"] = "0"
		if _, ok := cfg["disable_ipv6"]; !ok {
			cfg["disable_ipv6"] = "0"
		}
		coerceUnprivileged(cfg)
		if _, err := os.Stat(filepath.Join(rootfsPath, "etc/arch-release")); err == nil {
			if _, ok := cfg["custom_init"]; !ok {
				cfg["custom_init"] = "/bin/bash"
			}
		}
		keys := make([]string, 0, len(cfg))
		for k := range cfg {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var cfgContent strings.Builder
		cfgContent.WriteString("# Droidspaces Container Configuration (Restored)\n")
		for _, k := range keys {
			cfgContent.WriteString(fmt.Sprintf("%s=%s\n", k, cfg[k]))
		}
		cfgFile := filepath.Join(targetDir, "container.config")
		if err := config.WriteConfigFile(cfgFile, []byte(cfgContent.String()), 0644); err != nil {
			return fmt.Errorf("failed to write container config: %w", err)
		}
		config.InvalidateCache(req.TargetName)
		return nil
	}

	if req.Overwrite {
		existingCfg, cfgErr := config.ReadContainerConfig(req.TargetName)
		if cfgErr == nil && strings.HasSuffix(existingCfg["rootfs_path"], ".img") {
			// Extracting a tar over a sparse image container cannot
			// update the image; refuse instead of reporting success
			// while the container keeps running the old image.
			return fmt.Errorf("restore overwrite into sparse image container %s is not supported; restore as a new container instead", req.TargetName)
		}
		if c.IsRunning(req.TargetName) {
			if err := c.Stop(req.TargetName); err != nil {
				return fmt.Errorf("stopping %s before restore: %w", req.TargetName, err)
			}
			time.Sleep(1 * time.Second)
			if c.IsRunning(req.TargetName) {
				return fmt.Errorf("container %s is still running; restore aborted", req.TargetName)
			}
		}

		rootfsDir := filepath.Join(targetDir, "rootfs")
		if cfgErr == nil && existingCfg["rootfs_path"] != "" {
			rootfsDir = existingCfg["rootfs_path"]
		}
		if err := os.MkdirAll(filepath.Dir(rootfsDir), 0755); err != nil {
			return err
		}
		staging := stagingSibling(rootfsDir)
		if err := extractTar(staging); err != nil {
			_ = os.RemoveAll(staging)
			return err
		}
		if err := swapDirIntoPlace(staging, rootfsDir); err != nil {
			_ = os.RemoveAll(staging)
			return err
		}
		if cfgErr != nil {
			// Overwrite of a container that does not exist yet still
			// needs a config, or the restored rootfs is invisible.
			if err := os.MkdirAll(targetDir, 0755); err != nil {
				return err
			}
			if err := writeNewConfig(rootfsDir); err != nil {
				return err
			}
		} else if v, ok := header["unprivileged"]; ok {
			// The restored rootfs carries the backup's owner state;
			// the config key must describe it, with coercions applied.
			updates := map[string]string{"unprivileged": v}
			if isTruthyValue(v) {
				updates["enable_hw_access"] = "0"
				updates["enable_android_storage"] = "0"
				updates["force_cgroupv1"] = "0"
				updates["privileged"] = ""
				if existingCfg["net_mode"] == "host" {
					updates["net_mode"] = "nat"
				}
				if existingCfg["net"] == "host" {
					updates["net"] = "nat"
				}
			}
			if err := config.WriteContainerConfigKeys(req.TargetName, updates); err != nil {
				return fmt.Errorf("updating container config after restore: %w", err)
			}
			config.InvalidateCache(req.TargetName)
		}
		if req.AutoStart {
			return c.Start(model.StartRequest{Name: req.TargetName})
		}
		return nil
	}

	// Restore as NEW container
	if _, err := os.Stat(targetDir); err == nil {
		return fmt.Errorf("container %s already exists. Choose a different name or enable Overwrite", req.TargetName)
	}

	targetRootFS := filepath.Join(targetDir, "rootfs")
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		return fmt.Errorf("failed to create target container directory: %w", err)
	}
	staging := stagingSibling(targetRootFS)
	if err := extractTar(staging); err != nil {
		_ = os.RemoveAll(staging)
		_ = os.RemoveAll(targetDir)
		return err
	}
	if err := swapDirIntoPlace(staging, targetRootFS); err != nil {
		_ = os.RemoveAll(staging)
		_ = os.RemoveAll(targetDir)
		return err
	}
	if err := writeNewConfig(targetRootFS); err != nil {
		_ = os.RemoveAll(targetDir)
		return err
	}
	if req.AutoStart {
		return c.Start(model.StartRequest{Name: req.TargetName})
	}
	return nil
}

// isTruthyValue mirrors the backend's parse_bool for config values.
func isTruthyValue(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// coerceUnprivileged turns off settings an unprivileged container
// cannot have, matching the create/convert paths.
func coerceUnprivileged(cfg map[string]string) {
	if !isTruthyValue(cfg["unprivileged"]) {
		return
	}
	if cfg["net_mode"] == "host" {
		cfg["net_mode"] = "nat"
	}
	if cfg["net"] == "host" {
		cfg["net"] = "nat"
	}
	cfg["enable_hw_access"] = "0"
	cfg["enable_android_storage"] = "0"
	cfg["force_cgroupv1"] = "0"
	cfg["privileged"] = ""
}

// copyPreserving copies src to dst preserving owners, modes, symlinks
// and (for images) sparseness. It tries reflink first (near-instant on
// filesystems that support it), then plain cp -a, then the bundled
// BusyBox cp -a. There is no lossy fallback: a clone that silently
// resets owners to root or follows symlinks into the host is worse
// than a failed clone, so failure is explicit.
func copyPreserving(src, dst string, sparse bool) error {
	attempts := [][]string{
		{"cp", "--reflink=auto", "-a", src, dst},
		{"cp", "-a", src, dst},
	}
	if sparse {
		attempts = [][]string{
			{"cp", "--sparse=always", "--reflink=auto", "-a", src, dst},
			{"cp", "--sparse=always", "-a", src, dst},
			{"cp", "-a", src, dst},
		}
	}
	if bb := rootfsarchive.BusyBoxPath(); bb != "" {
		attempts = append(attempts, []string{bb, "cp", "-a", src, dst})
	}
	var lastErr error
	var lastOut string
	for _, argv := range attempts {
		out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
		if err == nil {
			return nil
		}
		lastErr, lastOut = err, strings.TrimSpace(string(out))
	}
	return fmt.Errorf("%v: %s", lastErr, lastOut)
}

// regenerateMachineID gives a cloned directory rootfs a fresh
// machine-id so clone and source do not share an identity. Symlinked
// etc/ is left alone: writing through it could leave the rootfs.
func regenerateMachineID(rootfsDir string) {
	etcDir := filepath.Join(rootfsDir, "etc")
	if info, err := os.Lstat(etcDir); err != nil || !info.IsDir() {
		return
	}
	id := generateUUID() + "\n"
	_ = os.WriteFile(filepath.Join(etcDir, "machine-id"), []byte(id), 0644)
	dbusID := filepath.Join(rootfsDir, "var", "lib", "dbus", "machine-id")
	if _, err := os.Lstat(dbusID); err == nil {
		_ = os.WriteFile(dbusID, []byte(id), 0644)
	}
}

// swapDirIntoPlace replaces target with the completed staging dir,
// renaming the old tree aside first and restoring it if the swap
// fails. The old tree is deleted only after the new one is in place,
// so files absent from the new tree do not resurrect and a failure
// never leaves a merged half-old/half-new tree.
func swapDirIntoPlace(staging, target string) error {
	trash := ""
	if _, err := os.Stat(target); err == nil {
		trash = filepath.Join(filepath.Dir(target),
			".trash-"+filepath.Base(target)+"-"+generateUUID()[:12])
		if err := os.Rename(target, trash); err != nil {
			return fmt.Errorf("moving old rootfs aside: %w", err)
		}
	}
	if err := os.Rename(staging, target); err != nil {
		if trash != "" {
			_ = os.Rename(trash, target)
		}
		return fmt.Errorf("installing restored rootfs: %w", err)
	}
	if trash != "" {
		_ = os.RemoveAll(trash)
	}
	return nil
}

func stagingSibling(target string) string {
	return filepath.Join(filepath.Dir(target),
		".staging-"+filepath.Base(target)+"-"+generateUUID()[:12])
}

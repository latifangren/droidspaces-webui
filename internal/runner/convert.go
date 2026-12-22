package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/latifangren/droidspaces-webui/internal/config"
	"github.com/latifangren/droidspaces-webui/internal/rootfsarchive"
)

// StopAll stops every running container at once (upstream `stop --all`,
// v7.6.0). It succeeds when every container stopped or none was running.
func (c *Client) StopAll() error {
	// Claim every container's lifecycle slot: stop --all must not race a
	// convert/start/delete already in flight, and vice versa.
	unlock, err := c.tryLockContainer("*", "stop-all")
	if err != nil {
		return err
	}
	defer unlock()
	// Upstream stop --all gives up after ~35s; the default 30s runner
	// timeout would kill it first and report a false failure.
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	_, err = c.runContext(ctx, "stop", "--all")
	return err
}

var cpusetRegex = regexp.MustCompile(`^\d+(-\d+)?(,\d+(-\d+)?)*$`)

// maxCpusetCPU bounds --cpuset-cpus values; no Android device comes close,
// and the bound rejects overflowed numbers instead of passing them on.
const maxCpusetCPU = 1023

// NormalizeCpusetCPUs trims and validates a --cpuset-cpus list such as
// "0-3,6", returning the clean value callers must use. Empty means no pin.
func NormalizeCpusetCPUs(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if !cpusetRegex.MatchString(s) {
		return "", fmt.Errorf("invalid cpuset_cpus %q: use CPU numbers and ranges such as 0-3,6", s)
	}
	for _, part := range strings.Split(s, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		loN, err := strconv.Atoi(lo)
		if err != nil || loN > maxCpusetCPU {
			return "", fmt.Errorf("invalid cpuset_cpus %q: CPU %s out of range", s, lo)
		}
		if isRange {
			hiN, err := strconv.Atoi(hi)
			if err != nil || hiN > maxCpusetCPU {
				return "", fmt.Errorf("invalid cpuset_cpus %q: CPU %s out of range", s, hi)
			}
			if loN > hiN {
				return "", fmt.Errorf("invalid cpuset_cpus %q: range %s starts after it ends", s, part)
			}
		}
	}
	return s, nil
}

// ValidateCpusetCPUs checks a --cpuset-cpus list such as "0-3,6".
func ValidateCpusetCPUs(s string) error {
	_, err := NormalizeCpusetCPUs(s)
	return err
}

var portForwardRegex = regexp.MustCompile(`^(\d+(-\d+)?)(:(\d+(-\d+)?))?(/(tcp|udp|tcp6|udp6))?$`)

// NormalizePortForwards trims, drops empties, and validates --port
// entries, including the IPv6 forms tcp6/udp6 added upstream in v7.3.0.
// Ranges must span the same count on both sides when both are given.
func NormalizePortForwards(ports []string) ([]string, error) {
	var cleaned []string
	for _, p := range ports {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		m := portForwardRegex.FindStringSubmatch(p)
		if m == nil {
			return nil, fmt.Errorf("invalid port forward %q: use HOST[:CONTAINER][/tcp|udp|tcp6|udp6]", p)
		}
		for _, side := range []string{m[1], m[4]} {
			if side == "" {
				continue
			}
			lo, hi, isRange := strings.Cut(side, "-")
			loN, err := strconv.Atoi(lo)
			if err != nil || loN < 1 || loN > 65535 {
				return nil, fmt.Errorf("invalid port forward %q: port out of range", p)
			}
			if isRange {
				hiN, err := strconv.Atoi(hi)
				if err != nil || hiN < loN || hiN > 65535 {
					return nil, fmt.Errorf("invalid port forward %q: bad port range", p)
				}
			}
		}
		if m[4] != "" && portSpan(m[1]) != portSpan(m[4]) {
			return nil, fmt.Errorf("invalid port forward %q: host and container ranges differ in size", p)
		}
		cleaned = append(cleaned, p)
	}
	return cleaned, nil
}

// ValidatePortForwards checks --port entries; see NormalizePortForwards.
func ValidatePortForwards(ports []string) error {
	_, err := NormalizePortForwards(ports)
	return err
}

func portSpan(side string) int {
	lo, hi, isRange := strings.Cut(side, "-")
	if !isRange {
		return 1
	}
	loN, _ := strconv.Atoi(lo)
	hiN, _ := strconv.Atoi(hi)
	return hiN - loN + 1
}

// NormalizeBinds trims, drops empties, and validates bind mounts of the
// form SRC:DEST[:ro|:rw][:owner[=UID]]. Upstream v7.6.0 refuses to start
// on an unknown bind option, so a typo is rejected here instead of at the
// next start. Paths may not contain the config separators , ; or newline.
func NormalizeBinds(binds []string) ([]string, error) {
	var cleaned []string
	for _, b := range binds {
		b = strings.TrimSpace(b)
		if b == "" {
			continue
		}
		if strings.ContainsAny(b, ",;\n\r") {
			return nil, fmt.Errorf("invalid bind mount %q: paths may not contain , ; or newline", b)
		}
		parts := strings.Split(b, ":")
		if len(parts) < 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
			return nil, fmt.Errorf("invalid bind mount %q: use /host:/container[:ro][:owner]", b)
		}
		seen := map[string]bool{}
		for _, opt := range parts[2:] {
			opt = strings.TrimSpace(opt)
			switch {
			case opt == "ro" || opt == "rw":
				if seen["mode"] {
					return nil, fmt.Errorf("invalid bind mount %q: conflicting ro/rw options", b)
				}
				seen["mode"] = true
			case opt == "owner":
				if seen["owner"] {
					return nil, fmt.Errorf("invalid bind mount %q: duplicate owner option", b)
				}
				seen["owner"] = true
			case strings.HasPrefix(opt, "owner="):
				if seen["owner"] {
					return nil, fmt.Errorf("invalid bind mount %q: duplicate owner option", b)
				}
				seen["owner"] = true
				uid, err := strconv.Atoi(strings.TrimPrefix(opt, "owner="))
				if err != nil || uid < 0 || uid > 65535 {
					return nil, fmt.Errorf("invalid bind mount %q: owner UID must be 0-65535", b)
				}
			default:
				return nil, fmt.Errorf("invalid bind mount %q: unknown option %q (use ro, rw, owner, owner=UID)", b, opt)
			}
		}
		cleaned = append(cleaned, b)
	}
	return cleaned, nil
}

// ValidateBinds checks bind mounts; see NormalizeBinds.
func ValidateBinds(binds []string) error {
	_, err := NormalizeBinds(binds)
	return err
}

// rootfsPathRegex is the character set a container rootfs path may use.
// Conversion hands the path to convert_rootfs.sh as one exec argument (no
// shell), and this allowlist keeps shell metacharacters and control
// characters from a hand-edited container.config out of that command.
var rootfsPathRegex = regexp.MustCompile(`^[A-Za-z0-9/._+@% -]+$`)

// validateRootfsPath resolves rootfs to an absolute, cleaned path and
// rejects anything outside the allowlist or the filesystem root itself.
func validateRootfsPath(rootfs string) (string, error) {
	if !rootfsPathRegex.MatchString(rootfs) {
		return "", fmt.Errorf("invalid rootfs path %q", rootfs)
	}
	abs, err := filepath.Abs(rootfs)
	if err != nil {
		return "", fmt.Errorf("invalid rootfs path %q: %w", rootfs, err)
	}
	abs = filepath.Clean(abs)
	if abs == string(filepath.Separator) {
		return "", fmt.Errorf("refusing to convert / as a rootfs")
	}
	return abs, nil
}

// shiftRootfs moves every owner in rootfs into (up) or out of (down) the
// unprivileged id range, via the bundled upstream convert_rootfs.sh. The
// script never touches container.config; ordering that write against the
// shift is the caller's job, and it is the safety of the conversion.
func shiftRootfs(rootfs string, up bool) (string, error) {
	rootfs, err := validateRootfsPath(rootfs)
	if err != nil {
		return "", err
	}
	script := rootfsarchive.ScriptPath("convert_rootfs.sh")
	if script == "" {
		return "", fmt.Errorf("convert_rootfs.sh not found; reinstall the module bundle")
	}
	dir := "down"
	if up {
		dir = "up"
	}
	shPath := "/system/bin/sh"
	if _, err := os.Stat(shPath); err != nil {
		shPath = "sh"
	}
	cmd := exec.Command(shPath, script, dir, strconv.Itoa(rootfsarchive.IDMAPBase), rootfs)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("convert_rootfs.sh %s failed: %w (output: %s)",
			dir, err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func checkConvertible(rootfs string) error {
	rootfs, err := validateRootfsPath(rootfs)
	if err != nil {
		return err
	}
	script := rootfsarchive.ScriptPath("convert_rootfs.sh")
	if script == "" {
		return fmt.Errorf("convert_rootfs.sh not found; reinstall the module bundle")
	}
	shPath := "/system/bin/sh"
	if _, err := os.Stat(shPath); err != nil {
		shPath = "sh"
	}
	// `stop` returns when init exits; the monitor unmounts the rootfs
	// after that, so a refusal gets a little time to change.
	deadline := time.Now().Add(10 * time.Second)
	for {
		cmd := exec.Command(shPath, script, "check",
			strconv.Itoa(rootfsarchive.IDMAPBase), rootfs)
		out, err := cmd.CombinedOutput()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("container cannot be converted yet: %s",
				strings.TrimSpace(string(out)))
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// convertMarkerPath is the half-finished-conversion marker for a container.
func convertMarkerPath(name string) string {
	return filepath.Join(findContainerDir(name), ".ds-convert")
}

// convertPending reports whether a conversion marker is present.
func convertPending(name string) bool {
	_, err := os.Stat(convertMarkerPath(name))
	return err == nil
}

// preflightConvert checks, before anything is stopped, that the rootfs and
// the bundled convert script are actually there.
func preflightConvert(rootfs string) error {
	if _, err := validateRootfsPath(rootfs); err != nil {
		return err
	}
	if _, err := os.Stat(rootfs); err != nil {
		return fmt.Errorf("rootfs %s not found; nothing was changed", rootfs)
	}
	if rootfsarchive.ScriptPath("convert_rootfs.sh") == "" {
		return fmt.Errorf("convert_rootfs.sh not found; reinstall the module bundle; nothing was changed")
	}
	return nil
}

// ConvertContainer converts an installed container between privileged and
// unprivileged, mirroring upstream's ContainerConverter ordering:
//
//   - to unprivileged, the rootfs is shifted first and the config key
//     written last;
//   - to privileged, the key is cleared first and the rootfs shifted last.
//
// The backend refuses a shifted rootfs without the key and an unshifted
// one with it, so whatever stops in between leaves a container that does
// not start, never one running a rootfs on the wrong side. A failed shift
// is rolled back the other way when possible. Converting to the side the
// container is already on is a no-op unless a marker shows a half-finished
// conversion, which this call then finishes.
func (c *Client) ConvertContainer(name string, toUnprivileged bool) (string, error) {
	if !safeContainerNameRegex.MatchString(name) {
		return "", fmt.Errorf("invalid container name: %s", name)
	}
	unlock, err := c.tryLockContainer(name, "convert")
	if err != nil {
		return "", err
	}
	defer unlock()

	cfg, err := config.ReadContainerConfig(name)
	if err != nil {
		return "", fmt.Errorf("container not found: %w", err)
	}
	rootfs := cfg["rootfs_path"]
	if rootfs == "" {
		return "", fmt.Errorf("container %s has no rootfs_path in its config", name)
	}
	marker := convertMarkerPath(name)
	if isTruthy(cfg["unprivileged"]) == toUnprivileged && !convertPending(name) {
		side := "privileged"
		if toUnprivileged {
			side = "unprivileged"
		}
		return fmt.Sprintf("Container %s is already %s; nothing to do.\n", name, side), nil
	}
	if err := preflightConvert(rootfs); err != nil {
		return "", err
	}

	var log strings.Builder
	stopped := false
	running, err := c.IsRunningE(name)
	if err != nil {
		return log.String(), fmt.Errorf("could not tell whether container is running, nothing was changed: %w", err)
	}
	if running {
		log.WriteString("Stopping the container...\n")
		if err := c.stopInternal(name); err != nil {
			return log.String(), fmt.Errorf("could not stop container, nothing was changed: %w", err)
		}
		stopped = true
		time.Sleep(1 * time.Second)
	}
	stoppedNote := ""
	if stopped {
		stoppedNote = "; the container is now stopped"
	}
	if err := checkConvertible(rootfs); err != nil {
		return log.String(), fmt.Errorf("%w%s", err, stoppedNote)
	}

	direction := "down"
	if toUnprivileged {
		direction = "up"
	}
	if err := os.WriteFile(marker, []byte(direction+"\n"), 0644); err != nil {
		return log.String(), fmt.Errorf("could not write conversion marker, nothing was changed%s: %w", stoppedNote, err)
	}

	writeKey := func(unprivileged bool) error {
		updates := map[string]string{"unprivileged": boolToStr(unprivileged)}
		if unprivileged {
			// Settings an unprivileged container cannot have, turned off
			// in the same write (upstream coerces these too).
			if cfg["net_mode"] == "host" || cfg["net"] == "host" {
				updates["net_mode"] = "nat"
				updates["net"] = "nat"
			}
			updates["enable_hw_access"] = "0"
			updates["enable_android_storage"] = "0"
			updates["force_cgroupv1"] = "0"
			updates["privileged"] = ""
		}
		if err := config.WriteContainerConfigKeys(name, updates); err != nil {
			return err
		}
		config.InvalidateCache(name)
		return nil
	}

	if !toUnprivileged {
		if err := writeKey(false); err != nil {
			_ = os.Remove(marker)
			return log.String(), fmt.Errorf("could not update container.config, nothing was changed%s: %w", stoppedNote, err)
		}
	}

	out, shiftErr := shiftRootfs(rootfs, toUnprivileged)
	log.WriteString(out)
	if shiftErr != nil {
		log.WriteString("The conversion did not finish. Putting the container back as it was...\n")
		backOut, backErr := shiftRootfs(rootfs, !toUnprivileged)
		log.WriteString(backOut)
		restored := backErr == nil
		if restored && !toUnprivileged {
			restored = writeKey(true) == nil
		}
		if restored {
			_ = os.Remove(marker)
			return log.String(), fmt.Errorf("%v; the container is as it was and starts as before%s", shiftErr, stoppedNote)
		}
		return log.String(), fmt.Errorf("%v; the container stays stopped and will not start like this, convert once more to finish it", shiftErr)
	}

	if toUnprivileged {
		if err := writeKey(true); err != nil {
			return log.String(), fmt.Errorf("rootfs converted but container.config could not be written: %w; convert once more to finish it", err)
		}
	}
	_ = os.Remove(marker)
	log.WriteString("Conversion completed successfully!\n")
	return log.String(), nil
}

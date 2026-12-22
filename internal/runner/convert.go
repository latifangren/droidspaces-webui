package runner

import (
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
	_, err := c.run("stop", "--all")
	return err
}

var cpusetRegex = regexp.MustCompile(`^\d+(-\d+)?(,\d+(-\d+)?)*$`)

// ValidateCpusetCPUs checks a --cpuset-cpus list such as "0-3,6".
// Empty means no pin and is valid.
func ValidateCpusetCPUs(s string) error {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if !cpusetRegex.MatchString(s) {
		return fmt.Errorf("invalid cpuset_cpus %q: use CPU numbers and ranges such as 0-3,6", s)
	}
	for _, part := range strings.Split(s, ",") {
		if lo, hi, ok := strings.Cut(part, "-"); ok {
			loN, _ := strconv.Atoi(lo)
			hiN, _ := strconv.Atoi(hi)
			if loN > hiN {
				return fmt.Errorf("invalid cpuset_cpus %q: range %s starts after it ends", s, part)
			}
		}
	}
	return nil
}

var portForwardRegex = regexp.MustCompile(`^(\d+(-\d+)?)(:(\d+(-\d+)?))?(/(tcp|udp|tcp6|udp6))?$`)

// ValidatePortForwards checks --port entries, including the IPv6 forms
// tcp6/udp6 added upstream in v7.3.0. Ranges must span the same count on
// both sides when both are given.
func ValidatePortForwards(ports []string) error {
	for _, p := range ports {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		m := portForwardRegex.FindStringSubmatch(p)
		if m == nil {
			return fmt.Errorf("invalid port forward %q: use HOST[:CONTAINER][/tcp|udp|tcp6|udp6]", p)
		}
		for _, side := range []string{m[1], m[4]} {
			if side == "" {
				continue
			}
			lo, hi, isRange := strings.Cut(side, "-")
			loN, _ := strconv.Atoi(lo)
			if loN < 1 || loN > 65535 {
				return fmt.Errorf("invalid port forward %q: port out of range", p)
			}
			if isRange {
				hiN, _ := strconv.Atoi(hi)
				if hiN < loN || hiN > 65535 {
					return fmt.Errorf("invalid port forward %q: bad port range", p)
				}
			}
		}
		if m[4] != "" {
			hostSpan := portSpan(m[1])
			guestSpan := portSpan(m[4])
			if hostSpan != guestSpan {
				return fmt.Errorf("invalid port forward %q: host and container ranges differ in size", p)
			}
		}
	}
	return nil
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
// is rolled back the other way when possible.
func (c *Client) ConvertContainer(name string, toUnprivileged bool) (string, error) {
	if !safeContainerNameRegex.MatchString(name) {
		return "", fmt.Errorf("invalid container name: %s", name)
	}
	cfg, err := config.ReadContainerConfig(name)
	if err != nil {
		return "", fmt.Errorf("container not found: %w", err)
	}
	rootfs := cfg["rootfs_path"]
	if rootfs == "" {
		return "", fmt.Errorf("container %s has no rootfs_path in its config", name)
	}
	if isTruthy(cfg["unprivileged"]) == toUnprivileged {
		// Still allow the call: it is also how a half-finished conversion
		// is finished, because the shift is idempotent.
	}

	var log strings.Builder
	if c.IsRunning(name) {
		log.WriteString("Stopping the container...\n")
		if err := c.Stop(name); err != nil {
			return log.String(), fmt.Errorf("could not stop container, nothing was changed: %w", err)
		}
		time.Sleep(1 * time.Second)
	}
	if err := checkConvertible(rootfs); err != nil {
		return log.String(), err
	}

	marker := filepath.Join(findContainerDir(name), ".ds-convert")
	direction := "down"
	if toUnprivileged {
		direction = "up"
	}
	if err := os.WriteFile(marker, []byte(direction+"\n"), 0644); err != nil {
		return log.String(), fmt.Errorf("could not write conversion marker, nothing was changed: %w", err)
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
			return log.String(), fmt.Errorf("could not update container.config, nothing was changed: %w", err)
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
			return log.String(), fmt.Errorf("%v; the container is as it was and starts as before", shiftErr)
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

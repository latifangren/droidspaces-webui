package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/latifangren/droidspaces-webui/internal/config"
	"github.com/latifangren/droidspaces-webui/internal/hardware"
	"github.com/latifangren/droidspaces-webui/internal/model"
	"github.com/latifangren/droidspaces-webui/internal/network"
)

type Client struct {
	binPath string

	// opsMu guards ops, the set of containers with a lifecycle operation
	// (start/stop/restart/delete/convert/update-config) in flight. A
	// second operation on the same container is rejected, not queued:
	// these operations shift rootfs owners and rewrite config, so running
	// two at once can leave key and owners inconsistent.
	opsMu sync.Mutex
	ops   map[string]string
}

// tryLockContainer claims the lifecycle slot for name or fails with a
// clear error naming the operation already running.
func (c *Client) tryLockContainer(name, op string) (func(), error) {
	c.opsMu.Lock()
	defer c.opsMu.Unlock()
	if c.ops == nil {
		c.ops = make(map[string]string)
	}
	if running, ok := c.ops[name]; ok {
		return nil, fmt.Errorf("container %s is busy: %s already in progress", name, running)
	}
	if name != "*" {
		if running, ok := c.ops["*"]; ok {
			return nil, fmt.Errorf("container %s is busy: %s already in progress", name, running)
		}
	} else if len(c.ops) > 0 {
		for other, running := range c.ops {
			return nil, fmt.Errorf("container %s is busy: %s already in progress", other, running)
		}
	}
	c.ops[name] = op
	return func() {
		c.opsMu.Lock()
		delete(c.ops, name)
		c.opsMu.Unlock()
	}, nil
}

// reservedContainerNames collide with exact API routes under
// /api/containers/, so a container with one of these names could never be
// managed through the API.
var reservedContainerNames = map[string]bool{"stop-all": true, "restore": true}

// validateStartName checks a name on the create/start path.
func validateStartName(name string) error {
	if !safeContainerNameRegex.MatchString(name) {
		return fmt.Errorf("invalid container name: %s", name)
	}
	if reservedContainerNames[name] {
		return fmt.Errorf("container name %q is reserved", name)
	}
	return nil
}

func NewClient() *Client {
	candidates := []string{
		"/data/local/Droidspaces/bin/droidspaces",
		"/data/adb/ksu/bin/droidspaces",
		"/system/bin/droidspaces",
		"droidspaces",
	}

	bin := "droidspaces"
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			bin = c
			break
		}
	}

	return &Client{binPath: bin}
}

func (c *Client) BinaryPath() string {
	return c.binPath
}

func (c *Client) run(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return c.runContext(ctx, args...)
}

func (c *Client) runContext(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, c.binPath, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		outErr := strings.TrimSpace(stderr.String())
		if outErr == "" {
			outErr = strings.TrimSpace(stdout.String())
		}
		return stdout.String(), fmt.Errorf("%w: %s", err, outErr)
	}
	return stdout.String(), nil
}

// Config Delegation
func (c *Client) ReadContainerConfig(name string) (map[string]string, error) {
	return config.ReadContainerConfig(name)
}

func (c *Client) WriteContainerConfigKeys(name string, updates map[string]string) error {
	return config.WriteContainerConfigKeys(name, updates)
}

// Boot Priority Delegation
func (c *Client) GetBootPriorities() ([]model.BootPriorityItem, error) {
	show, _ := c.Show()
	runningMap := make(map[string]bool)
	if show != nil {
		for _, r := range show.Running {
			runningMap[r.Name] = true
		}
	}
	return config.GetBootPriorities(runningMap)
}

func (c *Client) SetBootPriorities(items []model.BootPriorityItem) error {
	return config.SetBootPriorities(items)
}

// Network Delegation
func (c *Client) ListHostNetworkInterfaces() ([]model.NetworkInterfaceInfo, error) {
	return network.ListHostNetworkInterfaces()
}

func (c *Client) Show() (*model.ShowResult, error) {
	return c.ShowContext(context.Background())
}

// ShowContext reads container state while honoring the caller's deadline.
func (c *Client) ShowContext(ctx context.Context) (*model.ShowResult, error) {
	out, err := c.runContext(ctx, "show", "--json")
	if err != nil {
		var fbErr error
		out, fbErr = c.runContext(ctx, "show", "--format")
		if fbErr != nil {
			return nil, err
		}
	}

	var res model.ShowResult
	cleanJSON := ExtractJSON(out)
	if err := json.Unmarshal([]byte(cleanJSON), &res); err != nil {
		return nil, fmt.Errorf("failed to parse show output: %w", err)
	}

	seenPID := make(map[int]bool)
	seenName := make(map[string]bool)
	var dedupedRunning []model.ContainerSummary

	for _, item := range res.Running {
		if item.PID > 0 && seenPID[item.PID] {
			continue
		}
		if item.Name != "" && seenName[item.Name] {
			continue
		}
		item.Status = "running"
		item.CPUPercent = hardware.GetContainerCPU(item.Name, item.PID)
		if item.CPUPercent == 0 && item.CPUPermill > 0 {
			item.CPUPercent = float64(item.CPUPermill) / 10.0
		}
		if item.PID > 0 {
			seenPID[item.PID] = true
		}
		if item.Name != "" {
			seenName[item.Name] = true
			if cfg, err := config.ReadContainerConfig(item.Name); err == nil {
				if cfg["run_at_boot"] == "1" || cfg["run_at_boot"] == "true" {
					item.RunAtBoot = true
				}
				if prio, err := strconv.Atoi(cfg["run_at_boot_priority"]); err == nil {
					item.RunAtBootPriority = prio
				}
				if item.RootFS == "" {
					item.RootFS = cfg["rootfs_path"]
				}
				rawPorts := cfg["port_forwards"]
				if rawPorts == "" {
					rawPorts = cfg["port"]
				}
				item.PortMappings = ParsePortMappings(rawPorts)
				if item.IP == "" {
					if staticIP, ok := cfg["static_nat_ip"]; ok && staticIP != "" {
						item.IP = staticIP
					} else if cfgIP, ok := cfg["ip"]; ok && cfgIP != "" {
						item.IP = cfgIP
					}
				}
				item.Net = cfg["net_mode"]
				if item.Net == "" {
					item.Net = cfg["net"]
				}
				item.MacvlanParent = cfg["macvlan_parent"]
				item.MacvlanMode = cfg["macvlan_mode"]
				if cfg["enable_anland"] == "1" || cfg["enable_anland"] == "true" {
					item.Anland = true
				}
				if !item.SwapAllowed && (cfg["allow_swap"] == "1" || cfg["allow_swap"] == "true") {
					item.SwapAllowed = true
				}
			}
			if item.RootFS != "" {
				item.DiskSize, item.DiskSizeBytes = GetContainerDiskSize(item.RootFS)
			}
			item.InitSystem = c.DetectInitSystem(item.Name)
		}
		dedupedRunning = append(dedupedRunning, item)
	}
	res.Running = dedupedRunning

	// Scan workspace Containers directory for stopped containers
	for _, cdir := range config.GetContainersDirs() {
		entries, err := os.ReadDir(cdir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			name := ent.Name()
			if seenName[name] {
				continue
			}

			stoppedSummary := model.ContainerSummary{
				Name:   name,
				Status: "stopped",
				PID:    0,
			}

			if cfg, err := config.ReadContainerConfig(name); err == nil {
				stoppedSummary.Hostname = cfg["hostname"]
				stoppedSummary.RootFS = cfg["rootfs_path"]
				stoppedSummary.IP = cfg["ip"]
				if stoppedSummary.IP == "" {
					if staticIP, ok := cfg["static_nat_ip"]; ok && staticIP != "" {
						stoppedSummary.IP = staticIP
					}
				}
				if cfg["run_at_boot"] == "1" || cfg["run_at_boot"] == "true" {
					stoppedSummary.RunAtBoot = true
				}
				if prio, err := strconv.Atoi(cfg["run_at_boot_priority"]); err == nil {
					stoppedSummary.RunAtBootPriority = prio
				}
				rawPorts := cfg["port_forwards"]
				if rawPorts == "" {
					rawPorts = cfg["port"]
				}
				stoppedSummary.PortMappings = ParsePortMappings(rawPorts)
				stoppedSummary.Net = cfg["net_mode"]
				if stoppedSummary.Net == "" {
					stoppedSummary.Net = cfg["net"]
				}
				stoppedSummary.MacvlanParent = cfg["macvlan_parent"]
				stoppedSummary.MacvlanMode = cfg["macvlan_mode"]
				stoppedSummary.Anland = cfg["enable_anland"] == "1" || cfg["enable_anland"] == "true"
				stoppedSummary.SwapAllowed = cfg["allow_swap"] == "1" || cfg["allow_swap"] == "true"
			}
			if stoppedSummary.RootFS != "" {
				stoppedSummary.DiskSize, stoppedSummary.DiskSizeBytes = GetContainerDiskSize(stoppedSummary.RootFS)
			}

			stoppedSummary.InitSystem = c.DetectInitSystem(name)
			res.Stopped = append(res.Stopped, stoppedSummary)
			seenName[name] = true
		}
	}

	res.PortMatrix = ParsePortMatrix(res.Running, res.Stopped)
	res.Total = len(res.Running) + len(res.Stopped)
	return &res, nil
}

func (c *Client) Info(name string) (map[string]interface{}, error) {
	out, err := c.run("info", "--name="+name, "--json")
	if err != nil {
		var fbErr error
		out, fbErr = c.run("info", "--name="+name, "--format")
		if fbErr != nil {
			return nil, err
		}
	}

	var res map[string]interface{}
	cleanJSON := ExtractJSON(out)
	if err := json.Unmarshal([]byte(cleanJSON), &res); err != nil {
		return nil, fmt.Errorf("failed to parse info output: %w", err)
	}
	if cfg, err := config.ReadContainerConfig(name); err == nil {
		rootfs := cfg["rootfs_path"]
		if rootfs != "" {
			res["rootfs_path"] = rootfs
			dSize, dBytes := GetContainerDiskSize(rootfs)
			res["disk_size"] = dSize
			res["disk_size_bytes"] = dBytes
		}
	}
	return res, nil
}

func (c *Client) cleanupRogueConfigs() {
	dirs := []string{
		"/data/local/Droidspaces/rootfs",
		"/data/adb/droidspaces/rootfs",
		"/var/lib/Droidspaces/rootfs",
		"/tmp/droidspaces/rootfs",
	}
	for _, d := range dirs {
		_ = os.Remove(filepath.Join(d, "container.config"))
	}
}

var pidsDirs = []string{
	"/data/local/Droidspaces/Pids",
	"/var/lib/Droidspaces/Pids",
}

func (c *Client) pruneStalePID(name string) {
	if !safeContainerNameRegex.MatchString(name) {
		return
	}
	c.cleanupRogueConfigs()
	for _, pdir := range pidsDirs {
		pidFile := filepath.Join(pdir, name+".pid")
		data, err := os.ReadFile(pidFile)
		if err != nil {
			continue
		}
		pidStr := strings.TrimSpace(string(data))
		pid, err := strconv.Atoi(pidStr)
		if err != nil || pid <= 0 {
			_ = os.Remove(pidFile)
			continue
		}

		procPath := fmt.Sprintf("/proc/%d", pid)
		if _, err := os.Stat(procPath); err != nil {
			_ = os.Remove(pidFile)
			continue
		}

		cfgPath := filepath.Join(procPath, "root", "run", "droidspaces", "container.config")
		if cfgData, err := os.ReadFile(cfgPath); err == nil {
			matched := false
			for _, line := range strings.Split(string(cfgData), "\n") {
				if strings.TrimSpace(line) == "name="+name {
					matched = true
					break
				}
			}
			if !matched {
				_ = os.Remove(pidFile)
			}
		} else {
			_ = os.Remove(pidFile)
		}
	}
}

// readExistingConfig distinguishes "no container yet" (nil, nil) from a
// config that exists but cannot be read, which must fail the start instead
// of being mistaken for a brand-new container.
func readExistingConfig(name string) (map[string]string, error) {
	if err := validateStartName(name); err != nil {
		return nil, err
	}
	exists := false
	for _, cdir := range config.GetContainersDirs() {
		cdir = filepath.Clean(cdir)
		cfgPath := filepath.Join(cdir, name, "container.config")
		if !strings.HasPrefix(cfgPath, cdir+string(filepath.Separator)) {
			continue
		}
		if _, err := os.Stat(cfgPath); err == nil {
			exists = true
			break
		}
	}
	cfg, err := config.ReadContainerConfig(name)
	if err != nil {
		if exists {
			return nil, fmt.Errorf("container %s config exists but cannot be read: %w", name, err)
		}
		return nil, nil
	}
	return cfg, nil
}

// rootfsReferencedByOther reports whether another container's config points
// at (or inside, or around) rootfs. Shifting such a tree would break that
// container, so an unprivileged create must refuse it.
func rootfsReferencedByOther(name, rootfs string) (string, error) {
	target, err := filepath.Abs(rootfs)
	if err != nil {
		return "", err
	}
	target = filepath.Clean(target)
	overlaps := func(other string) bool {
		otherAbs, err := filepath.Abs(other)
		if err != nil {
			return false
		}
		otherAbs = filepath.Clean(otherAbs)
		return otherAbs == target ||
			strings.HasPrefix(otherAbs, target+string(filepath.Separator)) ||
			strings.HasPrefix(target, otherAbs+string(filepath.Separator))
	}
	for _, cdir := range config.GetContainersDirs() {
		entries, err := os.ReadDir(cdir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if !ent.IsDir() || ent.Name() == name {
				continue
			}
			if _, err := os.Stat(filepath.Join(cdir, ent.Name(), "container.config")); err != nil {
				continue
			}
			cfg, err := config.ReadContainerConfig(ent.Name())
			if err != nil {
				return "", fmt.Errorf("cannot verify rootfs ownership: config of %s is unreadable: %w", ent.Name(), err)
			}
			if other := cfg["rootfs_path"]; other != "" && overlaps(other) {
				return ent.Name(), nil
			}
		}
	}
	return "", nil
}

// preflightUnprivilegedRootfs checks everything that can be checked before
// owners are shifted, so a doomed create does not leave a shifted rootfs
// with no config recording it.
func preflightUnprivilegedRootfs(name, rootfs string) error {
	clean, err := validateRootfsPath(rootfs)
	if err != nil {
		return err
	}
	info, err := os.Stat(clean)
	if err != nil {
		return fmt.Errorf("rootfs %s not found", clean)
	}
	if other, err := rootfsReferencedByOther(name, clean); err != nil {
		return err
	} else if other != "" {
		return fmt.Errorf("rootfs %s is already used by container %s; refusing to shift its owners", clean, other)
	}
	if info.IsDir() {
		// The container root inside is an ordinary host user, so every
		// directory above the rootfs must be searchable by others.
		for dir := filepath.Dir(clean); ; dir = filepath.Dir(dir) {
			st, err := os.Stat(dir)
			if err != nil {
				return fmt.Errorf("cannot check parent directory %s: %w", dir, err)
			}
			if st.Mode().Perm()&0001 == 0 {
				if err := os.Chmod(dir, st.Mode().Perm()|0001); err != nil {
					return fmt.Errorf("parent directory %s is not searchable by others and cannot be fixed: %w", dir, err)
				}
			}
			if dir == string(filepath.Separator) {
				break
			}
		}
	}
	return checkConvertible(clean)
}

func (c *Client) Start(req model.StartRequest) error {
	if err := validateStartName(req.Name); err != nil {
		return err
	}
	cpuset, err := NormalizeCpusetCPUs(req.CpusetCPUs)
	if err != nil {
		return err
	}
	req.CpusetCPUs = cpuset
	ports, err := NormalizePortForwards(req.Port)
	if err != nil {
		return err
	}
	req.Port = ports
	binds, err := NormalizeBinds(req.Binds)
	if err != nil {
		return err
	}
	req.Binds = binds

	unlock, err := c.tryLockContainer(req.Name, "start")
	if err != nil {
		return err
	}
	defer unlock()
	return c.startInternal(req)
}

func (c *Client) startInternal(req model.StartRequest) error {
	c.cleanupRogueConfigs()
	c.pruneStalePID(req.Name)
	defer c.cleanupRogueConfigs()

	cfg, err := readExistingConfig(req.Name)
	if err != nil {
		return err
	}
	if req.RootFS == "" && cfg != nil {
		req.RootFS = cfg["rootfs_path"]
	}
	if req.CustomInit == "" && cfg != nil && cfg["custom_init"] != "" {
		req.CustomInit = cfg["custom_init"]
	}
	if req.CustomInit == "" && req.RootFS != "" && !strings.HasSuffix(req.RootFS, ".img") {
		if strings.Contains(strings.ToLower(req.RootFS), "arch") {
			req.CustomInit = "/bin/bash"
		}
	}

	// Unprivileged is a property of the rootfs, not a plain switch: a new
	// container's rootfs is shifted into the id range before its first
	// start, and an existing privileged container must go through the
	// convert flow instead of being silently shifted here.
	shiftedRootfs := ""
	if req.Unprivileged {
		switch {
		case cfg != nil && isTruthy(cfg["unprivileged"]):
			// Already unprivileged; the flag below just re-asserts it.
		case cfg != nil:
			return fmt.Errorf("container %s already exists as privileged; use Convert to unprivileged instead", req.Name)
		default:
			rootfs := req.RootFS
			if rootfs == "" {
				rootfs = req.RootFSImg
			}
			if rootfs == "" {
				return fmt.Errorf("unprivileged container needs a rootfs to convert")
			}
			if err := preflightUnprivilegedRootfs(req.Name, rootfs); err != nil {
				return err
			}
			if _, err := shiftRootfs(rootfs, true); err != nil {
				return err
			}
			shiftedRootfs = rootfs
		}
		// Settings an unprivileged container cannot have (upstream
		// coerces these with a warning; be explicit instead).
		if req.Net == "host" {
			req.Net = "nat"
		}
		req.HWAccess = false
		req.AndroidStorage = false
		req.ForceCgroupV1 = false
		req.Privileged = ""
	}

	args := []string{"start", "--name=" + req.Name}
	if req.RootFS != "" {
		args = append(args, "--rootfs="+req.RootFS)
	}
	if req.RootFSImg != "" {
		args = append(args, "--rootfs-img="+req.RootFSImg)
	}
	if req.Hostname != "" {
		args = append(args, "--hostname="+req.Hostname)
	}
	if req.Conf != "" {
		args = append(args, "--conf="+req.Conf)
	}
	if req.Net != "" {
		args = append(args, "--net="+req.Net)
	}
	if req.MacvlanParent != "" {
		args = append(args, "--macvlan-parent="+req.MacvlanParent)
	}
	if req.MacvlanMode != "" {
		args = append(args, "--macvlan-mode="+req.MacvlanMode)
	}
	if req.Net == "gateway" && strings.TrimSpace(req.Gateway) == "" {
		show, err := c.Show()
		if err == nil && show != nil && len(show.Running) > 0 {
			for _, r := range show.Running {
				lower := strings.ToLower(r.Name)
				if strings.Contains(lower, "openwrt") || strings.Contains(lower, "router") || strings.Contains(lower, "gateway") {
					req.Gateway = r.Name
					break
				}
			}
			if req.Gateway == "" {
				req.Gateway = show.Running[0].Name
			}
		}
		if req.Gateway == "" {
			req.Gateway = "openwrt-01"
		}
	}
	if req.Gateway != "" {
		args = append(args, "--gateway="+req.Gateway)
	}
	if req.GatewayNet != "" {
		args = append(args, "--gateway-net="+req.GatewayNet)
	}
	if req.GatewayIface != "" {
		args = append(args, "--gateway-iface="+req.GatewayIface)
	}
	if req.GatewayBridge != "" {
		args = append(args, "--gateway-bridge="+req.GatewayBridge)
	}
	if req.NATIP != "" {
		args = append(args, "--nat-ip="+req.NATIP)
	}
	if req.Upstream != "" {
		args = append(args, "--upstream="+req.Upstream)
	}
	for _, p := range req.Port {
		args = append(args, "--port="+p)
	}
	if req.DNS != "" {
		args = append(args, "--dns="+req.DNS)
	}
	if req.DisableIPv6 {
		args = append(args, "--disable-ipv6")
	}
	if req.AndroidStorage {
		args = append(args, "-S")
	}
	if req.HWAccess {
		args = append(args, "-H")
	}
	if req.GPU {
		args = append(args, "--gpu")
	}
	if req.TermuxX11 || req.X11 {
		args = append(args, "--x11")
	}
	if req.VirGL {
		args = append(args, "--virgl")
	}
	if req.PulseAudio {
		args = append(args, "--pulse-audio")
	}
	if req.Anland {
		args = append(args, "--anland")
	}
	if req.SELinuxPermissive {
		args = append(args, "-P")
	}
	if req.Volatile {
		args = append(args, "-V")
	}
	if req.ForceCgroupV1 {
		args = append(args, "--force-cgroupv1")
	}
	if req.AllowSwap {
		args = append(args, "--allow-swap")
	}
	if req.Memory != "" {
		args = append(args, "--memory="+req.Memory)
	}
	if req.CPUs != "" {
		args = append(args, "--cpus="+req.CPUs)
	}
	if req.PIDsLimit != "" {
		args = append(args, "--pids-limit="+req.PIDsLimit)
	}
	if req.Privileged != "" {
		args = append(args, "--privileged="+req.Privileged)
	}
	if req.Unprivileged {
		args = append(args, "--unprivileged")
	}
	if req.CpusetCPUs != "" {
		args = append(args, "--cpuset-cpus="+req.CpusetCPUs)
	}
	if req.AllowSandboxing {
		args = append(args, "--allow-sandboxing")
	}
	if req.CustomInit != "" {
		args = append(args, "--init="+req.CustomInit)
	}
	if len(req.EnvVars) > 0 {
		var sb strings.Builder
		for _, e := range req.EnvVars {
			trimmed := strings.TrimSpace(e)
			if trimmed != "" {
				sb.WriteString(trimmed)
				sb.WriteString("\n")
			}
		}
		if sb.Len() > 0 {
			tmpFile, err := os.CreateTemp("", "ds_env_*.txt")
			if err == nil {
				envPath := tmpFile.Name()
				_, writeErr := tmpFile.WriteString(sb.String())
				closeErr := tmpFile.Close()
				if writeErr == nil && closeErr == nil {
					args = append(args, "-E", envPath)
					defer os.Remove(envPath)
				} else {
					_ = os.Remove(envPath)
				}
			}
		}
	}
	for _, b := range req.Binds {
		args = append(args, "-B", b)
	}

	_, err = c.run(args...)
	if err != nil {
		if shiftedRootfs != "" {
			// The rootfs was shifted for a container that never started.
			// Roll the owners back unless a config recording the
			// unprivileged state was already written, in which case the
			// shifted tree is the consistent side to keep.
			if cfgNow, cfgErr := readExistingConfig(req.Name); cfgErr == nil &&
				cfgNow != nil && isTruthy(cfgNow["unprivileged"]) {
				return fmt.Errorf("%w; rootfs owners were shifted and container.config records unprivileged, retry start or convert to finish", err)
			}
			if _, backErr := shiftRootfs(shiftedRootfs, false); backErr != nil {
				return fmt.Errorf("%w; rootfs owners were shifted and rollback failed (%v), convert the rootfs back before creating a privileged container from it", err, backErr)
			}
			return fmt.Errorf("%w; rootfs owner shift was rolled back", err)
		}
		return err
	}

	// Persist boot settings if specified
	updates := make(map[string]string)
	if req.AllowSwap {
		updates["allow_swap"] = "1"
	} else {
		updates["allow_swap"] = "0"
	}
	if req.RunAtBoot {
		updates["run_at_boot"] = "1"
		updates["run_at_boot_priority"] = strconv.Itoa(req.RunAtBootPriority)
	} else {
		updates["run_at_boot"] = "0"
		updates["run_at_boot_priority"] = "0"
	}
	if req.CustomInit != "" {
		updates["custom_init"] = req.CustomInit
	}
	if req.Anland {
		updates["enable_anland"] = "1"
	}
	_ = config.WriteContainerConfigKeys(req.Name, updates)

	return nil
}

func (c *Client) Stop(name string) error {
	unlock, err := c.tryLockContainer(name, "stop")
	if err != nil {
		return err
	}
	defer unlock()
	return c.stopInternal(name)
}

// stopInternal stops without the lifecycle lock; callers that already hold
// it (convert, delete) use this to avoid rejecting themselves.
func (c *Client) stopInternal(name string) error {
	_, err := c.run("stop", "--name="+name)
	return err
}

func (c *Client) Restart(name string) error {
	unlock, err := c.tryLockContainer(name, "restart")
	if err != nil {
		return err
	}
	defer unlock()
	return c.restartInternal(name)
}

func (c *Client) restartInternal(name string) error {
	_, err := c.run("restart", "--name="+name)
	return err
}

func (c *Client) Delete(name string) error {
	if !safeContainerNameRegex.MatchString(name) {
		return fmt.Errorf("invalid container name: %s", name)
	}
	unlock, err := c.tryLockContainer(name, "delete")
	if err != nil {
		return err
	}
	defer unlock()
	_ = c.stopInternal(name)

	var lastErr error
	deleted := false
	for _, cdir := range config.GetContainersDirs() {
		target := filepath.Join(cdir, name)
		if info, err := os.Stat(target); err == nil && info.IsDir() {
			if err := os.RemoveAll(target); err != nil {
				lastErr = err
			} else {
				deleted = true
			}
		}
	}

	for _, pdir := range pidsDirs {
		_ = os.Remove(filepath.Join(pdir, name+".pid"))
	}

	if !deleted && lastErr != nil {
		return lastErr
	}
	return nil
}

func (c *Client) Check() (string, error) {
	return c.run("check")
}

func (c *Client) CheckFormat() (map[string]interface{}, error) {
	out, err := c.run("check", "--json")
	if err != nil && len(strings.TrimSpace(out)) == 0 {
		var fbErr error
		out, fbErr = c.run("check", "--format")
		if fbErr != nil && len(strings.TrimSpace(out)) == 0 {
			return nil, err
		}
	}
	var res map[string]interface{}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &res); err != nil {
		return nil, err
	}
	return res, nil
}
func (c *Client) Scan() (string, error) {
	return c.run("scan")
}

func (c *Client) Exec(container, command, user string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	return c.ExecContext(ctx, container, command, user)
}

// ExecContext runs a command inside a container with a caller-controlled
// deadline. Commands are executed through the container shell; callers that
// accept user input must validate it and must not interpolate it into command.
func (c *Client) ExecContext(ctx context.Context, container, command, user string) (string, error) {
	return c.execContext(ctx, container, command, user, 0)
}

// ExecContextBounded runs a command while retaining at most maxOutput bytes of
// combined stdout+stderr output. Marketplace setup uses this to keep
// package-manager output from growing the daemon's memory use without changing
// the general exec endpoint.
func (c *Client) ExecContextBounded(ctx context.Context, container, command, user string, maxOutput int) (string, error) {
	if maxOutput <= 0 {
		return "", fmt.Errorf("maximum command output must be positive")
	}
	return c.execContext(ctx, container, command, user, maxOutput)
}

func (c *Client) execContext(ctx context.Context, container, command, user string, maxOutput int) (string, error) {
	// In Droidspaces CLI, sub-command 'run' runs under strict getopt parsing.
	// Any CLI flags intended for droidspaces (such as -u/--user) must be placed
	// BEFORE the 'run' command word; anything after 'run' is passed as the container command.
	args := []string{"--name=" + container}
	if user != "" && user != "root" {
		args = append(args, "-u", user)
	}
	args = append(args, "run", "sh", "-c", command)

	cmd := exec.CommandContext(ctx, c.binPath, args...)
	var stdoutBuf, stderrBuf bytes.Buffer
	var boundedStdout, boundedStderr *tailBuffer
	stdout, stderr := io.Writer(&stdoutBuf), io.Writer(&stderrBuf)
	if maxOutput > 0 {
		boundedStdout = &tailBuffer{max: maxOutput}
		boundedStderr = &tailBuffer{max: maxOutput}
		stdout, stderr = boundedStdout, boundedStderr
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	err := cmd.Run()
	var output string
	if maxOutput > 0 {
		output = boundedStdout.String()
		stderrOutput := boundedStderr.String()
		if stderrOutput != "" {
			if output != "" && len(output)+1+len(stderrOutput) <= maxOutput {
				output += "\n" + stderrOutput
			} else if output == "" && len(stderrOutput) > maxOutput {
				output = stderrOutput[len(stderrOutput)-maxOutput:]
			} else {
				output = stderrOutput
			}
		}
		if len(output) > maxOutput {
			output = output[len(output)-maxOutput:]
		}
	} else {
		output = stdoutBuf.String()
		if stderrBuf.Len() > 0 {
			if output != "" {
				output += "\n"
			}
			output += stderrBuf.String()
		}
	}

	if err != nil {
		return output, fmt.Errorf("%w: %s", err, output)
	}
	return output, nil
}

type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(p) >= b.max {
		b.buf = append(b.buf[:0], p[len(p)-b.max:]...)
		return len(p), nil
	}
	remaining := b.max - len(p)
	if len(b.buf) > remaining {
		b.buf = append(b.buf[:0], b.buf[len(b.buf)-remaining:]...)
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

func (c *Client) findHostShell() string {
	shells := []string{"/system/bin/sh", "/bin/sh", "/bin/bash", "sh"}
	for _, s := range shells {
		if strings.HasPrefix(s, "/") {
			if _, err := os.Stat(s); err == nil {
				return s
			}
		} else {
			if p, err := exec.LookPath(s); err == nil {
				return p
			}
		}
	}
	return "/bin/sh"
}

func (c *Client) ExecHost(command string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	sh := c.findHostShell()
	cmd := exec.CommandContext(ctx, sh, "-c", command)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	output := stdout.String()
	if stderr.Len() > 0 {
		if output != "" {
			output += "\n"
		}
		output += stderr.String()
	}

	if err != nil {
		return output, fmt.Errorf("%w: %s", err, output)
	}
	return output, nil
}

func (c *Client) Export(name, outputPath string) error {
	if !safeContainerNameRegex.MatchString(name) {
		return fmt.Errorf("invalid container name: %s", name)
	}
	if !filepath.IsAbs(outputPath) || strings.ContainsRune(outputPath, '\x00') {
		return fmt.Errorf("invalid export output path")
	}
	scriptCandidates := []string{
		"/data/local/Droidspaces/bin/export_container.sh",
		"/data/adb/modules/droidspaces/bin/export_container.sh",
		"deploy/magisk/export_container.sh",
	}

	var scriptPath string
	for _, sc := range scriptCandidates {
		if _, err := os.Stat(sc); err == nil {
			scriptPath = sc
			break
		}
	}

	if scriptPath != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "sh", scriptPath, name, outputPath)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("export script error (%v): %s", err, stderr.String())
		}
		return nil
	}

	cfg, err := config.ReadContainerConfig(name)
	if err != nil {
		return fmt.Errorf("failed to read container config: %w", err)
	}
	rootfs := cfg["rootfs_path"]
	if rootfs == "" {
		return fmt.Errorf("rootfs_path not found for %s", name)
	}

	if err := os.MkdirAll(filepath.Dir(outputPath), 0755); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tar", "-czf", outputPath, "-C", rootfs, ".")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("tar fallback export failed: %w - %s", err, stderr.String())
	}
	return nil
}

func (c *Client) ListBackups(name string) ([]model.ContainerBackupInfo, error) {
	bDir := GetBackupsDir()
	_ = os.MkdirAll(bDir, 0755)

	entries, err := os.ReadDir(bDir)
	if err != nil {
		return []model.ContainerBackupInfo{}, nil
	}

	prefix := name + "_"
	list := make([]model.ContainerBackupInfo, 0)

	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		fname := ent.Name()
		if (strings.HasPrefix(fname, prefix) || fname == name+".tar.gz") && (strings.HasSuffix(fname, ".tar.gz") || strings.HasSuffix(fname, ".tar")) {
			info, err := ent.Info()
			if err != nil {
				continue
			}
			list = append(list, model.ContainerBackupInfo{
				Filename:  fname,
				Path:      filepath.Join(bDir, fname),
				Size:      FormatBytes(info.Size()),
				SizeBytes: info.Size(),
				ModTime:   info.ModTime().Format("2006-01-02 15:04:05"),
			})
		}
	}
	return list, nil
}

func (c *Client) DeleteBackup(filename string) error {
	cleanName := filepath.Base(filename)
	if cleanName == "." || cleanName == ".." || cleanName == "/" || cleanName == "" {
		return fmt.Errorf("invalid backup filename")
	}
	bDir := filepath.Clean(GetBackupsDir())
	target := filepath.Join(bDir, cleanName)
	if !strings.HasPrefix(target, bDir+string(filepath.Separator)) {
		return fmt.Errorf("invalid backup filename")
	}
	if _, err := os.Stat(target); err != nil {
		if os.IsNotExist(err) {
			return os.ErrNotExist
		}
		return err
	}
	return os.Remove(target)
}

func (c *Client) ListAllBackups() ([]model.ContainerBackupInfo, error) {
	bDir := GetBackupsDir()
	_ = os.MkdirAll(bDir, 0755)

	entries, err := os.ReadDir(bDir)
	if err != nil {
		return []model.ContainerBackupInfo{}, nil
	}

	list := make([]model.ContainerBackupInfo, 0)
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		fname := ent.Name()
		if strings.HasSuffix(fname, ".tar.gz") || strings.HasSuffix(fname, ".tar") {
			info, err := ent.Info()
			if err != nil {
				continue
			}
			list = append(list, model.ContainerBackupInfo{
				Filename:  fname,
				Path:      filepath.Join(bDir, fname),
				Size:      FormatBytes(info.Size()),
				SizeBytes: info.Size(),
				ModTime:   info.ModTime().Format("2006-01-02 15:04:05"),
			})
		}
	}
	return list, nil
}

package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/latifangren/droidspaces-webui/internal/model"
)

func TestValidateCpusetCPUs(t *testing.T) {
	for _, ok := range []string{"", "0", "0-3", "0-3,6", "1,3,5-7"} {
		if err := ValidateCpusetCPUs(ok); err != nil {
			t.Errorf("ValidateCpusetCPUs(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"a", "3-1", "0-", "-3", "0,,1", "0-3;6", "0 - 3"} {
		if err := ValidateCpusetCPUs(bad); err == nil {
			t.Errorf("ValidateCpusetCPUs(%q) = nil, want error", bad)
		}
	}
}

func TestValidatePortForwards(t *testing.T) {
	ok := []string{"8080:80", "8080:80/tcp", "53:53/udp", "2222:22/tcp6",
		"5353:53/udp6", "8000-8002:80-82/tcp", "22"}
	if err := ValidatePortForwards(ok); err != nil {
		t.Errorf("ValidatePortForwards(%v) = %v, want nil", ok, err)
	}
	for _, bad := range []string{"0:80", "99999:80", "8080:80/sctp",
		"8000-8002:80-81", "abc", "8080:", ":80", "80-70:80"} {
		if err := ValidatePortForwards([]string{bad}); err == nil {
			t.Errorf("ValidatePortForwards([%q]) = nil, want error", bad)
		}
	}
}

func TestStopAll(t *testing.T) {
	c := &Client{binPath: mockDroidspacesBin}
	if err := c.StopAll(); err != nil {
		t.Errorf("StopAll against mock binary = %v, want nil", err)
	}
}

// installFakeJail points the jailed extractor at test doubles with the
// same interface as the bundled scripts, so restore logic can be tested
// on a host without the Android bundle. Containment itself is covered by
// the attack test in internal/rootfsarchive.
func installFakeJail(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	jail := "#!/bin/sh\ndest=$1\nshift\ncd \"$dest\" && exec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "rootfs_jail.sh"), []byte(jail), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "validate_rootfs.sh"), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	bb := filepath.Join(dir, "busybox")
	if err := os.WriteFile(bb, []byte("#!/bin/sh\nexec \"$@\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DSWEB_SCRIPT_DIR", dir)
	t.Setenv("DSWEB_BUSYBOX", bb)
}

func TestValidateRootfsPath(t *testing.T) {
	for _, bad := range []string{"", "/", "/data/rootfs; rm -rf /", "/data/$(id)", "/data/rootfs\n/etc", "rootfs`id`"} {
		if _, err := validateRootfsPath(bad); err == nil {
			t.Errorf("validateRootfsPath(%q) accepted", bad)
		}
	}
	got, err := validateRootfsPath("/data/local/Droidspaces/Containers/box/rootfs")
	if err != nil || got != "/data/local/Droidspaces/Containers/box/rootfs" {
		t.Errorf("validateRootfsPath(valid) = %q, %v", got, err)
	}
	if _, err := shiftRootfs("/data/rootfs;id", true); err == nil {
		t.Error("shiftRootfs accepted a metacharacter path")
	}
}

func TestNormalizeValidators(t *testing.T) {
	if got, err := NormalizeCpusetCPUs(" 0-3,6 "); err != nil || got != "0-3,6" {
		t.Errorf("NormalizeCpusetCPUs trim = %q, %v", got, err)
	}
	for _, bad := range []string{"1024", "0-1024", "99999999999999999999"} {
		if _, err := NormalizeCpusetCPUs(bad); err == nil {
			t.Errorf("NormalizeCpusetCPUs(%q) accepted", bad)
		}
	}
	ports, err := NormalizePortForwards([]string{" 8080:80/tcp6 ", "", "53:53/udp"})
	if err != nil || len(ports) != 2 || ports[0] != "8080:80/tcp6" {
		t.Errorf("NormalizePortForwards = %v, %v", ports, err)
	}
	if _, err := NormalizePortForwards([]string{"99999999999999999999:80"}); err == nil {
		t.Error("NormalizePortForwards accepted overflow port")
	}
	binds, err := NormalizeBinds([]string{" /sdcard:/download:ro:owner ", "/data:/data:owner=1000", "/a:/b:rw"})
	if err != nil || len(binds) != 3 {
		t.Errorf("NormalizeBinds = %v, %v", binds, err)
	}
	for _, bad := range []string{"/a:/b:ownr", "/a:/b:ro:rw", "/a:/b:owner=99999", "/a:/b:owner=-1", "/onlyone", ":/b", "/a:/b:owner:owner=1"} {
		if _, err := NormalizeBinds([]string{bad}); err == nil {
			t.Errorf("NormalizeBinds(%q) accepted", bad)
		}
	}
}

func TestLifecycleLockRejectsSecondOperation(t *testing.T) {
	c := newTestClient()
	unlock, err := c.tryLockContainer("box-a", "convert")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Stop("box-a"); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("Stop during convert = %v, want busy error", err)
	}
	if err := c.Start(model.StartRequest{Name: "box-a"}); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("Start during convert = %v, want busy error", err)
	}
	unlock()
	if err := c.Stop("box-a"); err != nil {
		t.Errorf("Stop after unlock = %v", err)
	}
}

func TestStartRejectsReservedNames(t *testing.T) {
	c := newTestClient()
	for _, name := range []string{"stop-all", "restore", "bad name", ""} {
		if err := c.Start(model.StartRequest{Name: name}); err == nil {
			t.Errorf("Start(%q) accepted", name)
		}
	}
}

func writeContainerConfig(t *testing.T, containersDir, name, body string) string {
	t.Helper()
	dir := filepath.Join(containersDir, name)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "container.config"), []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestConvertSameSideNoOpAndMarker(t *testing.T) {
	containersDir := t.TempDir()
	t.Setenv("DROIDSPACES_CONTAINERS_DIR", containersDir)
	rootfs := filepath.Join(t.TempDir(), "rootfs")
	if err := os.MkdirAll(rootfs, 0755); err != nil {
		t.Fatal(err)
	}
	dir := writeContainerConfig(t, containersDir, "box-u",
		"name=box-u\nrootfs_path="+rootfs+"\nunprivileged=1\n")
	c := newTestClient()
	log, err := c.ConvertContainer("box-u", true)
	if err != nil || !strings.Contains(log, "already unprivileged") {
		t.Fatalf("same-side convert = %q, %v; want no-op", log, err)
	}
	// Marker present: half-finished conversion must not no-op. Point the
	// script search at an empty dir so preflight fails deterministically.
	if err := os.WriteFile(filepath.Join(dir, ".ds-convert"), []byte("up\n"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DSWEB_SCRIPT_DIR", t.TempDir())
	if _, err := c.ConvertContainer("box-u", true); err == nil ||
		!strings.Contains(err.Error(), "convert_rootfs.sh") {
		t.Fatalf("marker convert = %v, want preflight script error", err)
	}
	details, err := c.GetContainerConfigDetails("box-u")
	if err != nil || !details.ConvertPending {
		t.Fatalf("ConvertPending = %+v, %v; want true", details, err)
	}
}

func TestUpdateConfigPreservesAndCoerces(t *testing.T) {
	containersDir := t.TempDir()
	t.Setenv("DROIDSPACES_CONTAINERS_DIR", containersDir)
	writeContainerConfig(t, containersDir, "box-p",
		"name=box-p\nrootfs_path=/tmp/box-p\nprivileged=nomask,nocaps\npids_limit=200\n")
	writeContainerConfig(t, containersDir, "box-u",
		"name=box-u\nrootfs_path=/tmp/box-u\nunprivileged=1\nprivileged=nomask\npids_limit=200\n")
	c := newTestClient()

	if err := c.UpdateContainerConfig("box-p", model.UpdateConfigRequest{Hostname: "h"}); err != nil {
		t.Fatal(err)
	}
	details, err := c.GetContainerConfigDetails("box-p")
	if err != nil || details.Privileged != "nomask,nocaps" || details.PIDsLimit != "200" {
		t.Fatalf("privileged/pids not preserved: %+v, %v", details, err)
	}

	if err := c.UpdateContainerConfig("box-u", model.UpdateConfigRequest{
		Net: "host", HWAccess: true, AndroidStorage: true, ForceCgroupV1: true,
		Binds: []string{"/a:/b:ownr"},
	}); err == nil {
		t.Fatal("update with bad bind option accepted")
	}
	if err := c.UpdateContainerConfig("box-u", model.UpdateConfigRequest{
		Net: "host", HWAccess: true, AndroidStorage: true, ForceCgroupV1: true,
	}); err != nil {
		t.Fatal(err)
	}
	details, err = c.GetContainerConfigDetails("box-u")
	if err != nil {
		t.Fatal(err)
	}
	if details.Net != "nat" || details.HWAccess || details.AndroidStorage ||
		details.ForceCgroupV1 || details.Privileged != "" || details.PIDsLimit != "200" {
		t.Fatalf("unprivileged coercion wrong: %+v", details)
	}
}

func TestRootfsReferencedByOtherAndUnreadableConfig(t *testing.T) {
	containersDir := t.TempDir()
	t.Setenv("DROIDSPACES_CONTAINERS_DIR", containersDir)
	rootfs := filepath.Join(t.TempDir(), "rootfs")
	writeContainerConfig(t, containersDir, "box-a", "name=box-a\nrootfs_path="+rootfs+"\n")
	other, err := rootfsReferencedByOther("box-b", rootfs)
	if err != nil || other != "box-a" {
		t.Fatalf("rootfsReferencedByOther = %q, %v; want box-a", other, err)
	}
	if other, err := rootfsReferencedByOther("box-a", rootfs); err != nil || other != "" {
		t.Fatalf("own rootfs = %q, %v; want none", other, err)
	}

	// container.config as a directory: exists but unreadable as a file.
	badDir := filepath.Join(containersDir, "box-bad", "container.config")
	if err := os.MkdirAll(badDir, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := readExistingConfig("box-bad"); err == nil {
		t.Fatal("readExistingConfig accepted unreadable config")
	}
	if cfg, err := readExistingConfig("box-none"); err != nil || cfg != nil {
		t.Fatalf("readExistingConfig(missing) = %v, %v; want nil, nil", cfg, err)
	}
}

func TestPreflightUnprivilegedParentSearchable(t *testing.T) {
	containersDir := t.TempDir()
	t.Setenv("DROIDSPACES_CONTAINERS_DIR", containersDir)
	scriptDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(scriptDir, "convert_rootfs.sh"),
		[]byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DSWEB_SCRIPT_DIR", scriptDir)
	parent := filepath.Join(t.TempDir(), "private")
	rootfs := filepath.Join(parent, "rootfs")
	if err := os.MkdirAll(rootfs, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := preflightUnprivilegedRootfs("box-new", rootfs); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(parent)
	if err != nil || st.Mode().Perm()&0001 == 0 {
		t.Fatalf("parent mode = %v, %v; want o+x", st.Mode(), err)
	}
}

func TestIsRunningESurfacesError(t *testing.T) {
	c := &Client{binPath: filepath.Join(t.TempDir(), "no-such-binary")}
	if _, err := c.IsRunningE("box-a"); err == nil {
		t.Fatal("IsRunningE with missing binary returned nil error")
	}
}

func TestStartUnprivilegedRollsBackShiftOnFailure(t *testing.T) {
	containersDir := t.TempDir()
	t.Setenv("DROIDSPACES_CONTAINERS_DIR", containersDir)
	scriptDir := t.TempDir()
	logPath := filepath.Join(scriptDir, "calls.log")
	script := "#!/bin/sh\necho \"$1\" >> " + logPath + "\nexit 0\n"
	if err := os.WriteFile(filepath.Join(scriptDir, "convert_rootfs.sh"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DSWEB_SCRIPT_DIR", scriptDir)
	rootfs := filepath.Join(t.TempDir(), "rootfs")
	if err := os.MkdirAll(rootfs, 0755); err != nil {
		t.Fatal(err)
	}
	c := newTestClient()
	// Mock binary fails any command mentioning fail-box.
	err := c.Start(model.StartRequest{Name: "fail-box", RootFS: rootfs, Unprivileged: true})
	if err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("Start = %v, want rolled-back error", err)
	}
	calls, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(string(calls)); len(got) != 3 || got[0] != "check" || got[1] != "up" || got[2] != "down" {
		t.Fatalf("convert script calls = %v, want [check up down]", got)
	}
}

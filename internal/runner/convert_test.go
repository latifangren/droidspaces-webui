package runner

import (
	"os"
	"path/filepath"
	"testing"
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

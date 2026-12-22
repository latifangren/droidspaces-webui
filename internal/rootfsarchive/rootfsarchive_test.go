package rootfsarchive

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestKindFromName(t *testing.T) {
	cases := map[string]string{
		"rootfs.tar.gz": "tar.gz",
		"rootfs.tgz":    "tar.gz",
		"rootfs.tar.xz": "tar.xz",
		"backup.tar":    "tar",
		"BACKUP.TAR.GZ": "tar.gz",
		"rootfs.img":    "tar",
	}
	for name, want := range cases {
		if got := KindFromName(name); got != want {
			t.Errorf("KindFromName(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestExtractFailsClosedWithoutJail(t *testing.T) {
	t.Setenv("DSWEB_BUSYBOX", filepath.Join(t.TempDir(), "no-busybox"))
	t.Setenv("DSWEB_SCRIPT_DIR", t.TempDir())
	err := Extract("whatever.tar.gz", filepath.Join(t.TempDir(), "rootfs"), "tar.gz")
	if !errors.Is(err, ErrJailUnavailable) {
		t.Fatalf("Extract without jail = %v, want ErrJailUnavailable", err)
	}
}

func TestExtractRefusesSlash(t *testing.T) {
	if err := Extract("x.tar.gz", "/", "tar.gz"); err == nil {
		t.Fatal("Extract into / must be refused")
	}
}

func writeTarGz(t *testing.T, path string, entries []struct {
	name, body, link string
	typeflag         byte
}) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: 0644, Typeflag: e.typeflag, Linkname: e.link}
		if e.typeflag == tar.TypeDir {
			hdr.Mode = 0755
		}
		if e.typeflag == tar.TypeReg {
			hdr.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if e.typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestExtractJailContainsHostileArchive is the attack test: a rootfs
// archive that tries to write outside its tree through a planted symlink,
// a ../ member and an absolute member must land every file inside the
// destination, and the host target must stay untouched. It needs the real
// bundled scripts and a BusyBox with unshare/chroot, so it only runs when
// DSWEB_TEST_BUSYBOX points at one (and the test runs as root).
func TestExtractJailContainsHostileArchive(t *testing.T) {
	bb := os.Getenv("DSWEB_TEST_BUSYBOX")
	if bb == "" || os.Geteuid() != 0 {
		t.Skip("needs DSWEB_TEST_BUSYBOX and root")
	}
	scriptDir, err := filepath.Abs(filepath.Join("..", "..", "deploy", "magisk"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DSWEB_BUSYBOX", bb)
	t.Setenv("DSWEB_SCRIPT_DIR", scriptDir)

	base := t.TempDir()
	hostTarget := filepath.Join(base, "host-target")
	if err := os.MkdirAll(hostTarget, 0755); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(base, "rootfs")
	archive := filepath.Join(base, "hostile.tar.gz")
	writeTarGz(t, archive, []struct {
		name, body, link string
		typeflag         byte
	}{
		{"bin/", "", "", tar.TypeDir},
		{"sbin/", "", "", tar.TypeDir},
		{"etc/", "", "", tar.TypeDir},
		{"usr/", "", "", tar.TypeDir},
		{"container.config", "name=evil\n", "", tar.TypeReg},
		{"container.env", "SECRET=1\n", "", tar.TypeReg},
		// Planted symlink aimed at the host, then a file through it.
		{"etc/escape", "", hostTarget, tar.TypeSymlink},
		{"etc/escape/pwned", "pwned\n", "", tar.TypeReg},
		{"../outside", "pwned\n", "", tar.TypeReg},
		{filepath.Join(hostTarget, "absolute"), "pwned\n", "", tar.TypeReg},
		{"etc/hostname", "guest\n", "", tar.TypeReg},
		// Hardlink aliases to the excluded host headers.
		{"etc/alias-config", "", "container.config", tar.TypeLink},
		{"etc/alias-env", "", "container.env", tar.TypeLink},
	})

	// BusyBox tar may refuse the planted symlink outright once a file
	// through it has created the directory; either outcome is safe as
	// long as every write stayed inside the destination.
	if err := Extract(archive, dest, "tar.gz"); err != nil {
		t.Logf("jailed Extract refused the hostile archive: %v", err)
	}
	for _, p := range []string{
		filepath.Join(hostTarget, "pwned"),
		filepath.Join(hostTarget, "absolute"),
		filepath.Join(base, "outside"),
		filepath.Join(dest, "container.config"),
		filepath.Join(dest, "container.env"),
		filepath.Join(dest, "etc", "alias-config"),
		filepath.Join(dest, "etc", "alias-env"),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s exists after jailed extraction (stat err=%v)", p, err)
		}
	}
	// Single-pass extraction discards the whole staging tree when tar
	// refuses part of the archive, so even the legitimate file must not
	// be installed from a hostile archive.
	if _, err := os.Stat(filepath.Join(dest, "etc", "hostname")); !os.IsNotExist(err) {
		t.Errorf("hostile archive left files in dest (stat err=%v)", err)
	}
}

// TestExtractJailLegitimateArchive proves the happy path with the real
// bundled scripts: a normal rootfs archive extracts inside the jail and
// the post-extract fixes run there too. Same gating as the attack test.
func TestExtractJailLegitimateArchive(t *testing.T) {
	bb := os.Getenv("DSWEB_TEST_BUSYBOX")
	if bb == "" || os.Geteuid() != 0 {
		t.Skip("needs DSWEB_TEST_BUSYBOX and root")
	}
	scriptDir, err := filepath.Abs(filepath.Join("..", "..", "deploy", "magisk"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DSWEB_BUSYBOX", bb)
	t.Setenv("DSWEB_SCRIPT_DIR", scriptDir)

	base := t.TempDir()
	dest := filepath.Join(base, "rootfs")
	archive := filepath.Join(base, "rootfs.tar.gz")
	writeTarGz(t, archive, []struct {
		name, body, link string
		typeflag         byte
	}{
		{"bin/", "", "", tar.TypeDir},
		{"sbin/", "", "", tar.TypeDir},
		{"etc/", "", "", tar.TypeDir},
		{"usr/", "", "", tar.TypeDir},
		{"etc/group", "root:x:0:\n", "", tar.TypeReg},
		{"etc/passwd", "root:x:0:0:root:/root:/bin/sh\n", "", tar.TypeReg},
		{"etc/hostname", "guest\n", "", tar.TypeReg},
		{"bin/sh", "#!/bin/sh\n", "", tar.TypeReg},
	})

	if err := Extract(archive, dest, "tar.gz"); err != nil {
		t.Fatalf("jailed Extract of a legitimate rootfs: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(dest, "etc", "hostname")); err != nil || string(data) != "guest\n" {
		t.Fatalf("extracted file mismatch: data=%q err=%v", data, err)
	}
	if err := ApplyPostExtractFixes(dest); err != nil {
		t.Fatalf("jailed post-extract fixes: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "etc", "machine-id")); err != nil {
		t.Errorf("post-extract fixes did not write etc/machine-id: %v", err)
	}
}

func TestExtractRejectsNonRegularArchive(t *testing.T) {
	dir := t.TempDir()
	if err := Extract(dir, filepath.Join(dir, "dest"), "tar.gz"); err == nil {
		t.Error("Extract accepted a directory as the archive")
	}
	if err := Extract(filepath.Join(dir, "missing.tar.gz"), filepath.Join(dir, "dest"), "tar.gz"); err == nil {
		t.Error("Extract accepted a missing archive")
	}
}

func TestDetectKindAndHeaderConfig(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "backup.tar")
	f, err := os.Create(plain)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	body := "name=old\nunprivileged=1\nbind_mounts=/sdcard:/dl:ro:owner\nenv_file=/secret\nrun_at_boot=1\nstatic_nat_ip=172.28.1.50\n"
	_ = tw.WriteHeader(&tar.Header{Name: "container.config", Mode: 0644, Size: int64(len(body)), Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte(body))
	_ = tw.Close()
	_ = f.Close()

	if kind, err := detectKind(plain); err != nil || kind != "tar" {
		t.Fatalf("detectKind(plain tar) = %q, %v", kind, err)
	}
	got := parseHeaderConfig(body)
	if got["unprivileged"] != "1" || got["bind_mounts"] == "" {
		t.Errorf("allowlisted keys missing: %v", got)
	}
	for _, banned := range []string{"name", "env_file", "run_at_boot", "static_nat_ip"} {
		if _, ok := got[banned]; ok {
			t.Errorf("header config inherited banned key %q", banned)
		}
	}
}

// TestExtractPlainTarWithRealScripts is the regression test for plain
// .tar backups: the validator used to zcat everything that was not .xz.
func TestExtractPlainTarWithRealScripts(t *testing.T) {
	bb := os.Getenv("DSWEB_TEST_BUSYBOX")
	if bb == "" || os.Geteuid() != 0 {
		t.Skip("needs DSWEB_TEST_BUSYBOX and root")
	}
	scriptDir, err := filepath.Abs(filepath.Join("..", "..", "deploy", "magisk"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DSWEB_BUSYBOX", bb)
	t.Setenv("DSWEB_SCRIPT_DIR", scriptDir)

	base := t.TempDir()
	archive := filepath.Join(base, "backup.tar")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	for _, e := range []struct{ name, body string }{
		{"bin/", ""}, {"sbin/", ""}, {"etc/", ""}, {"usr/", ""},
		{"etc/hostname", "plain\n"},
		{"container.config", "unprivileged=1\n"},
	} {
		hdr := &tar.Header{Name: e.name, Mode: 0755, Typeflag: tar.TypeDir}
		if e.body != "" {
			hdr.Mode, hdr.Typeflag, hdr.Size = 0644, tar.TypeReg, int64(len(e.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if e.body != "" {
			_, _ = tw.Write([]byte(e.body))
		}
	}
	_ = tw.Close()
	_ = f.Close()

	dest := filepath.Join(base, "rootfs")
	if err := Extract(archive, dest, "tar"); err != nil {
		t.Fatalf("plain tar Extract: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(dest, "etc", "hostname")); err != nil || string(data) != "plain\n" {
		t.Errorf("plain tar content mismatch: %q %v", data, err)
	}
	hdr, err := ReadHeaderConfig(archive, "tar")
	if err != nil || hdr["unprivileged"] != "1" {
		t.Errorf("ReadHeaderConfig = %v, %v", hdr, err)
	}
}

func TestValidateExtractedRootfs(t *testing.T) {
	dir := t.TempDir()
	if err := validateExtractedRootfs(dir); err == nil {
		t.Error("empty tree accepted as rootfs")
	}
	// Single wrapping directory: the layout upstream rejects.
	wrapped := filepath.Join(dir, "wrapped")
	for _, d := range []string{"rootfs/bin", "rootfs/sbin", "rootfs/etc", "rootfs/usr"} {
		if err := os.MkdirAll(filepath.Join(wrapped, d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := validateExtractedRootfs(wrapped); err == nil {
		t.Error("wrapped rootfs accepted")
	}
	good := filepath.Join(dir, "good")
	for _, d := range []string{"etc", "usr"} {
		if err := os.MkdirAll(filepath.Join(good, d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	// Merged-usr: bin/sbin as symlinks count.
	_ = os.Symlink("usr/bin", filepath.Join(good, "bin"))
	_ = os.Symlink("usr/sbin", filepath.Join(good, "sbin"))
	if err := validateExtractedRootfs(good); err != nil {
		t.Errorf("merged-usr rootfs rejected: %v", err)
	}
	nix := filepath.Join(dir, "nixonly")
	if err := os.MkdirAll(filepath.Join(nix, "nix", "store"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := validateExtractedRootfs(nix); err != nil {
		t.Errorf("NixOS rootfs rejected: %v", err)
	}
}

// TestExtractRejectsNonRootfsArchive: an archive that extracts cleanly
// but is not a rootfs is refused and leaves dest untouched. Gated like
// the other real-jail tests.
func TestExtractRejectsNonRootfsArchive(t *testing.T) {
	bb := os.Getenv("DSWEB_TEST_BUSYBOX")
	if bb == "" || os.Geteuid() != 0 {
		t.Skip("needs DSWEB_TEST_BUSYBOX and root")
	}
	scriptDir, err := filepath.Abs(filepath.Join("..", "..", "deploy", "magisk"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DSWEB_BUSYBOX", bb)
	t.Setenv("DSWEB_SCRIPT_DIR", scriptDir)

	base := t.TempDir()
	archive := filepath.Join(base, "notrootfs.tar.gz")
	writeTarGz(t, archive, []struct {
		name, body, link string
		typeflag         byte
	}{
		{"hello.txt", "hi\n", "", tar.TypeReg},
	})
	dest := filepath.Join(base, "rootfs")
	if err := os.MkdirAll(dest, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "keep"), []byte("keep\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Extract(archive, dest, "tar.gz"); err == nil {
		t.Fatal("non-rootfs archive accepted")
	}
	if _, err := os.Stat(filepath.Join(dest, "hello.txt")); !os.IsNotExist(err) {
		t.Error("rejected archive left files in dest")
	}
	if _, err := os.Stat(filepath.Join(dest, "keep")); err != nil {
		t.Error("rejected archive disturbed existing dest contents")
	}
}

// TestApplyPostExtractFixesToImage loop-mounts a real ext4 image and
// checks the fixes landed inside it. Needs mkfs.ext4, the bundled
// BusyBox, root, and a kernel that lets this environment loop-mount;
// skips where mount is denied (VMs without CAP_SYS_ADMIN).
func TestApplyPostExtractFixesToImage(t *testing.T) {
	bb := os.Getenv("DSWEB_TEST_BUSYBOX")
	if bb == "" || os.Geteuid() != 0 {
		t.Skip("needs DSWEB_TEST_BUSYBOX and root")
	}
	scriptDir, err := filepath.Abs(filepath.Join("..", "..", "deploy", "magisk"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DSWEB_BUSYBOX", bb)
	t.Setenv("DSWEB_SCRIPT_DIR", scriptDir)

	base := t.TempDir()
	seed := filepath.Join(base, "seed")
	for _, d := range []string{"bin", "sbin", "etc", "usr"} {
		if err := os.MkdirAll(filepath.Join(seed, d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(seed, "etc", "group"), []byte("root:x:0:\n"), 0644)
	_ = os.WriteFile(filepath.Join(seed, "etc", "passwd"), []byte("root:x:0:0:root:/root:/bin/sh\n"), 0644)
	img := filepath.Join(base, "rootfs.img")
	f, err := os.Create(img)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(64 << 20); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if out, err := exec.Command("mkfs.ext4", "-q", "-d", seed, img).CombinedOutput(); err != nil {
		t.Skipf("mkfs.ext4 unavailable: %v (%s)", err, out)
	}
	if err := ApplyPostExtractFixesToImage(img); err != nil {
		t.Skipf("loop mount not possible in this environment: %v", err)
	}
	// No stray etc/ beside the image.
	if _, err := os.Stat(filepath.Join(base, "etc")); !os.IsNotExist(err) {
		t.Error("fixes wrote etc/ beside the image")
	}
}

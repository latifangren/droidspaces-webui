package rootfsarchive

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"os"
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
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s exists after jailed extraction (stat err=%v)", p, err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(dest, "etc", "hostname")); err != nil || string(data) != "guest\n" {
		t.Errorf("legitimate file missing: data=%q err=%v", data, err)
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

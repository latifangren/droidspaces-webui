package runner

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/latifangren/droidspaces-webui/internal/model"
)

func writeBackupTarGz(t *testing.T, path, header string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	entries := []struct{ name, body string }{
		{"container.config", header},
		{"container.env", "SECRET=1\n"},
		{"bin/", ""}, {"sbin/", ""}, {"etc/", ""}, {"usr/", ""},
		{"etc/hostname", "restored\n"},
	}
	for _, e := range entries {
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
	_ = gz.Close()
	_ = f.Close()
}

func restoreTestSetup(t *testing.T) (*Client, string, string) {
	t.Helper()
	installFakeJail(t)
	tmp := t.TempDir()
	containers := filepath.Join(tmp, "Containers")
	backups := filepath.Join(tmp, "Backups")
	_ = os.MkdirAll(containers, 0755)
	_ = os.MkdirAll(backups, 0755)
	t.Setenv("DROIDSPACES_CONTAINERS_DIR", containers)
	t.Setenv("DROIDSPACES_BACKUPS_DIR", backups)
	orig := backupsDir
	backupsDir = backups
	t.Cleanup(func() { backupsDir = orig })
	return &Client{}, containers, backups
}

func TestRestoreNewInheritsUnprivilegedHeader(t *testing.T) {
	c, containers, backups := restoreTestSetup(t)
	writeBackupTarGz(t, filepath.Join(backups, "box.tar.gz"),
		"name=old\nunprivileged=1\nenable_hw_access=1\nnet_mode=host\nenv_file=/secret\nrun_at_boot=1\n")
	if err := c.Restore(model.RestoreRequest{TargetName: "box", Filename: "box.tar.gz"}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	cfg, err := os.ReadFile(filepath.Join(containers, "box", "container.config"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(cfg)
	for _, want := range []string{"unprivileged=1", "enable_hw_access=0", "net_mode=nat", "run_at_boot=0"} {
		if !strings.Contains(text, want) {
			t.Errorf("restored config missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "env_file") || strings.Contains(text, "SECRET") {
		t.Errorf("restored config inherited secrets:\n%s", text)
	}
}

func TestRestoreOverwriteImgRejectedAndNoResurrect(t *testing.T) {
	c, containers, backups := restoreTestSetup(t)
	writeBackupTarGz(t, filepath.Join(backups, "box.tar.gz"), "name=old\n")

	// Sparse-image container: overwrite must refuse, not fake success.
	imgDir := filepath.Join(containers, "imgbox")
	_ = os.MkdirAll(imgDir, 0755)
	_ = os.WriteFile(filepath.Join(imgDir, "container.config"),
		[]byte("name=imgbox\nrootfs_path="+filepath.Join(imgDir, "rootfs.img")+"\n"), 0644)
	if err := c.Restore(model.RestoreRequest{TargetName: "imgbox", Filename: "box.tar.gz", Overwrite: true}); err == nil {
		t.Error("overwrite into .img container was not rejected")
	}

	// Directory container: a file absent from the backup must not survive.
	dirBox := filepath.Join(containers, "dirbox")
	rootfs := filepath.Join(dirBox, "rootfs")
	_ = os.MkdirAll(filepath.Join(rootfs, "etc"), 0755)
	_ = os.WriteFile(filepath.Join(rootfs, "etc", "stale"), []byte("old\n"), 0644)
	_ = os.WriteFile(filepath.Join(dirBox, "container.config"),
		[]byte("name=dirbox\nrootfs_path="+rootfs+"\n"), 0644)
	if err := c.Restore(model.RestoreRequest{TargetName: "dirbox", Filename: "box.tar.gz", Overwrite: true}); err != nil {
		t.Fatalf("overwrite restore: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rootfs, "etc", "stale")); !os.IsNotExist(err) {
		t.Error("stale file resurrected after overwrite restore")
	}
	if data, err := os.ReadFile(filepath.Join(rootfs, "etc", "hostname")); err != nil || string(data) != "restored\n" {
		t.Errorf("restored hostname mismatch: %q %v", data, err)
	}
}

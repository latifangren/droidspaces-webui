package hardware

import "testing"

func TestValidateUserStoragePath(t *testing.T) {
	for _, bad := range []string{"", "relative/path", "../up", "a\x00b"} {
		if _, err := validateUserStoragePath(bad); err == nil {
			t.Fatalf("expected rejection for %q", bad)
		}
	}
	clean, err := validateUserStoragePath("/data/local/Droidspaces/../Droidspaces/rootfs")
	if err != nil || clean != "/data/local/Droidspaces/rootfs" {
		t.Fatalf("unexpected: %q %v", clean, err)
	}
	if got := ProbeStorage("relative/path"); got.Support != StorageSupportUnusable {
		t.Fatalf("relative probe path must be unusable, got %+v", got)
	}
	if err := CreateBlankSparseImage("relative.img", 1); err == nil {
		t.Fatal("relative image destination must be rejected")
	}
}

func TestUnescapeOctalBounds(t *testing.T) {
	if got := unescapeOctal(`a\040b`); got != "a b" {
		t.Fatalf("space escape: %q", got)
	}
	if got := unescapeOctal(`a\777b`); got != `a\777b` {
		t.Fatalf("out-of-range escape must stay literal, got %q", got)
	}
}

package api

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIsHTTPSRequest(t *testing.T) {
	plain := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	if isHTTPSRequest(plain) {
		t.Fatal("plain HTTP must not be treated as HTTPS (LAN login would break)")
	}
	direct := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	direct.TLS = &tls.ConnectionState{}
	if !isHTTPSRequest(direct) {
		t.Fatal("direct TLS must be HTTPS")
	}
	proxied := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	proxied.Header.Set("X-Forwarded-Proto", "https")
	if !isHTTPSRequest(proxied) {
		t.Fatal("X-Forwarded-Proto https must be HTTPS")
	}
	proxiedHTTP := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	proxiedHTTP.Header.Set("X-Forwarded-Proto", "http")
	if isHTTPSRequest(proxiedHTTP) {
		t.Fatal("X-Forwarded-Proto http must not be HTTPS")
	}
}

func TestBackupFilePath(t *testing.T) {
	if _, _, ok := backupFilePath("/data/backups", ".."); ok {
		t.Fatal(".. must be rejected")
	}
	if _, _, ok := backupFilePath("/data/backups", "../etc/passwd"); !ok {
		// Base() reduces to passwd inside the backups dir: contained, allowed
		t.Fatal("contained base name should resolve inside backups dir")
	}
	path, name, ok := backupFilePath("/data/backups", "a.tar.gz")
	if !ok || name != "a.tar.gz" || path != "/data/backups/a.tar.gz" {
		t.Fatalf("unexpected resolution: %q %q %v", path, name, ok)
	}
}

package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func updateFixture(t *testing.T) (string, ClientRelease) {
	t.Helper()
	root := t.TempDir()
	data := []byte("enterprise release fixture")
	digest := sha256.Sum256(data)
	r := ClientRelease{Version: "1.4.7", Build: 65, Notes: "企业更新", Filename: "rustdesk-1.4.7-windows-x64-install.exe", SHA256: hex.EncodeToString(digest[:]), Size: int64(len(data))}
	if err := os.WriteFile(filepath.Join(root, r.Filename), data, 0600); err != nil {
		t.Fatal(err)
	}
	manifest, _ := json.Marshal(map[string]ClientRelease{"windows-x86_64": r})
	if err := os.WriteFile(filepath.Join(root, "stable.json"), manifest, 0600); err != nil {
		t.Fatal(err)
	}
	return root, r
}

func updateRequest(root, path string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/api/client-update", clientUpdateHandler(root))
	router.GET("/api/client-update/download/:filename", clientDownloadHandler(root))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	return w
}

func TestEnterpriseClientUpdateManifest(t *testing.T) {
	root, release := updateFixture(t)
	w := updateRequest(root, "/api/client-update?platform=windows&arch=x86_64")
	if w.Code != 200 || !strings.Contains(w.Body.String(), release.SHA256) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("invalid response: %d %s", w.Code, w.Body.String())
	}
	for _, path := range []string{"/api/client-update?platform=macos&arch=aarch64", "/api/client-update?platform=linux&arch=x86_64", "/api/client-update"} {
		if w := updateRequest(root, path); w.Code != 204 {
			t.Fatalf("unsupported target: %d", w.Code)
		}
	}
	if w := updateRequest(t.TempDir(), "/api/client-update"); w.Code != 204 {
		t.Fatal(w.Code)
	}
}

func TestEnterpriseClientUpdateDownloadIntegrity(t *testing.T) {
	root, release := updateFixture(t)
	path := "/api/client-update/download/" + release.Filename
	w := updateRequest(root, path)
	if w.Code != 200 || w.Body.String() != "enterprise release fixture" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("invalid download: %d", w.Code)
	}
	if w := updateRequest(root, "/api/client-update/download/unlisted.exe"); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if err := os.WriteFile(filepath.Join(root, release.Filename), []byte(strings.Repeat("x", int(release.Size))), 0600); err != nil {
		t.Fatal(err)
	}
	if w := updateRequest(root, path); w.Code != 503 {
		t.Fatalf("tampered package served: %d", w.Code)
	}
}

func TestEnterpriseClientUpdateValidation(t *testing.T) {
	_, valid := updateFixture(t)
	for _, name := range []string{"../setup.exe", "rustdesk-../setup-install.exe", "rustdesk-mac.dmg", "rustdesk-setup.exe"} {
		r := valid
		r.Filename = name
		if validClientRelease("windows-x86_64", r) {
			t.Fatal("unsafe filename accepted")
		}
	}
	r := valid
	r.SHA256 = "bad"
	if validClientRelease("windows-x86_64", r) {
		t.Fatal("invalid hash accepted")
	}
	r = valid
	r.Version = "latest"
	if validClientRelease("windows-x86_64", r) {
		t.Fatal("invalid version accepted")
	}
	r = valid
	r.Size = 0
	if validClientRelease("windows-x86_64", r) {
		t.Fatal("empty package accepted")
	}
	root := t.TempDir()
	for _, data := range []string{"{broken", strings.Repeat("x", 32769)} {
		if err := os.WriteFile(filepath.Join(root, "stable.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if w := updateRequest(root, "/api/client-update"); w.Code != 503 {
			t.Fatal(w.Code)
		}
	}
}

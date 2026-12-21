package adminportal

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/tellyouwhat/backend/internal/adminauth"
	"github.com/tellyouwhat/backend/internal/journal/readaloud"
	"github.com/tellyouwhat/backend/internal/testutil"
)

// Local browser, virtual authenticator and disposable database. No cloud or Apple requests.
func TestAdminSessionBrowser(t *testing.T) {
	if os.Getenv("PLAYWRIGHT_MODULE") == "" {
		t.Skip("requires PLAYWRIGHT_MODULE for browser checks")
	}
	db := testutil.MySQL(t)
	repo := adminauth.NewMySQLRepository(db)
	token, err := adminauth.RandomToken(32)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateBootstrapToken(t.Context(), adminauth.TokenHash(token), time.Now().Add(15*time.Minute)); err != nil {
		t.Fatal(err)
	}
	auth, err := adminauth.NewService(repo, adminauth.NewMemoryStateStore(time.Now), adminauth.Config{
		RPID: "admin.e2e.test", Origin: "https://admin.e2e.test", AppIDs: []string{"journal"},
	}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	catalog := &readaloud.CatalogStore{DB: db}
	portal, err := NewServer(auth, nil, NewMySQLOperationStore(db), NewMySQLMetricsReader(db), Config{
		Environment: "development", Apps: []AdminApp{{ID: "journal", DisplayName: "告你手记"}}, PreviewSigningKey: make([]byte, 32),
		VoiceCatalog: catalog, VoiceDiscovery: readaloud.Discovery{}, VoiceWritesEnabled: true,
	}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(portal.Router())
	defer server.Close()
	input, err := json.Marshal(map[string]string{"server": server.URL, "token": token})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "node", "../../scripts/admin-session-browser.mjs")
	cmd.Stdin = bytes.NewReader(input)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, strings.ReplaceAll(string(out), token, "[redacted]"))
	}
	published, err := catalog.Current(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := published.Public(); err != nil {
		t.Fatal(err)
	}
}

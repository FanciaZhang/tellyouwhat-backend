package adminportal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tellyouwhat/backend/internal/adminauth"
	"github.com/tellyouwhat/backend/internal/appstoreconnect"
	"github.com/tellyouwhat/backend/internal/journal/readaloud"
	"github.com/tellyouwhat/backend/internal/testutil"
)

// Each App has an independent fake Apple inventory. The real admin handlers,
// preview checks, audit and operation store run for every write.
type sessionOffers struct {
	OfferManager
	mu    sync.Mutex
	app   string
	offer appstoreconnect.Offer
}

func (f *sessionOffers) ListOffers(context.Context) ([]appstoreconnect.Offer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.offer.ID == "" {
		return nil, nil
	}
	return []appstoreconnect.Offer{f.offer}, nil
}

func (f *sessionOffers) CreateFreeOffer(_ context.Context, draft appstoreconnect.OfferDraft) (appstoreconnect.Offer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.offer = appstoreconnect.Offer{
		ID: "test-" + f.app, Name: draft.Name, Active: true, Duration: draft.Duration,
		CustomerEligibilities: draft.CustomerEligibilities, AutoRenewEnabled: draft.AutoRenewEnabled,
	}
	return f.offer, nil
}

func (f *sessionOffers) DeactivateOffer(_ context.Context, id string) (appstoreconnect.Offer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.offer.ID != id {
		return appstoreconnect.Offer{}, errors.New("unknown test offer")
	}
	f.offer.Active = false
	return f.offer, nil
}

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
	apps, appIDs, managers := sessionAppFixtures()
	auth, err := adminauth.NewService(repo, adminauth.NewMemoryStateStore(time.Now), adminauth.Config{
		RPID: "admin.e2e.test", Origin: "https://admin.e2e.test", AppIDs: appIDs,
	}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	catalog := &readaloud.CatalogStore{DB: db}
	portal, err := NewServer(auth, managers, NewMySQLOperationStore(db), NewMySQLMetricsReader(db), Config{
		Environment: "development", Apps: apps, WritesEnabled: true, PreviewSigningKey: make([]byte, 32),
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
	for _, app := range apps {
		for _, action := range []string{"offer.create", "offer.deactivate"} {
			var count int
			err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM admin_audit_events
				WHERE app_id=? AND action=? AND target_id=? AND outcome='succeeded'`, app.ID, action, "test-"+app.ID).Scan(&count)
			if err != nil {
				t.Fatal(err)
			}
			if count != 1 {
				t.Fatalf("%s %s: got %d successful audit events, want one", app.ID, action, count)
			}
		}
	}
	published, err := catalog.Current(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	public, err := published.Public()
	if err != nil || len(public.Voices) != 2 || public.DefaultVoiceID != "multi_female_zhixingnv_v3_uranus_bigtts" ||
		public.Voices[0].ID != public.DefaultVoiceID || public.Voices[1].ID != "zh_male_xionger_uranus_bigtts" {
		t.Fatalf("unexpected selected voices: %+v (%v)", public, err)
	}
}

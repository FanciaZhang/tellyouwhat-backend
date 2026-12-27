package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/promptconfig"
	"github.com/tellyouwhat/backend/internal/testutil"
)

func TestSyntheticPreviewUsesCurrentTextModelWithHistoricalEndpoints(t *testing.T) {
	ctx := t.Context()
	db := testutil.MySQL(t)
	t.Setenv("PAYLOAD_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("ARK_MANAGEMENT_CREDENTIAL_FILE", "")
	user := uuid.NewString()
	if _, err := db.ExecContext(ctx, "INSERT INTO admin_users(id,webauthn_id,display_name,role) VALUES(?,?,?,'admin')", user, []byte(user), "Fixture"); err != nil {
		t.Fatal(err)
	}
	store := promptconfig.Store{DB: db}
	policy := promptconfig.Defaults("ep-retired-lite", "ep-retired-pro", "ep-retired-voice", 90)["journal"]
	if err := store.Initialize(ctx, "journal", policy, time.Now()); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := syntheticEvaluation(ctx, db, []string{"preview"}, &out); err != nil {
		t.Fatal(err)
	}
	var view struct {
		Models       []string
		Samples      int
		MaximumCalls int
		ReservedCNY  float64
		Digest       string
	}
	if err := json.Unmarshal(out.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Models) != 3 || view.Samples == 0 || view.MaximumCalls == 0 || view.ReservedCNY <= 0 || len(view.Digest) != 64 {
		t.Fatal("incomplete evaluation preview")
	}
	for _, model := range view.Models {
		if model != promptconfig.JournalTextModel {
			t.Fatal("historical evaluation model selected")
		}
	}
	saved, err := store.Current(ctx, "journal")
	if err != nil || saved.Policy.Journal.Organize.Lite.Model != "ep-retired-lite" {
		t.Fatal("preview changed the published policy")
	}
	var runs int
	if err = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM prompt_eval_runs").Scan(&runs); err != nil || runs != 0 {
		t.Fatal("preview created an evaluation")
	}
}

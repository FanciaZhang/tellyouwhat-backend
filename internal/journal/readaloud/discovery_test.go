package readaloud

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestPublicVoiceInventory(t *testing.T) {
	inventory, err := (Discovery{}).Candidates(context.Background())
	if err != nil || inventory.ProviderCount != 69 || len(inventory.Voices) != 69 || len(inventory.Issues) != 0 {
		t.Fatal("incomplete public list", err)
	}
	ids := map[string]bool{}
	languages := map[string]int{}
	for i, v := range inventory.Voices {
		if ids[v.ID] || v.Voice().Validate() != nil || v.Enabled || v.BillingClass != "unreviewed" || v.Voice().IsApproved() || v.Rank != i+1 || !strings.HasSuffix(v.Name, " 3.0") {
			t.Fatalf("unsafe public candidate %s", v.ID)
		}
		ids[v.ID] = true
		for _, l := range v.Languages {
			languages[l]++
		}
		if strings.HasPrefix(v.Languages[0], "en") {
			if v.ProbeText != englishPreview {
				t.Fatal("different English preview")
			}
		} else if v.ProbeText != diaryPreview {
			t.Fatal("different diary preview")
		}
	}
	if !slices.Contains(inventory.Voices[0].Languages, "zh-cn") || languages["ja"] < 2 || languages["en"] < 6 || len(languages) < 30 {
		t.Fatal("lost language defaults")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (Discovery{}).Candidates(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestMySQLPublicCatalogPublishesAllPresetsInListeningOrder(t *testing.T) {
	store, m, now := catalogTestStore(t)
	ctx := context.Background()
	inventory, err := (Discovery{}).Candidates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range inventory.Voices {
		inventory.Voices[i].Enabled = true
		inventory.Voices[i].BillingClass = "standard"
	}
	draft, err := store.Draft(ctx, CatalogDraft{DefaultVoiceID: inventory.Voices[0].ID, Voices: inventory.Voices}, m, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Publish(ctx, CatalogPublication{Revision: draft.Version}, anotherMutation(m), now); !errors.Is(err, ErrCatalog) {
		t.Fatal("unapproved candidate escaped", err)
	}
	if _, err = store.Publish(ctx, CatalogPublication{Revision: draft.Version, SkipSynthesisVerification: true}, anotherMutation(m), now); err != nil {
		t.Fatal(err)
	}
	selected, err := store.Current(ctx)
	if err != nil {
		t.Fatal(err)
	}
	public, err := selected.Public()
	if err != nil || len(public.Voices) != 69 || public.DefaultVoiceID != public.Voices[0].ID {
		t.Fatal(err)
	}
	for i, v := range public.Voices {
		if v.ID != inventory.Voices[i].ID || v.Revision == "" || selected.Voices[i].IsVerified() {
			t.Fatal("unexpected rank, revision or false proof", v.ID)
		}
	}
}

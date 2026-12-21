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
	if err != nil || inventory.ProviderCount != 70 || len(inventory.Voices) != 70 || !slices.Equal(inventory.SuggestedIDs, []string{xiongerID}) || len(inventory.Issues) != 0 {
		t.Fatal("incomplete public list", err)
	}
	ids := map[string]bool{}
	languages := map[string]int{}
	for i, v := range inventory.Voices {
		if v.Voice().ResourceID == ResourceIDV2 && v.ID != xiongerID {
			t.Fatal("unexpected V2 preset", v.ID)
		}
		if ids[v.ID] || v.Voice().Validate() != nil || v.Enabled || v.BillingClass != "unreviewed" || v.Voice().IsApproved() || v.Rank != i+1 || (v.ID != xiongerID && !strings.HasSuffix(v.Name, " 3.0")) {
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
	if err != nil || len(public.Voices) != 70 || public.DefaultVoiceID != public.Voices[0].ID {
		t.Fatal(err)
	}
	for i, v := range public.Voices {
		if v.ID != inventory.Voices[i].ID || v.Revision == "" || selected.Voices[i].IsVerified() {
			t.Fatal("unexpected rank, revision or false proof", v.ID)
		}
	}
}

func TestMySQLAddOnlyXiongerToPublishedSelection(t *testing.T) {
	store, m, now := catalogTestStore(t)
	ctx := context.Background()
	inventory, err := (Discovery{}).Candidates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	first, hidden := inventory.Voices[0], inventory.Voices[1]
	first.Enabled, first.BillingClass, first.Name = true, "standard", "我的旁白"
	hidden.BillingClass = "standard"
	draft, err := store.Draft(ctx, CatalogDraft{DefaultVoiceID: first.ID, Voices: []VoiceConfiguration{first, hidden}}, m, now)
	if err != nil {
		t.Fatal(err)
	}
	old, err := store.Publish(ctx, CatalogPublication{Revision: draft.Version, SkipSynthesisVerification: true}, anotherMutation(m), now)
	if err != nil {
		t.Fatal(err)
	}
	bear := inventory.Voices[len(inventory.Voices)-1]
	if bear.ID != "zh_male_xionger_uranus_bigtts" || bear.Name != "熊二 2.0" || bear.Voice().ResourceID != ResourceIDV2 {
		t.Fatal(bear)
	}
	bear.Enabled, bear.BillingClass = true, "standard"
	next, err := store.Draft(ctx, CatalogDraft{BaseVersion: old.Version, DefaultVoiceID: first.ID, Voices: []VoiceConfiguration{first, hidden, bear}}, anotherMutation(m), now)
	if err != nil || !next.Voices[0].IsApproved() || next.Voices[2].IsApproved() {
		t.Fatal("approval was lost or transferred", err)
	}
	if _, err = store.Publish(ctx, CatalogPublication{BaseVersion: old.Version, Revision: next.Version, SkipSynthesisVerification: true}, anotherMutation(m), now); err != nil {
		t.Fatal(err)
	}
	current, err := store.Current(ctx)
	if err != nil {
		t.Fatal(err)
	}
	public, err := current.Public()
	if err != nil || len(public.Voices) != 2 || public.DefaultVoiceID != first.ID || public.Voices[0].Name != first.Name || public.Voices[0].Revision != old.Voices[0].policyHash() || public.Voices[1].ID != bear.ID {
		t.Fatal(public, err)
	}
	before, err := store.Get(ctx, old.Version)
	if err != nil || len(before.Voices) != 2 {
		t.Fatal("rewrote history", err)
	}
	wrong := current.Voices[2]
	wrong.ResourceID = ResourceIDV3
	if wrong.Validate() == nil || wrong.IsApproved() {
		t.Fatal("accepted mixed-up model or approval")
	}
	wrong.ID = "zh_male_xionger_mars_bigtts"
	if Configuration(wrong).Voice().Validate() == nil {
		t.Fatal("older generation accepted as V2")
	}
}

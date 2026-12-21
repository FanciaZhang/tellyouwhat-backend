package development

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/costcontrol"
	"github.com/tellyouwhat/backend/internal/journal/readaloud"
	"github.com/tellyouwhat/backend/internal/testutil"
)

// Explicitly enabled, synthetic-only acceptance. The cumulative ledger is
// supplied by the operator; restarting this test never resets its 50 CNY cap.
func configuredReadAloud(t *testing.T) (*readaloud.MeteredSynthesizer, string) {
	t.Helper()
	key, directory := os.Getenv("JOURNAL_SYNTHETIC_READ_ALOUD_KEY_FILE"), os.Getenv("JOURNAL_SYNTHETIC_READ_ALOUD_OUTPUT")
	if key == "" || directory == "" {
		t.Skip("explicit configured-provider acceptance only")
	}
	ledgerPath := filepath.Join(directory, "cost-events.json")
	if _, err := os.Stat(ledgerPath); err != nil {
		t.Fatal("existing cumulative ledger required")
	}
	ledger, err := NewFileCostStore(ledgerPath, 50*costcontrol.NanosPerCNY, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	budget, err := costcontrol.New(ledger, costcontrol.Limits{MonthlyBudgetNanos: 50 * costcontrol.NanosPerCNY, MaxConcurrent: 2, LeaseDuration: 15 * time.Minute}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := readaloud.NewProviderFromFile(key)
	if err != nil {
		t.Fatal(err)
	}
	metered, err := readaloud.NewMeteredSynthesizer(provider, budget)
	if err != nil {
		t.Fatal(err)
	}
	return metered, directory
}

func TestConfiguredReadAloudTiming(t *testing.T) {
	metered, directory := configuredReadAloud(t)
	for _, sample := range []struct{ name, text, dialect string }{
		{"long", strings.Repeat("沿着河岸慢慢往前走阳光从树叶的缝隙里落下来今天不需要赶路只想把这些安静的片刻认真记下来", 5), ""},
		{"dialect", strings.Repeat("今天沿着河边走了一会儿，慢慢记下路上的风景。", 3), "beijing"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			var pcm []byte
			var cues []readaloud.Timing
			input := readaloud.Synthesis{RequestID: uuid.NewString(), Text: sample.text, VoiceID: "multi_female_zhixingnv_v3_uranus_bigtts", Style: "natural", Dialect: sample.dialect,
				OnTimings: func(values []readaloud.Timing) error { cues = append([]readaloud.Timing(nil), values...); return nil }}
			usage, callErr := metered.Synthesize(t.Context(), input, func(data []byte) error { pcm = append(pcm, data...); return nil })
			receipt := struct {
				Synthetic bool
				Text      string
				Timings   []readaloud.Timing
				Usage     readaloud.SynthesisUsage
				Success   bool
			}{true, sample.text, cues, usage, callErr == nil}
			data, _ := json.MarshalIndent(receipt, "", "  ")
			if err := os.WriteFile(filepath.Join(directory, sample.name+".json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			if len(pcm) > 0 {
				if err := os.WriteFile(filepath.Join(directory, sample.name+".pcm"), pcm, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if callErr != nil {
				t.Fatal(callErr)
			}
			if len(cues) < 2 || usage.AudioBytes != len(pcm) || !usage.UsageKnown ||
				cues[len(cues)-1].UTF16Location+cues[len(cues)-1].UTF16Length != len(utf16.Encode([]rune(sample.text))) ||
				cues[len(cues)-1].EndMilliseconds > len(pcm)*1000/(readaloud.SampleRate*2)+100 {
				t.Fatalf("playable audio lacks verified text positions: cues=%d bytes=%d", len(cues), len(pcm))
			}
			t.Logf("configured synthesis: bytes=%d cues=%d characters=%d", len(pcm), len(cues), usage.Characters)
		})
	}
}

type syntheticSpeechCatalog struct{ readaloud.CatalogRevision }

func (c syntheticSpeechCatalog) Current(context.Context) (readaloud.CatalogRevision, error) {
	return c.CatalogRevision, nil
}

// Exercise the modified session path with the real provider, without changing
// the deployed gateway, catalog, entitlement records or a user database.
func TestConfiguredReadAloudJournalProjection(t *testing.T) {
	metered, _ := configuredReadAloud(t)
	db := testutil.MySQL(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	now := time.Now().UTC()
	voice, _, err := readaloud.VerifyVoice(ctx, readaloud.Voice{
		ID: "multi_female_zhixingnv_v3_uranus_bigtts", Name: "知性女声 3.0", Languages: []string{"zh-cn"}, Styles: []string{"natural"},
		ResourceID: readaloud.ResourceIDV3, BillingClass: "standard", ProbeText: "早上好。"}, metered, now)
	if err != nil {
		t.Fatal(err)
	}
	voice.Enabled = true
	catalog := syntheticSpeechCatalog{readaloud.CatalogRevision{Catalog: readaloud.Catalog{Version: uuid.NewString(), DefaultVoiceID: voice.ID, Voices: []readaloud.Voice{voice}}}}
	public, err := catalog.Public()
	if err != nil {
		t.Fatal(err)
	}
	quota := readaloud.QuotaStore{DB: db}
	grant := readaloud.Grant{Subject: readaloud.Subject{AppID: "journal", ID: uuid.NewString()}, Purpose: "journal", Start: now.Add(-time.Minute), End: now.Add(time.Hour), Limit: 64}
	service, err := readaloud.NewSessionService(ctx, quota, metered, catalog, func(context.Context, readaloud.Subject, string) error { return nil }, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { service.Run(); close(done) }()
	defer func() { service.Close(); <-done }()
	command := readaloud.SessionCommand{Purpose: grant.Purpose, VoiceRevision: public.Voices[0].Revision, Synthesis: readaloud.Synthesis{RequestID: uuid.NewString(), VoiceID: voice.ID, Style: "natural", Text: "🌱|---|---|"}}
	if _, err := service.Create(ctx, grant, command); !errors.Is(err, readaloud.ErrUnreadableText) {
		t.Fatal("silent request admitted", err)
	}
	command.Text = "## 🌿**清晨**\u200b，我在[河边](https://example.org/private)散步。"
	if _, err := service.Create(ctx, grant, command); err != nil {
		t.Fatal(err)
	}
	offset := 0
	for {
		info, frames, changed, err := service.Read(ctx, grant.Subject, command.RequestID, offset)
		if err != nil {
			t.Fatal(err)
		}
		for _, frame := range frames {
			if frame.Offset != offset || len(frame.PCM) == 0 || len(frame.PCM)%2 != 0 {
				t.Fatal("broken PCM cursor")
			}
			offset = frame.Sequence
		}
		if offset < info.LastSequence {
			continue
		}
		if info.State == "succeeded" {
			row, err := quota.Get(ctx, grant.Subject, command.RequestID)
			if err != nil || !row.UsageKnown || row.Characters != len([]rune("清晨，我在河边散步。")) || row.ActualCharacters <= 0 || offset == 0 || len(info.Timings) == 0 || info.Timings[0].UTF16Location != 7 {
				t.Fatalf("unexpected stream: error=%v, characters=%d actual=%d, bytes=%d timings=%v", err, row.Characters, row.ActualCharacters, offset, info.Timings)
			}
			t.Logf("synthetic session: characters=%d actual=%d bytes=%d timings=%d", row.Characters, row.ActualCharacters, offset, len(info.Timings))
			break
		}
		if info.State != "preparing" && info.State != "running" {
			t.Fatalf("unexpected terminal: %s %s", info.State, info.Problem)
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-changed:
		}
	}
}

// Use a public sentence for both generations, with one admission per
// voice and no automatic retry. Only the configured development project is used.
func TestConfiguredReadAloudCuratedVoices(t *testing.T) {
	speaker, directory := configuredReadAloud(t)
	for _, sample := range []struct{ name, id string }{
		{"xionger", "zh_male_xionger_uranus_bigtts"},
		{"narrator", "multi_female_zhixingnv_v3_uranus_bigtts"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			const text = "雨停了，河面上又有了阳光。"
			var pcm []byte
			var cues []readaloud.Timing
			usage, err := speaker.Synthesize(ctx, readaloud.Synthesis{RequestID: uuid.NewString(), VoiceID: sample.id,
				Text: text, Language: "zh-cn", Style: "natural", OnTimings: func(c []readaloud.Timing) error { cues = c; return nil }},
				func(audio []byte) error { pcm = append(pcm, audio...); return nil })
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(directory, sample.name+".pcm"), pcm, 0600); err != nil {
				t.Fatal(err)
			}
			t.Logf("audio bytes=%d timing cues=%d subscriber characters=%d vendor characters=%d", len(pcm), len(cues), usage.Characters, usage.BillableCharacters)
			if usage.AudioBytes != len(pcm) || !usage.UsageKnown || usage.Characters != len([]rune(text)) || len(cues) < 2 ||
				cues[len(cues)-1].EndMilliseconds > len(pcm)*1000/(readaloud.SampleRate*2)+100 {
				t.Fatal("missing audio, usage or timing evidence")
			}
		})
	}
}

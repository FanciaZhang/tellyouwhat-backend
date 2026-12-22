package config

import "testing"

func TestAudioStoryRequiresJournalCredentialAndBoundedSettlement(t *testing.T) {
	t.Setenv("PLATFORM_APPS", "journal")
	t.Setenv("JOURNAL_ARK_API_KEY", "text-only")
	for _, tc := range []struct {
		key, rate string
		valid     bool
	}{{"", "", true}, {"", "1", false}, {"audio", "", false}, {"audio", "bad", false}, {"audio", "1000000001", false}, {"audio", "1", true}} {
		t.Setenv("JOURNAL_AUDIO_STORY_API_KEY", tc.key)
		t.Setenv("JOURNAL_AUDIO_STORY_NANOS_PER_SECOND", tc.rate)
		cfg, err := loadPlatformUnchecked()
		if (err == nil) != tc.valid {
			t.Fatalf("invalid configuration outcome, valid=%v", tc.valid)
		}
		if err == nil {
			audio := cfg.Apps[0].JournalAudioStory
			if (audio != nil) != (tc.key != "") || audio != nil && audio.APIKey != tc.key {
				t.Fatal("unexpected credential fallback")
			}
		}
	}
}

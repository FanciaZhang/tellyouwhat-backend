package config

import "testing"

func TestHealthEndpointAliases(t *testing.T) {
	t.Setenv("HEALTH_ARK_ENDPOINT_MEAL_PHOTO_CAPTURE", "ep-new-photo")
	t.Setenv("HEALTH_ARK_ENDPOINT_MEAL_TEXT_CAPTURE", "ep-new-text")
	t.Setenv("JOURNAL_ARK_PRO_MODEL_ID", "ep-journal")
	aliases, err := HealthEndpointAliases()
	if err != nil || len(aliases) != 0 {
		t.Fatal("changed unmigrated environment", err)
	}
	t.Setenv("HEALTH_PREVIOUS_ARK_ENDPOINT_MEAL_PHOTO_CAPTURE", "ep-old-photo")
	t.Setenv("HEALTH_PREVIOUS_ARK_ENDPOINT_MEAL_TEXT_CAPTURE", "ep-old-text")
	aliases, err = HealthEndpointAliases()
	if err != nil || len(aliases) != 2 || aliases.Resolve("ep-old-photo") != "ep-new-photo" ||
		aliases.Resolve("ep-old-text") != "ep-new-text" || aliases.Resolve("ep-other") != "ep-other" {
		t.Fatal("unexpected route mapping", err)
	}
	for _, tc := range []struct{ old, current string }{
		{"ep-old-text", "ep-new-photo"}, {"ep-new-text", "ep-new-photo"},
		{"ep-journal", "ep-new-photo"}, {"ep-old-photo", "ep-journal"},
		{"ep-old-photo", "ep-new-text"}, {"ep-new-photo", "ep-new-photo"},
		{"ep-old-photo", ""}, {"", "ep-new-photo"}, {"not-an-id", "ep-new-photo"},
	} {
		t.Run(tc.old+"_"+tc.current, func(t *testing.T) {
			t.Setenv("HEALTH_PREVIOUS_ARK_ENDPOINT_MEAL_PHOTO_CAPTURE", tc.old)
			t.Setenv("HEALTH_ARK_ENDPOINT_MEAL_PHOTO_CAPTURE", tc.current)
			if _, err := HealthEndpointAliases(); err == nil {
				t.Fatal("accepted invalid alias")
			}
		})
	}
}

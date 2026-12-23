package provider

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tellyouwhat/backend/internal/journal/contracts"
	"github.com/tellyouwhat/backend/internal/promptconfig"
)

func TestPostOrganizationBudgetIsNotTheProviderLimit(t *testing.T) {
	for _, illustrations := range []bool{false, true} {
		req := contracts.OrganizeRequest{PostOrganization: true, GenerateTitle: true, IllustrationSuggestionsEnabled: illustrations, Body: "起风了。"}
		p, _, err := PrepareOrganize(t.Context(), req, true, Config{ProModel: promptconfig.JournalTextModel})
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err = json.Unmarshal(p.Body, &body); err != nil {
			t.Fatal(err)
		}
		want := 256
		if illustrations {
			want = 4096
		}
		if p.Parameters.MaxOutputTokens != want || body["max_output_tokens"] != float64(100000) || body["model"] != promptconfig.JournalTextModel {
			t.Fatal("wrong limit or estimate", p.Parameters)
		}
		for _, field := range []string{"thinking", "reasoning", "reasoning_effort"} {
			if _, ok := body[field]; ok {
				t.Fatal("forced reasoning", field)
			}
		}
	}
}

func TestRatingRoutesTextAndPhotosSeparately(t *testing.T) {
	requests := make(chan map[string]any, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if r.Header.Get("Authorization") != "Bearer original" {
			t.Error("sent dedicated credential to alternate endpoint")
		}
		requests <- body
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	c := New(Config{BaseURL: server.URL, APIKey: "original", DeepSeekAPIKey: "dedicated", LiteModel: "image-model"}, server.Client())
	for _, photos := range [][]string{nil, {"fixture"}} {
		_, _, _ = c.RatingItems(t.Context(), RatingRequest{Excerpt: "白切鸡2星", Discover: true, Photos: photos})
		var b map[string]any
		select {
		case b = <-requests:
		default:
			t.Fatal("missing request")
		}
		if len(photos) > 0 {
			if b["model"] != "image-model" || b["thinking"] == nil || b["max_output_tokens"] != float64(RatingOutput) {
				t.Fatal("changed image handling")
			}
			continue
		}
		if b["model"] != promptconfig.JournalTextModel || b["max_output_tokens"] != float64(100000) {
			t.Fatal("text route")
		}
		for _, key := range []string{"thinking", "reasoning", "reasoning_effort"} {
			if _, ok := b[key]; ok {
				t.Fatal(key)
			}
		}
	}
}

func TestDeepSeekCredentialScope(t *testing.T) {
	const ark = "https://ark.cn-beijing.volces.com/api/v3"
	for _, test := range []struct{ url, model, key, want string }{
		{ark + "/", promptconfig.JournalTextModel, "dedicated", "dedicated"},
		{ark, promptconfig.JournalTextModel, "", "original"},
		{ark, "ep-legacy", "dedicated", "original"},
		{ark + ".example.org", promptconfig.JournalTextModel, "dedicated", "original"},
		{"http://ark.cn-beijing.volces.com/api/v3", promptconfig.JournalTextModel, "dedicated", "original"},
	} {
		if got := ArkKey(test.url, test.model, "original", test.key); got != test.want {
			t.Error(test.url, test.model)
		}
	}
}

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

func TestRatingUsesDeepSeekAndDisablesThinkingOnlyForPhotos(t *testing.T) {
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
	for _, req := range []RatingRequest{
		{Excerpt: "白切鸡2星", Discover: true},
		{Photos: []string{"dish"}},
		{Photos: []string{"latte", "room"}, Scene: "drinks", Excerpt: "拿铁3星，环境好", Targets: []string{"环境", "服务"}},
	} {
		_, _, _ = c.RatingItems(t.Context(), req)
		var b map[string]any
		select {
		case b = <-requests:
		default:
			t.Fatal("missing request")
		}
		if b["model"] != promptconfig.JournalTextModel || b["max_output_tokens"] != float64(100000) || b["store"] != false {
			t.Fatal("wrong rating request settings")
		}
		for _, key := range []string{"reasoning", "reasoning_effort"} {
			if _, ok := b[key]; ok {
				t.Fatal(key)
			}
		}
		thinking, present := b["thinking"]
		if len(req.Photos) == 0 {
			if present {
				t.Fatal("text ratings must omit thinking")
			}
			continue
		}
		if v, ok := thinking.(map[string]any); !ok || v["type"] != "disabled" || len(v) != 1 {
			t.Fatal("photo ratings must disable thinking")
		}
		format := b["text"].(map[string]any)["format"].(map[string]any)
		fields := format["schema"].(map[string]any)["properties"].(map[string]any)
		dish := fields["dishes"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
		image, room := dish["image"].(map[string]any), fields["roomImage"].(map[string]any)
		maxIndex := float64(len(req.Photos))
		if image["minimum"] != 1.0 || image["maximum"] != maxIndex || room["minimum"] != 0.0 || room["maximum"] != maxIndex {
			t.Fatal("invalid image bounds")
		}
		box := dish["bbox"].(map[string]any)
		coord := box["items"].(map[string]any)
		if box["minItems"] != 4.0 || box["maxItems"] != 4.0 || coord["type"] != "integer" || coord["minimum"] != 0.0 || coord["maximum"] != 1000.0 {
			t.Fatal("invalid photo box schema")
		}
		if n := float64(len(req.Targets)); n > 0 {
			reviews := fields["reviews"].(map[string]any)
			if reviews["minItems"] != n || reviews["maxItems"] != n {
				t.Fatal("expected one review per target")
			}
		} else if _, ok := fields["reviews"]; ok {
			t.Fatal("unexpected reviews without targets")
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

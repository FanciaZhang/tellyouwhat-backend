package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	model "github.com/tellyouwhat/backend/internal/journal/provider"
	"github.com/tellyouwhat/backend/internal/platform/appregistry"
	"github.com/tellyouwhat/backend/internal/promptconfig"
	"github.com/tellyouwhat/backend/internal/quota"
	"github.com/tellyouwhat/backend/internal/usage"
)

func TestRatingPhotoAdmissionAndArkGrounding(t *testing.T) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 90, 60)), nil); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(buf.Bytes())
	body := `{"photos":["` + encoded + `"],"targets":[],"scene":"dining","excerpt":"","discover":false}`
	prefix := strings.Repeat("游", 9999) + "⭐"
	longBody := strings.Replace(body, `"excerpt":""`, `"excerpt":"`+prefix+`额外内容"`, 1)
	cases := []struct {
		label             string
		entitled, consent bool
		dailyTokens       int
		request, result   string
		status            int
	}{
		{"no subscription", false, true, 100000, body, "", 403},
		{"no consent", true, false, 100000, body, "", 403},
		{"over quota", true, true, 1, body, "", 429},
		{"not jpeg", true, true, 100000, `{"photos":["abcd"],"targets":[],"scene":"dining","excerpt":"","discover":false}`, "", 422},
		{"bad box", true, true, 100000, body, `{"items":[{"type":"food","name":"汤","bbox":[500,20,400,700]}]}`, 502},
		{"null coordinate", true, true, 100000, body, `{"items":[{"type":"food","name":"汤","bbox":[null,20,400,700]}]}`, 502},
		{"missing items", true, true, 100000, body, `{}`, 502},
		{"long journal", true, true, 100000, longBody, `{"items":[]}`, 200},
		{"no food", true, true, 100000, body, `{"items":[]}`, 200},
		{"two dishes", true, true, 100000, body, `{"items":[{"type":"food","name":"汤","bbox":[50,20,400,700]},{"type":"food","name":"面","bbox":[500,20,900,700]}]}`, 200},
		{"invalid then valid", true, true, 100000, body, `{"items":[{"type":"food","name":"汤","bbox":[1,2,700,900]}]}`, 200},
		{"unavailable then valid", true, true, 100000, body, `{"items":[]}`, 200},
		{"forbidden", true, true, 100000, body, "forbidden", 502},
		{"room", true, true, 100000, body, `{"items":[{"type":"environment","name":"环境","bbox":[0,0,1000,1000]}]}`, 200},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempt := calls.Add(1)
				if tc.label == "forbidden" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				if attempt == 1 && tc.label == "unavailable then valid" {
					w.WriteHeader(503)
					return
				}
				var input struct {
					Store    *bool
					Model    string
					Thinking struct{ Type string }
					Input    []struct {
						Content []struct {
							URL  string `json:"image_url"`
							Text string `json:"text"`
						}
					}
				}
				if r.URL.Path != "/responses" || r.Header.Get("Authorization") != "Bearer fixture" || json.NewDecoder(r.Body).Decode(&input) != nil || input.Store == nil || *input.Store || input.Model != promptconfig.JournalTextModel || input.Thinking.Type != "disabled" || len(input.Input) != 1 || len(input.Input[0].Content) != 2 || input.Input[0].Content[1].URL != "data:image/jpeg;base64,"+encoded {
					t.Error("unexpected Ark photo request")
				}
				if tc.label == "long journal" {
					var data struct{ Excerpt string }
					if json.Unmarshal([]byte(input.Input[0].Content[0].Text), &data) != nil || data.Excerpt != prefix {
						t.Error("expected the first 10000 scalars in a single Ark request")
					}
				}
				output := tc.result
				if tc.label == "invalid then valid" && attempt == 1 {
					output = "bad json"
				}
				fmt.Fprintf(w, `{"status":"completed","model":%q,"usage":{"input_tokens":331,"output_tokens":45},"output":[{"content":[{"type":"output_text","text":%q}]}]}`, input.Model, output)
			}))
			defer upstream.Close()
			limiter := quota.NewMemoryLimiter(quota.Limits{DailyTokensPerTransaction: tc.dailyTokens, MonthlyTokensPerTransaction: 200000})
			server := New(Dependencies{App: appregistry.App{ID: appregistry.Journal, AllowedOperationPrefix: "journal."}, Authenticator: fakeAuthenticator{appID: "journal"}, Entitlements: fakeEntitlements{allowed: tc.entitled}, Consent: fakeConsentGate{granted: tc.consent}, Quota: limiter, Usage: usage.NewMemoryRecorder(), JournalRatings: model.New(model.Config{LiteModel: "journal-lite", APIKey: "fixture", BaseURL: upstream.URL}, upstream.Client())})
			res := httptest.NewRecorder()
			server.Router().ServeHTTP(res, authorizedRequest(http.MethodPost, "/v1/journal/rating-items", tc.request))
			var wantCalls int32
			if tc.result != "" {
				wantCalls = 1
			}
			if (tc.status == 502 && tc.label != "forbidden") || strings.Contains(tc.label, "then valid") {
				wantCalls = 2
			}
			if res.Code != tc.status || calls.Load() != wantCalls || res.Header().Get("Cache-Control") != "no-store" || strings.Contains(res.Body.String(), encoded) {
				t.Fatalf("status=%v calls=%d body=%s", res.Code, calls.Load(), res.Body.String())
			}
			if tc.status == 200 {
				var result struct{ Items []model.RatingItem }
				if json.Unmarshal(res.Body.Bytes(), &result) != nil || result.Items == nil || strings.Count(tc.result, "bbox") != len(result.Items) {
					t.Fatal("invalid response")
				}
			}
		})
	}
}

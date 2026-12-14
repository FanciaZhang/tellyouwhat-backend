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
	"testing"

	model "github.com/tellyouwhat/backend/internal/journal/provider"
	"github.com/tellyouwhat/backend/internal/platform/appregistry"
	"github.com/tellyouwhat/backend/internal/quota"
	"github.com/tellyouwhat/backend/internal/usage"
)

func TestRatingPhotoAdmissionAndArkGrounding(t *testing.T) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 90, 60)), nil); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(buf.Bytes())
	body := `{"jpegBase64":"` + encoded + `"}`
	cases := []struct {
		label           string
		entitled        bool
		request, result string
		status          int
	}{
		{"no subscription", false, body, "", 403},
		{"not jpeg", true, `{"jpegBase64":"abcd"}`, "", 422},
		{"bad box", true, body, `{"items":[{"name":"汤","bbox":[500,20,400,700]}]}`, 502},
		{"null coordinate", true, body, `{"items":[{"name":"汤","bbox":[null,20,400,700]}]}`, 502},
		{"missing items", true, body, `{}`, 502},
		{"no food", true, body, `{"items":[]}`, 200},
		{"two dishes", true, body, `{"items":[{"name":"汤","bbox":[50,20,400,700]},{"name":"面","bbox":[500,20,900,700]}]}`, 200},
		{"room", true, body, `{"items":[{"name":"环境","bbox":[0,0,1000,1000]}]}`, 200},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			calls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				var input struct {
					Store *bool
					Model string
					Input []struct {
						Content []struct {
							URL string `json:"image_url"`
						}
					}
				}
				if r.URL.Path != "/responses" || r.Header.Get("Authorization") != "Bearer fixture" || json.NewDecoder(r.Body).Decode(&input) != nil || input.Store == nil || *input.Store || input.Model != "journal-lite" || len(input.Input) != 1 || len(input.Input[0].Content) != 2 || input.Input[0].Content[0].URL != "data:image/jpeg;base64,"+encoded {
					t.Error("unexpected Ark photo request")
				}
				fmt.Fprintf(w, `{"status":"completed","model":"journal-lite","usage":{"input_tokens":331,"output_tokens":45},"output":[{"content":[{"type":"output_text","text":%q}]}]}`, tc.result)
			}))
			defer upstream.Close()
			limiter := quota.NewMemoryLimiter(quota.Limits{DailyTokensPerTransaction: 100000, MonthlyTokensPerTransaction: 200000})
			server := New(Dependencies{App: appregistry.App{ID: appregistry.Journal, AllowedOperationPrefix: "journal."}, Authenticator: fakeAuthenticator{appID: "journal"}, Entitlements: fakeEntitlements{allowed: tc.entitled}, Quota: limiter, Usage: usage.NewMemoryRecorder(), JournalRatings: model.New(model.Config{LiteModel: "journal-lite", APIKey: "fixture", BaseURL: upstream.URL}, upstream.Client())})
			res := httptest.NewRecorder()
			server.Router().ServeHTTP(res, authorizedRequest(http.MethodPost, "/v1/journal/rating-items", tc.request))
			if res.Code != tc.status || (calls == 1) != (tc.result != "") || strings.Contains(res.Body.String(), encoded) {
				t.Fatalf("status=%v calls=%d body=%s", res.Code, calls, res.Body.String())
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

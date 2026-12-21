package readaloud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMixedVoiceStreamingAndPricing(t *testing.T) {
	input := validSynthesis()
	input.VoiceID = xiongerID
	input.Text = "[轻笑]今天😂好A"
	input.Pitch = 2
	input.Language = "zh-cn"
	input.Style = "calm"
	var cues []Timing
	input.OnTimings = func(t []Timing) error { cues = t; return nil }
	var audio bytes.Buffer
	emit := func(pcm []byte) error { _, err := audio.Write(pcm); return err }
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("X-Api-Key") != "fixture" {
			t.Error("invalid authentication")
		}
		if r.URL.Path != "/" {
			if r.URL.Path != "/"+validSynthesis().VoiceID+"/streaming" || r.Header.Get("X-Api-Resource-Id") != "" {
				t.Error("wrong V3 route")
			}
			fmt.Fprint(w, readyFrame+`{"event":"audio","audio":"AwQ="}`+closedFrame)
			return
		}
		if r.Header.Get("X-Api-Resource-Id") != "seed-tts-2.0" || r.Header.Get("X-Api-Request-Id") != input.RequestID || r.Header.Get("X-Request-Id") != "" || r.Header.Get("X-Control-Require-Usage-Tokens-Return") != "*" {
			t.Error("wrong V2 headers")
		}
		var body struct {
			Params struct {
				Text, Speaker, Additions string
				Audio                    struct {
					Format   string
					Rate     int  `json:"sample_rate"`
					Subtitle bool `json:"enable_subtitle"`
				} `json:"audio_params"`
			} `json:"req_params"`
			Model string `json:"model_id"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Model != "" || body.Params.Text != "今天好A" || body.Params.Speaker != xiongerID || body.Params.Audio.Format != "pcm" || body.Params.Audio.Rate != 24000 || !body.Params.Audio.Subtitle {
			t.Error("mixed-up V2 wire payload")
		}
		var additions struct {
			Language     string              `json:"explicit_language"`
			Post         struct{ Pitch int } `json:"post_process"`
			Instructions []string            `json:"context_texts"`
		}
		if json.Unmarshal([]byte(body.Params.Additions), &additions) != nil || additions.Language != "zh-cn" || additions.Post.Pitch != 2 || len(additions.Instructions) != 1 {
			t.Error("lost V2 controls")
		}
		fmt.Fprintln(w, `{"code":0,"sentence":{"text":"今天好A","words":[{"word":"好","startTime":0.1,"endTime":0.3}]}}`)
		fmt.Fprintln(w, `{"code":0,"data":"AQ=="}
{"code":20000000,"data":"Ag==","usage":{"text_words":4}}`)
	}))
	defer server.Close()
	p, _ := NewProvider(server.URL, "fixture", server.Client())
	store := &spendStore{}
	m := metered(t, store, p)
	usage, err := m.Synthesize(context.Background(), input, emit)
	if err != nil || !usage.UsageKnown || usage.BillableCharacters != 4 || usage.Characters != len([]rune(input.Text)) || !bytes.Equal(audio.Bytes(), []byte{1, 2}) || len(cues) != 1 || cues[0].UTF16Location != 8 {
		t.Fatal(usage, err, cues)
	}
	if store.attempts[0].Meter != ResourceIDV2 || store.attempts[0].ReservedNanos != 4*300000 || !store.known || store.actual != 4*300000 {
		t.Fatal("V2 cost mismatch", store)
	}
	if _, err = m.Synthesize(context.Background(), validSynthesis(), emit); err != nil || len(store.attempts) != 2 || store.attempts[1].Meter != ResourceIDV3 || store.actual != 21*150000 || !bytes.Equal(audio.Bytes(), []byte{1, 2, 3, 4}) {
		t.Fatal("V3 route after V2", err, store)
	}
}

func TestV2ErrorsNeverFallBackOrLeakText(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   error
		reason string
		retry  bool
	}{
		{200, `{"code":0,"data":"AQI=","usage":{"text_words":2}}`, ErrIncomplete, "incomplete_audio", false},
		{200, `{"code":20000000,"data":"AQ=="}`, ErrIncomplete, "incomplete_audio", false},
		{200, `{"code":20000000}`, ErrIncomplete, "incomplete_audio", false},
		{200, `{"event":"ready"}`, ErrIncomplete, "incomplete_audio", false},
		{200, `{"code":45000000,"message":"speaker permission denied: get resource id: access denied"}`, ErrProvider, "provider_access_denied", false},
		{403, `{"code":45000000,"message":"PRIVATE"}`, ErrProvider, "provider_access_denied", false},
		{400, `{"code":45000000,"message":"quota exceeded for types: concurrency"}`, ErrProvider, "provider_concurrency", true},
		{200, `{"code":45000000,"message":"PRIVATE"}`, ErrProvider, "provider_error", false},
		{200, `{"code":55000000}`, ErrProvider, "provider_error", true},
	} {
		calls := 0
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(tc.status)
			fmt.Fprint(w, tc.body)
		}))
		p, _ := NewProvider(server.URL, "fixture", server.Client())
		input := validSynthesis()
		input.VoiceID = xiongerID
		usage, err := p.Synthesize(context.Background(), input, func([]byte) error { return nil })
		server.Close()
		_, retry := transientFailure(err)
		if calls != 1 || !errors.Is(err, tc.want) || strings.Contains(err.Error(), "PRIVATE") || usage.UsageKnown || attemptReason(err) != tc.reason || retry != tc.retry {
			t.Fatal(tc, usage, err)
		}
	}
}

func TestXiongerProbeAndDefaultEndpoints(t *testing.T) {
	p, err := NewProvider("", "fixture", nil)
	if err != nil || p.endpointV2 != "https://openspeech.bytedance.com/api/v3/tts/unidirectional" || p.endpoint != "https://voice.cn-beijing.volces.com/api/v3/text-to-speech" {
		t.Fatal("wrong default provider endpoints", err)
	}
	inventory, err := (Discovery{}).Candidates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	candidate := inventory.Voices[len(inventory.Voices)-1]
	candidate.BillingClass = "standard"
	calls := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Resource-Id") != ResourceIDV2 {
			t.Error("probe took the wrong route")
		}
		calls++
		fmt.Fprint(w, `{"code":20000000,"data":"AQI=","usage":{"text_words":7}}`)
	}))
	defer server.Close()
	p, _ = NewProvider(server.URL, "fixture", server.Client())
	checked, preview, err := VerifyVoice(context.Background(), candidate.Voice(), metered(t, &spendStore{}, p), time.Now())
	if err != nil || !checked.IsVerified() || checked.Enabled || len(preview) != 2 || calls != 5 {
		t.Fatal(calls, err)
	}
}

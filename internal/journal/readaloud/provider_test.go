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

	"github.com/google/uuid"
)

const closedFrame = `{"event":"final","is_final":true,"reason":"TTS_STREAM_FINAL_REASON_CLOSED","usage":{"characters":21}}`
const readyFrame = `{"event":"ready"}` + "\n"

func validSynthesis() Synthesis {
	return Synthesis{RequestID: uuid.NewString(), Text: "这是一篇合成测试手记。", VoiceID: "multi_female_zhixingnv_v3_uranus_bigtts", Style: "natural"}
}

func TestProviderStreamsPCMAndAccountsOnlyFinalUsage(t *testing.T) {
	input := validSynthesis()
	input.VoiceID = "multi_male_motivational-coach_v3_uranus_bigtts"
	input.Pitch = -2
	input.Style = "calm"
	input.Language = "ja"
	var timings []Timing
	input.OnTimings = func(t []Timing) error { timings = t; return nil }
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/"+input.VoiceID+"/streaming" || r.Method != "POST" || r.Header.Get("X-Api-Key") != "synthetic-key" || r.Header.Get("X-Request-Id") != input.RequestID || r.Header.Get("X-Api-Resource-Id") != "" {
			t.Error("wrong v3 path or headers")
		}
		var body struct {
			Text     string
			Model    string `json:"model_id"`
			Language string `json:"language_code"`
			Format   struct {
				Format     string
				SampleRate int `json:"sample_rate"`
			} `json:"output_format"`
			Settings struct {
				Pitch        int
				Instructions []string
				Fidelity     bool `json:"fidelity_boost"`
			} `json:"voice_settings"`
			Inline   *bool `json:"enable_inline_tag"`
			Subtitle bool  `json:"enable_subtitle"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Text != input.Text || body.Model != "doubao-seed-tts-3.0" || body.Language != "ja" || body.Format.Format != "pcm" || body.Format.SampleRate != 24000 || body.Settings.Pitch != -2 || len(body.Settings.Instructions) != 1 || !body.Settings.Fidelity || !body.Subtitle || body.Inline == nil || *body.Inline {
			t.Errorf("wrong request %#v", body)
		}
		w.Header().Set("X-Tt-Logid", "synthetic-log")
		fmt.Fprint(w, `{"event":"ready"}`+"\n"+`{"event":"au`)
		w.(http.Flusher).Flush()
		fmt.Fprintln(w, `dio","audio":"AQID"}`)
		fmt.Fprintln(w, `{"event":"alignment","text":"这是","words":[{"word":"这是","startTime":0,"endTime":0.4}]}`)
		fmt.Fprintln(w, `{"event":"audio","audio":"BA=="}`)
		fmt.Fprintln(w, closedFrame)
	}))
	defer server.Close()
	provider, err := NewProvider(server.URL, "synthetic-key", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	var audio bytes.Buffer
	usage, err := provider.Synthesize(context.Background(), input, func(chunk []byte) error { _, err := audio.Write(chunk); return err })
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(audio.Bytes(), []byte{1, 2, 3, 4}) || usage.AudioBytes != 4 || !usage.UsageKnown || usage.BillableCharacters != 21 || usage.Characters != len([]rune(input.Text)) || len(timings) != 1 || timings[0].UTF16Length != 2 || usage.LogID != "synthetic-log" {
		t.Fatalf("invalid streamed result: %+v", usage)
	}
}

func TestProviderRejectsInvalidInputBeforeCallingUpstream(t *testing.T) {
	called := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer server.Close()
	provider, _ := NewProvider(server.URL, "synthetic-key", server.Client())
	for _, mutate := range []func(*Synthesis){
		func(x *Synthesis) { x.Text = " " }, func(x *Synthesis) { x.Text = strings.Repeat("字", 301) },
		func(x *Synthesis) { x.Text = string([]byte{0xff}) }, func(x *Synthesis) { x.Pitch = 13 },
		func(x *Synthesis) { x.Style = "user supplied prompt" }, func(x *Synthesis) { x.VoiceID = "../private" },
		func(x *Synthesis) { x.RequestID = "not-a-uuid" }, func(x *Synthesis) { x.Dialect = "unknown" },
	} {
		input := validSynthesis()
		mutate(&input)
		if _, err := provider.Synthesize(context.Background(), input, func([]byte) error { return nil }); !errors.Is(err, ErrInput) {
			t.Errorf("invalid request admitted: %v", err)
		}
	}
	if called {
		t.Fatal("invalid request reached paid provider")
	}
}

func TestProviderRequiresTerminalSuccessAndDoesNotLeakText(t *testing.T) {
	for _, sample := range []struct {
		body string
		want error
	}{
		{readyFrame + `{"event":"audio","audio":"AQI="}`, ErrIncomplete},
		{readyFrame + closedFrame, ErrIncomplete},
		{`{"event":"audio","audio":"AQI="}` + closedFrame, ErrIncomplete},
		{readyFrame + `{"event":"audio","audio":"AQ=="}` + closedFrame, ErrIncomplete},
		{readyFrame + `{"event":"audio","audio":"AQI="}{"event":"final","is_final":true,"reason":"CANCELLED"}`, ErrIncomplete},
		{readyFrame + `{"event":"audio","audio":"AQI="}{"event":"final","is_final":false,"reason":"TTS_STREAM_FINAL_REASON_CLOSED"}`, ErrIncomplete},
		{readyFrame + `{"event":"error","error":{"message":"PRIVATE_TEXT","code":"PRIVATE_TEXT"}}`, ErrProvider},
		{readyFrame + `{"event":"audio","audio":"not-base64"}`, ErrIncomplete},
	} {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, sample.body) }))
		provider, _ := NewProvider(server.URL, "synthetic-key", server.Client())
		_, err := provider.Synthesize(context.Background(), validSynthesis(), func([]byte) error { return nil })
		server.Close()
		if !errors.Is(err, sample.want) {
			t.Errorf("wanted %v, got %v", sample.want, err)
		}
		if err != nil && strings.Contains(err.Error(), "PRIVATE_TEXT") {
			t.Fatal("upstream text leaked")
		}
	}
}

func TestProviderCancellationAndConsumerFailureNeverRetry(t *testing.T) {
	calls := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		fmt.Fprintln(w, readyFrame+`{"event":"audio","audio":"AQI="}`)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	provider, _ := NewProvider(server.URL, "synthetic-key", server.Client())
	ctx, cancel := context.WithCancel(context.Background())
	_, err := provider.Synthesize(ctx, validSynthesis(), func([]byte) error { cancel(); return context.Canceled })
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("cancel was retried: %v %d", err, calls)
	}
}

func TestProviderDoesNotFollowRedirectWithCredentials(t *testing.T) {
	leaked := false
	target := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaked = true }))
	defer target.Close()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	provider, _ := NewProvider(server.URL, "synthetic-key", server.Client())
	_, err := provider.Synthesize(context.Background(), validSynthesis(), func([]byte) error { return nil })
	if !errors.Is(err, ErrProvider) || leaked {
		t.Fatal("provider redirect forwarded credentials")
	}
}

func TestOfficialVoiceIdentifiersKeepHyphensWithoutAdmittingPaths(t *testing.T) {
	for _, id := range []string{"multi_male_motivational-coach_v3_uranus_bigtts", "multi_male_michael-mouse_v3_uranus_bigtts", "multi_male_m191_v3_uranus_bigtts"} {
		input := validSynthesis()
		input.VoiceID = id
		voice := draftVoice()
		voice.ID = id
		if !input.Valid() || voice.Validate() != nil {
			t.Errorf("official identifier rejected: %s", id)
		}
	}
	for _, id := range []string{"", "../voice", "voice/name", "voice?key=value", "voice name", "声音", strings.Repeat("a", 129)} {
		input := validSynthesis()
		input.VoiceID = id
		voice := draftVoice()
		voice.ID = id
		if input.Valid() || voice.Validate() == nil {
			t.Errorf("unsafe identifier admitted: %q", id)
		}
	}
}

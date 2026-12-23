package provider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestAudioScriptRequest(t *testing.T) {
	phrases := []string{"海风很大，", "我把帽子按住了。"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model, Instructions, Input string
			Store                      *bool
			Thinking                   struct{ Type string }
			Reasoning                  json.RawMessage
			MaxOutputTokens            int `json:"max_output_tokens"`
			Text                       struct {
				Format struct {
					Strict bool
					Name   string
					Schema struct {
						Required   []string
						Properties map[string]struct {
							Type  string
							Items struct{ Type string }
						}
					}
				}
			}
		}
		if r.URL.Path != "/responses" || r.Header.Get("Authorization") != "Bearer synthetic" || json.NewDecoder(r.Body).Decode(&req) != nil ||
			req.Model != "pro" || req.Store == nil || *req.Store || req.Instructions != audioScriptInstructions || !req.Text.Format.Strict ||
			req.Text.Format.Name != "journal_audio_story" || !strings.Contains(req.Input, "帽子") || !strings.Contains(req.Input, `"mood":4`) || !strings.Contains(req.Input, "小何") {
			t.Error("invalid script request")
		}
		if req.Thinking.Type != "disabled" || req.Reasoning != nil || req.MaxOutputTokens != audioScriptOutput {
			t.Error("unexpected script reasoning mode or output budget")
		}
		schema := req.Text.Format.Schema
		for i, key := range []string{"arcs", "beats"} {
			prop := schema.Properties[key]
			if len(schema.Required) <= i || schema.Required[i] != key || prop.Type != "array" || prop.Items.Type != "string" {
				t.Errorf("missing planning field %q before scene expansion", key)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "model": "pro", "usage": map[string]int{"input_tokens": 10, "output_tokens": 30},
			"output": []any{map[string]any{"content": []any{map[string]string{"type": "output_text", "text": `{"arcs":[],"beats":["1-2 海边｜2 +按住 帽檐拍动"],"declined":false,"voice":"刘飞","delivery":"自然","scenes":[{"ambience":"海风","lines":[{"through":2,"rewrite":"","direction":"放慢","sound":"帽檐在风中拍动"}]}]}`}}}}})
	}))
	defer server.Close()
	c := New(Config{BaseURL: server.URL, APIKey: "synthetic", ProModel: "pro"}, nil)
	v, u, err := c.WriteAudioScript(context.Background(), AudioManuscript{Phrases: phrases, Narrators: []string{"刘飞", "小何"}, Paragraphs: []AudioParagraph{{Through: 2, Mood: 4}}})
	if err != nil || len(v.Scenes) != 1 || v.Scenes[0].Lines[0].Through != 2 || v.Scenes[0].Lines[0].Sound != "帽檐在风中拍动" || u.InputTokens != 10 || u.OutputText != "" || u.ConfigVersion != AudioScriptVersion {
		t.Fatal("bad script response")
	}
	if public, _ := json.Marshal(v); strings.Contains(string(public), "1-2 海边") {
		t.Error("private planning notes leaked into the script")
	}
	for _, bad := range [][]string{nil, {" "}, {strings.Repeat("声", 241)}, make([]string, AudioScriptMaxPhrases+1)} {
		if CheckAudioText(bad) == nil {
			t.Fatal("accepted invalid script material")
		}
	}
	if !errors.Is(CheckAudioText([]string{strings.Repeat("声", 241)}), ErrAudioTextTooLong) {
		t.Fatal("length not classified")
	}
}

func TestLiveAudioScript(t *testing.T) {
	if os.Getenv("JOURNAL_LIVE_AUDIO_STORY") != "1" {
		t.Skip("enable only for the isolated Journal project")
	}
	key, model := os.Getenv("JOURNAL_ARK_API_KEY"), os.Getenv("JOURNAL_ARK_PRO_MODEL_ID")
	if key == "" || model == "" {
		t.Fatal("missing isolated credentials")
	}
	c := New(Config{BaseURL: "https://ark.cn-beijing.volces.com/api/v3", APIKey: key, ProModel: model}, nil)
	script, u, err := c.WriteAudioScript(context.Background(), AudioManuscript{Narrators: []string{"刘飞", "小何"}, Phrases: []string{"在车站等车，", "一辆公交从我跟前开了过去。", "好险，差点把伞落下了！"}})
	if err != nil {
		t.Fatalf("script failed: %v", err)
	}
	if len(script.Scenes) == 0 {
		t.Fatal("no script")
	}
	last := 0
	for _, s := range script.Scenes {
		for _, l := range s.Lines {
			if l.Through <= last {
				t.Fatal("script moved backward")
			}
			last = l.Through
		}
	}
	if last != 3 {
		t.Fatal("incomplete response")
	}
	t.Logf("scenes=%d through=%d model=%s", len(script.Scenes), last, u.Model)
}

func TestStoryLengthSignalRetainsBillingAndNeverOverridesSafety(t *testing.T) {
	for _, tc := range []struct {
		body   string
		status int
		want   error
	}{
		{`{"status":"incomplete","incomplete_details":{"reason":"length"},"usage":{"output_tokens":256}}`, 200, ErrAudioTextTooLong},
		{`{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"usage":{"output_tokens":256}}`, 200, ErrAudioTextTooLong},
		{`{"status":"incomplete","incomplete_details":{"reason":"content_filter"},"usage":{"output_tokens":256}}`, 200, ErrRefusal},
		{`{"status":"incomplete","incomplete_details":{"reason":"length"},"output":[{"content":[{"type":"refusal"}]}],"usage":{"output_tokens":256}}`, 200, ErrRefusal},
		{`{"error":{"code":"context_length_exceeded"}}`, 400, ErrAudioTextTooLong},
		{`{"error":{"code":"context_length_exceeded"}}`, 429, providerStatus(429)},
		{`{"error":{"code":"context_length_exceeded"}}`, 403, providerStatus(403)},
		{`{"status":"completed","output":[{"content":[{"type":"output_text","text":"{"}]}],"usage":{"output_tokens":16000}}`, 200, ErrAudioTextTooLong},
		{`{"status":"completed","usage":{"output_tokens":16000}}`, 200, ErrAudioTextTooLong},
		{`{"error":{"code":"InputTextSensitiveContentDetected"}}`, 400, ErrRefusal},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		c := New(Config{BaseURL: s.URL, ProModel: "example"}, nil)
		_, u, err := c.WriteAudioScript(t.Context(), AudioManuscript{Phrases: []string{"关门。"}, Narrators: []string{"小何"}})
		s.Close()
		expectedTokens := int64(256)
		if strings.Contains(tc.body, "16000") {
			expectedTokens = 16000
		}
		if !errors.Is(err, tc.want) || tc.status == 200 && int64(u.OutputTokens) != expectedTokens {
			t.Fatalf("classification or usage lost %v", err)
		}
	}
}

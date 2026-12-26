package provider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestReadingGroupsKeepPhraseNumbersAndParagraphs(t *testing.T) {
	m := AudioManuscript{
		Phrases:    []string{"进门，", "转身，", "坐下，", "抬头。", "说完，", "等吧，", strings.Repeat("a", 36), strings.Repeat("书", 40), "晚安"},
		Paragraphs: []AudioParagraph{{Through: 5}, {Through: 9}},
	}
	groups, ends := m.readingGroups()
	if !slices.Equal(ends, []int{3, 4, 5, 6, 7, 8, 9}) || len(groups) != len(ends) {
		t.Fatalf("unexpected breath boundaries %v", ends)
	}
	n := 0
	for i, group := range groups {
		for _, part := range group {
			n++
			if part.Number != n || part.Text != m.Phrases[n-1] {
				t.Fatalf("lost phrase %d", n)
			}
		}
		if ends[i] != n {
			t.Fatalf("wrong endpoint for group %d", i)
		}
	}
}

func TestScriptSchemaOrdersTheCueBeforeTiming(t *testing.T) {
	data, err := json.Marshal(audioScriptSchema([]string{"刘飞"}))
	if err != nil {
		t.Fatal(err)
	}
	// A decoded map loses the order in which Ark sees the fields.
	tail := string(data)
	for _, key := range []string{"abridgements", "arcs", "beats", "scenes", "title", "ambience", "lines", "through", "action", "anchor", "sound", "direction", "alternateSound"} {
		var found bool
		_, tail, found = strings.Cut(tail, `"`+key+`":`)
		if !found {
			t.Fatalf("missing or out of order: %s", key)
		}
	}
}

func TestAudioScriptRequest(t *testing.T) {
	phrases := []string{"海风很大，", "我把帽子按住了。"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model, Instructions, Input string
			Store                      *bool
			Thinking, Reasoning        json.RawMessage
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
			req.Model != "deepseek-v4-1-flash-261214" || req.Store == nil || *req.Store || req.Instructions != audioScriptInstructions || !req.Text.Format.Strict ||
			req.Text.Format.Name != "journal_audio_story" || !strings.Contains(req.Input, `"lineEnds":[2]`) || !strings.Contains(req.Input, "帽子") || !strings.Contains(req.Input, `"mood":4`) || !strings.Contains(req.Input, "小何") {
			t.Error("invalid script request")
		}
		if req.Thinking != nil || req.Reasoning != nil || req.MaxOutputTokens != 32000 {
			t.Error("script must omit thinking and reasoning and keep the 32000-token output budget")
		}
		schema := req.Text.Format.Schema
		for i, key := range []string{"abridgements", "arcs", "beats"} {
			prop := schema.Properties[key]
			if len(schema.Required) <= i || schema.Required[i] != key || prop.Type != "array" || prop.Items.Type != "string" {
				t.Errorf("missing planning field %q before scene expansion", key)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "model": AudioScriptModel, "usage": map[string]int{"input_tokens": 10, "output_tokens": 30},
			"output": []any{map[string]any{"content": []any{map[string]string{"type": "output_text", "text": `{"abridgements":["仅供编剧的替代台词"],"arcs":[],"beats":["1-2 海边｜2 +按住 帽檐拍动"],"declined":false,"voice":"刘飞","delivery":"自然","scenes":[{"ambience":"海风","lines":[{"through":2,"rewrite":"","direction":"放慢","sound":"帽檐在风中拍动"}]}]}`}}}}})
	}))
	defer server.Close()
	c := New(Config{BaseURL: server.URL, APIKey: "synthetic", ProModel: "pro"}, nil)
	v, u, err := c.WriteAudioScript(context.Background(), AudioManuscript{Phrases: phrases, Narrators: []string{"刘飞", "小何"}, Paragraphs: []AudioParagraph{{Through: 2, Mood: 4}}})
	if err != nil || len(v.Scenes) != 1 || v.Scenes[0].Lines[0].Through != 2 || v.Scenes[0].Lines[0].Sound != "帽檐在风中拍动" || u.InputTokens != 10 || u.OutputText != "" || u.ConfigVersion != AudioScriptVersion {
		t.Fatal("bad script response")
	}
	if public, _ := json.Marshal(v); strings.Contains(string(public), "1-2 海边") || strings.Contains(string(public), "仅供编剧") {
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
	key := os.Getenv("JOURNAL_AUDIO_STORY_API_KEY")
	if key == "" {
		t.Fatal("missing isolated credentials")
	}
	c := New(Config{BaseURL: "https://ark.cn-beijing.volces.com/api/v3", APIKey: key}, nil)
	script, u, err := c.WriteAudioScript(context.Background(), AudioManuscript{Narrators: []string{"刘飞", "小何"}, Phrases: []string{"在车站等车，", "一辆公交从我跟前开了过去。", "好险，差点把伞落下了！"}})
	if err != nil {
		t.Fatalf("script failed: %v", err)
	}
	if u.Model != AudioScriptModel {
		t.Fatal("unexpected script model", u.Model)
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
	limit := strconv.Itoa(audioScriptOutput)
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
		{`{"status":"completed","output":[{"content":[{"type":"output_text","text":"{"}]}],"usage":{"output_tokens":` + limit + `}}`, 200, ErrAudioTextTooLong},
		{`{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"reasoning"}],"usage":{"output_tokens":` + limit + `}}`, 200, ErrAudioTextTooLong},
		{`{"status":"completed","usage":{"output_tokens":` + limit + `}}`, 200, ErrAudioTextTooLong},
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
		if strings.Contains(tc.body, limit) {
			expectedTokens = audioScriptOutput
		}
		if !errors.Is(err, tc.want) || tc.status == 200 && int64(u.OutputTokens) != expectedTokens {
			t.Fatalf("classification or usage lost %v", err)
		}
	}
}

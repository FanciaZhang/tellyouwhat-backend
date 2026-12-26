package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/journal/contracts"
	"github.com/tellyouwhat/backend/internal/promptconfig"
)

// One operator-authorized ordinary organization request. Never read a real
// journal or persist the provider envelope, policy, credentials or usage.
func TestLiveJournalInspiration(t *testing.T) {
	if os.Getenv("JOURNAL_INSPIRATION_LIVE_CHECK") != "1" {
		t.Skip("explicit synthetic provider acceptance only")
	}
	const body = "今天在阳台种下了三颗柠檬籽。把花盆搬到窗边，留给它们一整天的阳光。希望过些日子，能看到第一片叶子。"
	config := Config{
		BaseURL: os.Getenv("JOURNAL_ARK_BASE_URL"), APIKey: os.Getenv("JOURNAL_ARK_API_KEY"),
		DeepSeekAPIKey: os.Getenv("JOURNAL_AUDIO_STORY_API_KEY"),
		LiteModel:      promptconfig.JournalTextModel, ProModel: promptconfig.JournalTextModel,
	}
	if config.BaseURL == "" {
		config.BaseURL = "https://ark.cn-beijing.volces.com/api/v3"
	}
	if ArkKey(config.BaseURL, promptconfig.JournalTextModel, config.APIKey, config.DeepSeekAPIKey) == "" {
		t.Fatal("missing Journal credential for the configured endpoint")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	if path := os.Getenv("JOURNAL_ORGANIZE_POLICY_FILE"); path != "" {
		data, err := os.ReadFile(path)
		var revision promptconfig.Revision
		if err != nil || json.Unmarshal(data, &revision) != nil || revision.Policy.Validate("journal") != nil {
			t.Fatal("invalid Journal organization policy file")
		}
		revision.Policy.Journal.BindTextModel()
		ctx = promptconfig.WithRevision(ctx, revision)
	}
	var export *os.File
	if path := os.Getenv("JOURNAL_INSPIRATION_OUTPUT"); path != "" {
		if !filepath.IsAbs(path) || os.MkdirAll(filepath.Dir(path), 0700) != nil {
			t.Fatal("use an absolute output file in a writable directory")
		}
		// Check the destination before spending tokens. Never overwrite prior evidence.
		var err error
		export, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal("cannot create a new inspiration output file")
		}
		t.Cleanup(func() {
			if err := export.Close(); err != nil {
				t.Error("could not close inspiration output")
			}
			if t.Failed() && os.Remove(path) != nil {
				t.Error("could not clean up incomplete inspiration output")
			}
		})
	}
	client := New(config, &http.Client{Timeout: 75 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}})
	result, err := client.Organize(ctx, contracts.OrganizeRequest{
		RequestID: uuid.NewString(), ContractVersion: contracts.ContractVersion, ContentHash: strings.Repeat("0", 64),
		Body: body, ExistingTags: []string{}, RejectedTagNames: []string{}, Books: []contracts.BookContext{},
	}, false)
	if err != nil {
		t.Fatalf("synthetic organization failed (%T)", err)
	}
	if result.Model != promptconfig.JournalTextModel || result.InputTokens <= 0 || result.OutputTokens <= 0 {
		t.Fatal("expected the current Journal text model and positive billed input and output usage")
	}
	i := result.Value.Inspiration
	if i == nil || !reflect.DeepEqual(i, i.ForBody([]string{body}, result.Value.Tags)) ||
		!slices.ContainsFunc(i.Followups, func(f contracts.InspirationFollowup) bool {
			q := f.Question
			return (strings.HasSuffix(q, "？") || strings.HasSuffix(q, "?")) &&
				(strings.Contains(q, "柠檬") || strings.Contains(q, "种子") || strings.Contains(q, "种下") ||
					strings.Contains(q, "花盆") || strings.Contains(q, "幼苗"))
		}) {
		t.Fatal("no usable grounded follow-up for the lemon seeds in the curated result")
	}
	if export != nil && json.NewEncoder(export).Encode(i) != nil {
		t.Fatal("could not export validated inspiration")
	}
	t.Logf("synthetic inspiration passed, billed input/output tokens %d/%d", result.InputTokens, result.OutputTokens)
}

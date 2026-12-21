package voice

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/costcontrol"
)

type voiceBudgetStore struct {
	attempt costcontrol.Attempt
	actual  int64
	known   bool
	deny    error
}

func (store *voiceBudgetStore) Reserve(_ context.Context, attempt costcontrol.Attempt, _ costcontrol.Limits) error {
	store.attempt = attempt
	return store.deny
}

func (store *voiceBudgetStore) Settle(_ context.Context, _ string, actual int64, known bool, _ time.Time) error {
	store.actual, store.known = actual, known
	return nil
}

func voiceCostController(t *testing.T, store costcontrol.Store) *costcontrol.Controller {
	t.Helper()
	controller, err := costcontrol.New(store, costcontrol.Limits{
		MonthlyBudgetNanos: 1_000_000_000, MaxConcurrent: 2, LeaseDuration: time.Minute,
	}, func() time.Time { return time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC) })
	if err != nil {
		t.Fatal(err)
	}
	return controller
}

type rewriteStub struct {
	calls  int
	result RewriteResult
	err    error
}

func (stub *rewriteStub) Rewrite(context.Context, Snapshot, int) (RewriteResult, error) {
	stub.calls++
	return stub.result, stub.err
}

func TestBudgetedRewriteSettlesMeteredFailureAndBlocksBeforeProvider(t *testing.T) {
	store := &voiceBudgetStore{}
	price := costcontrol.TokenPrice{InputNanosPerMillionTokens: 1_000_000_000, OutputNanosPerMillionTokens: 2_000_000_000}
	next := &rewriteStub{result: RewriteResult{InputTokens: 10, OutputTokens: 90000}, err: ErrInvalid}
	rewriter := NewBudgetedRewriter(next, voiceCostController(t, store), "journal", price)
	snapshot := Snapshot{Revision: 1, Blocks: []Block{{ID: uuid.NewString(), Text: "正文"}}, Transcript: "口述"}
	if _, err := rewriter.Rewrite(context.Background(), snapshot, 1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("rewrite error = %v", err)
	}
	wantActual, _ := price.Cost(10, 90000)
	if next.calls != 1 || store.attempt.Operation != "journal.voice.rewrite" || !store.known || store.actual != wantActual || store.actual <= store.attempt.ReservedNanos {
		t.Fatalf("calls=%d attempt=%+v actual=%d known=%v", next.calls, store.attempt, store.actual, store.known)
	}
	store.deny = costcontrol.ErrBudgetExceeded
	if _, err := rewriter.Rewrite(context.Background(), snapshot, 1); !errors.Is(err, costcontrol.ErrBudgetExceeded) {
		t.Fatalf("budget error = %v", err)
	}
	if next.calls != 1 {
		t.Fatal("rewrite provider was called after budget rejection")
	}
}

type speechStub struct {
	opens int
	conn  *speechConnectionStub
	err   error
}

func (stub *speechStub) Open(context.Context, []string) (SpeechConnection, error) {
	stub.opens++
	return stub.conn, stub.err
}

type speechConnectionStub struct {
	sends, closes, bytes, finals int
	sendError                    error
	receiveError                 error
}

func (stub *speechConnectionStub) Send(pcm []byte, final bool) error {
	stub.sends++
	if stub.sendError != nil {
		return stub.sendError
	}
	stub.bytes += len(pcm)
	if final {
		stub.finals++
	}
	return nil
}
func (stub *speechConnectionStub) Receive() (Transcript, error) {
	return Transcript{}, stub.receiveError
}
func (stub *speechConnectionStub) Close() error { stub.closes++; return nil }

func TestBudgetedSpeechReservesSegmentAndSettlesSentDuration(t *testing.T) {
	store := &voiceBudgetStore{}
	price := costcontrol.DurationPrice{NanosPerHour: 3_600_000_000}
	next := &speechStub{conn: &speechConnectionStub{}}
	speech := NewBudgetedSpeech(next, voiceCostController(t, store), "journal", price)
	connection, err := speech.Open(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	wantReserved, _ := price.Cost(MaxSegmentBytes / 32)
	if store.attempt.ReservedNanos != wantReserved || store.attempt.Operation != "journal.voice.speech" {
		t.Fatalf("attempt=%+v", store.attempt)
	}
	if err := connection.Send(make([]byte, 32_000), true); err != nil {
		t.Fatal(err)
	}
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	wantActual, _ := price.Cost(1_000)
	if next.opens != 1 || next.conn.sends != 1 || next.conn.closes != 1 || !store.known || store.actual != wantActual {
		t.Fatalf("opens=%d sends=%d closes=%d actual=%d known=%v", next.opens, next.conn.sends, next.conn.closes, store.actual, store.known)
	}
	if err := connection.Close(); err != nil || next.conn.closes != 1 {
		t.Fatal("speech connection close was not idempotent")
	}

	store.deny = costcontrol.ErrBudgetExceeded
	if _, err := speech.Open(context.Background(), nil); !errors.Is(err, costcontrol.ErrBudgetExceeded) {
		t.Fatalf("budget error = %v", err)
	}
	if next.opens != 1 {
		t.Fatal("speech provider was opened after budget rejection")
	}
}

type continuousSpeechCostStore struct {
	*costcontrol.MemoryStore
	mu            sync.Mutex
	operations    map[string]string
	sequence      []string
	speechActuals []int64
	failSettle    bool
}

func (s *continuousSpeechCostStore) Reserve(ctx context.Context, attempt costcontrol.Attempt, limits costcontrol.Limits) error {
	if err := s.MemoryStore.Reserve(ctx, attempt, limits); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.operations[attempt.ID] = attempt.Meter
	s.sequence = append(s.sequence, "reserve:"+attempt.Meter)
	return nil
}

func (s *continuousSpeechCostStore) Settle(ctx context.Context, id string, actual int64, known bool, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failSettle {
		s.failSettle = false
		return errors.New("test_settlement_unavailable")
	}
	if err := s.MemoryStore.Settle(ctx, id, actual, known, now); err != nil {
		return err
	}
	meter := s.operations[id]
	s.sequence = append(s.sequence, "settle:"+meter)
	if meter == "speech" {
		s.speechActuals = append(s.speechActuals, actual)
	}
	return nil
}

func continuousSpeechBudget(t *testing.T, limit int64) (*costcontrol.Controller, *continuousSpeechCostStore) {
	t.Helper()
	store := &continuousSpeechCostStore{MemoryStore: costcontrol.NewMemoryStore(), operations: map[string]string{}}
	controller, err := costcontrol.New(store, costcontrol.Limits{MonthlyBudgetNanos: limit, MaxConcurrent: 2, LeaseDuration: 15 * time.Minute}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return controller, store
}

func TestContinuousSpeechRollsBudgetWhileKeepingOneProviderAndConcurrentRewrite(t *testing.T) {
	controller, store := continuousSpeechBudget(t, 1_000_000_000)
	ai, err := controller.Reserve(context.Background(), "journal", "rewrite", "ark", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer ai.Settle(context.Background(), 1, true)
	provider := &speechStub{conn: &speechConnectionStub{}}
	c, err := NewBudgetedSpeech(provider, controller, "journal", costcontrol.DurationPrice{NanosPerHour: 3_600_000_000}).Open(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for i := 0; i < 305; i++ {
		if err := c.Send(make([]byte, 6400), false); err != nil {
			t.Fatalf("packet %d: rolling lease exceeded two live attempts: %v", i, err)
		}
	}
	if err := c.Send(nil, true); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if provider.opens != 1 || provider.conn.closes != 1 || provider.conn.bytes != 61*32000 || provider.conn.finals != 1 {
		t.Fatalf("provider was split or lost audio: %+v", provider.conn)
	}
	var total int64
	for _, cost := range store.speechActuals {
		total += cost
	}
	if len(store.speechActuals) != 5 || total != 61_000_000 {
		t.Fatalf("rolling cost mismatch: %v total=%d", store.speechActuals, total)
	}
	for i, event := range store.sequence {
		if event == "reserve:speech" && i > 1 && store.sequence[i-1] != "settle:speech" {
			t.Fatal("reserved overlap while a rewrite already holds the second slot", store.sequence)
		}
	}
	// The ASR lease is gone; the still-live rewrite leaves room for another job.
	probe, err := controller.Reserve(context.Background(), "journal", "probe", "ark", 1)
	if err != nil {
		t.Fatal("close leaked a live ASR budget lease", err)
	}
	probe.Settle(context.Background(), 1, true)
}

func TestContinuousSpeechBudgetRejectionStopsBeforeUncoveredAudio(t *testing.T) {
	controller, store := continuousSpeechBudget(t, 20_000_000)
	provider := &speechStub{conn: &speechConnectionStub{}}
	c, err := NewBudgetedSpeech(provider, controller, "journal", costcontrol.DurationPrice{NanosPerHour: 3_600_000_000}).Open(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Send(make([]byte, MaxSegmentBytes), false); err != nil {
		t.Fatal(err)
	}
	if err := c.Send(make([]byte, 6400), false); !errors.Is(err, costcontrol.ErrBudgetExceeded) {
		t.Fatal("uncovered next window was accepted", err)
	}
	if err := c.Send(nil, true); !errors.Is(err, costcontrol.ErrBudgetExceeded) {
		t.Fatal("failed budget connection resumed", err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if provider.conn.bytes != MaxSegmentBytes || provider.conn.sends != 1 || len(store.speechActuals) != 1 || store.speechActuals[0] != 15_000_000 {
		t.Fatal("uncovered audio sent or completed window double charged")
	}
}

func TestContinuousSpeechSettlementFailureDoesNotOpenAnotherLease(t *testing.T) {
	controller, store := continuousSpeechBudget(t, 1_000_000_000)
	provider := &speechStub{conn: &speechConnectionStub{}}
	c, err := NewBudgetedSpeech(provider, controller, "journal", costcontrol.DurationPrice{NanosPerHour: 3_600_000_000}).Open(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Send(make([]byte, MaxSegmentBytes), false); err != nil {
		t.Fatal(err)
	}
	store.failSettle = true
	if err := c.Send(make([]byte, 6400), false); err == nil {
		t.Fatal("sent audio after failed settlement")
	}
	if provider.conn.bytes != MaxSegmentBytes || len(store.sequence) != 1 {
		t.Fatal("provider or lease advanced after a storage error")
	}
	if err := c.Close(); err != nil || len(store.speechActuals) != 1 {
		t.Fatal("close did not retry settlement safely", err)
	}
}

func TestContinuousSpeechFinalAtBudgetBoundaryDoesNotReserveAnEmptyWindow(t *testing.T) {
	controller, store := continuousSpeechBudget(t, 15_000_000)
	provider := &speechStub{conn: &speechConnectionStub{}}
	c, err := NewBudgetedSpeech(provider, controller, "journal", costcontrol.DurationPrice{NanosPerHour: 3_600_000_000}).Open(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Send(make([]byte, MaxSegmentBytes), false); err != nil {
		t.Fatal(err)
	}
	if err := c.Send(nil, true); err != nil {
		t.Fatal("empty final required a needless extra reservation", err)
	}
	if err := c.Send([]byte{0, 0}, false); !errors.Is(err, ErrInvalid) {
		t.Fatal("accepted input after final")
	}
	if err := c.Close(); err != nil || len(store.speechActuals) != 1 || provider.conn.finals != 1 {
		t.Fatal(err)
	}
}

func TestContinuousSpeechReceiveFailureStopsFurtherProviderInput(t *testing.T) {
	store := &voiceBudgetStore{}
	failure := errors.New("test_provider_receive_failed")
	provider := &speechStub{conn: &speechConnectionStub{receiveError: failure}}
	c, err := NewBudgetedSpeech(provider, voiceCostController(t, store), "journal", costcontrol.DurationPrice{NanosPerHour: 3_600_000_000}).Open(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Send(make([]byte, 6400), false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Receive(); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if err := c.Send(make([]byte, 6400), false); !errors.Is(err, failure) {
		t.Fatal("input continued after provider failed", err)
	}
	if err := c.Close(); err != nil || store.known || provider.conn.bytes != 6400 {
		t.Fatal("failed provider audio was undercharged as known usage or continued", err)
	}
}

func TestArkRewriterRetainsUsageWhenStructuredResultIsInvalid(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"completed","usage":{"input_tokens":11,"output_tokens":22},"output":[{"content":[{"type":"output_text","text":"{}"}]}]}`))
	}))
	defer server.Close()
	snapshot := Snapshot{Revision: 1, Blocks: []Block{{ID: uuid.NewString(), Text: "正文"}}}
	result, err := (ArkRewriter{BaseURL: server.URL, APIKey: "secret", Model: "model", HTTP: server.Client()}).Rewrite(context.Background(), snapshot, 1)
	if err == nil || result.InputTokens != 11 || result.OutputTokens != 22 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestRewriteReservesProjectCostWithoutCappingProviderOutput(t *testing.T) {
	for _, mode := range []string{"live", "bounded", "narrative", "dialogue"} {
		t.Run(mode, func(t *testing.T) {
			store := &voiceBudgetStore{}
			price := costcontrol.TokenPrice{InputNanosPerMillionTokens: 1_000_000_000, OutputNanosPerMillionTokens: 2_000_000_000}
			minimum := make(chan int64, 1)
			var responseBlockID, responseSourceID string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var wire struct {
					Input, Instructions string
					MaxOutput           json.RawMessage `json:"max_output_tokens"`
				}
				if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				if wire.MaxOutput != nil {
					t.Error("unexpected provider output cap")
				}
				cost, err := price.Cost(len(wire.Input)+len(wire.Instructions), 0)
				if err != nil {
					t.Error(err)
				}
				minimum <- cost
				if mode == "narrative" {
					text := `{"baseRevision":1,"transcriptRevision":1,"patches":[],"passages":[{"blockID":"` + responseBlockID + `","paragraphIndex":0,"sourceIDs":["` + responseSourceID + `"]}],"questions":[],"emotions":[],"overallEmotion":"calm"}`
					encoded, _ := json.Marshal(text)
					_, _ = w.Write([]byte(`{"status":"completed","usage":{"input_tokens":1,"output_tokens":1},"output":[{"content":[{"type":"output_text","text":` + string(encoded) + `}]}]}`))
					return
				}
				if mode == "dialogue" {
					text := `{"baseRevision":1,"transcriptRevision":1,"patches":[],"passages":[{"blockID":"` + responseBlockID + `","paragraphIndex":0,"sourceIDs":["` + responseSourceID + `"]}],"questions":["请确认对话放置位置。"],"emotions":[],"overallEmotion":"calm"}`
					encoded, _ := json.Marshal(text)
					_, _ = w.Write([]byte(`{"status":"completed","usage":{"input_tokens":1,"output_tokens":1},"output":[{"content":[{"type":"output_text","text":` + string(encoded) + `}]}]}`))
					return
				}
				_, _ = w.Write([]byte(`{"status":"completed","usage":{"input_tokens":1,"output_tokens":1},"output":[{"content":[{"type":"output_text","text":"{\"baseRevision\":1,\"transcriptRevision\":1,\"patches\":[],\"questions\":[\"请确认发言人物。\"]}"}]}]}`))
			}))
			defer server.Close()
			s := Snapshot{Revision: 1, WritingStyle: StyleDocumentary, Blocks: []Block{{ID: uuid.NewString(), Text: "已有手记"}}, Transcript: "今天出门了。"}
			if mode == "bounded" {
				s = longEditorialFixture()
				s.Revision = 1
			} else if mode != "live" {
				r := recordingContextFixture(t)
				r.Mode = mode
				s.Transcript = r.Analysis.Text
				s.RecordingContext = &r
				responseSourceID = r.Analysis.Utterances[0].ID
			}
			responseBlockID = s.Blocks[0].ID
			client := ArkRewriter{BaseURL: server.URL, APIKey: "test", Model: "test", HTTP: server.Client()}
			_, err := NewBudgetedRewriter(client, voiceCostController(t, store), "journal", price).Rewrite(context.Background(), s, 1)
			if err != nil {
				t.Fatal(err)
			}
			prepared, err := PrepareRewrite(t.Context(), s, 1, "")
			if err != nil || prepared.EstimatedOutputTokens <= 0 {
				t.Fatalf("missing project cost estimate: %v", err)
			}
			output, _ := price.Cost(0, prepared.EstimatedOutputTokens)
			if needed := <-minimum + output; store.attempt.ReservedNanos < needed {
				t.Fatalf("reserved %d does not cover wire text and estimated output %d", store.attempt.ReservedNanos, needed)
			}
		})
	}
}

var _ Rewriter = (*rewriteStub)(nil)
var _ Speech = (*speechStub)(nil)

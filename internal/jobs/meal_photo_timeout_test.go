package jobs

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tellyouwhat/backend/internal/attestation"
	"github.com/tellyouwhat/backend/internal/contracts"
	"github.com/tellyouwhat/backend/internal/provider/ark"
	"github.com/tellyouwhat/backend/internal/quota"
)

type slowPhotoTransport struct{}

func (slowPhotoTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	select {
	case <-r.Context().Done():
		return nil, r.Context().Err()
	case <-time.After(4 * time.Minute):
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"status":"completed","output_text":"{\"foods\":[]}"}`))}, nil
	}
}

func TestWorkerCompletesSlowMealPhotoInOneAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		service := NewService(store, time.Now)
		principal := attestation.Principal{KeyID: "key", DeviceID: "device"}
		req := jobRequest()
		req.Operation = contracts.OperationMealPhotoCapture
		req.PromptVersion = "meal-photo-v5"
		req.Prompt = "identify food"
		req.ResponseSchema = []byte(`{"type":"object","properties":{"foods":{"type":"array","items":{"type":"string"}}},"required":["foods"],"additionalProperties":false}`)
		req.ExecutionPolicy = &contracts.ExecutionPolicy{Version: "saved", Endpoint: "fixture", TimeoutSeconds: 180}
		ctx := t.Context()
		job, err := service.Enqueue(ctx, principal, req, "photo-digest")
		if err != nil {
			t.Fatal(err)
		}
		budget := quota.NewMemoryLimiter(quota.Limits{})
		prepayJob(t, budget, job)
		client := ark.New(ark.Config{BaseURL: "https://ark.test", APIKey: "fixture"}, &http.Client{Transport: slowPhotoTransport{}}, nil)
		worker := NewWorker(store, client, budget)
		if err := worker.Process(ctx, job.ID); err != nil {
			t.Fatalf("worker failed after %v: %v", time.Since(job.CreatedAt), err)
		}
		done, err := service.Get(ctx, principal, job.ID)
		if err != nil || done.Status != StatusSucceeded || done.AttemptCount != 1 || done.Result != `{"foods":[]}` {
			t.Fatalf("status=%s attempts=%d err=%v", done.Status, done.AttemptCount, err)
		}
	})
}

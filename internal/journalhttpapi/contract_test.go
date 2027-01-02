package journalhttpapi

import (
	"context"
	"testing"
)

func TestEmbeddedContractIsValidAndEveryOperationIsNamed(t *testing.T) {
	t.Parallel()

	document, err := GetSwagger()
	if err != nil {
		t.Fatalf("parse embedded OpenAPI contract: %v", err)
	}
	if err := document.Validate(context.Background()); err != nil {
		t.Fatalf("validate embedded OpenAPI contract: %v", err)
	}

	const expectedOperationCount = 33
	operationIDs := make(map[string]struct{}, expectedOperationCount)
	operationCount := 0
	for path, item := range document.Paths.Map() {
		for method, operation := range item.Operations() {
			operationCount++
			if operation.OperationID == "" {
				t.Fatalf("%s %s has no operationId", method, path)
			}
			if _, exists := operationIDs[operation.OperationID]; exists {
				t.Fatalf("duplicate operationId %q", operation.OperationID)
			}
			operationIDs[operation.OperationID] = struct{}{}
		}
	}
	if operationCount != expectedOperationCount {
		t.Fatalf("operation count = %d, want %d", operationCount, expectedOperationCount)
	}
}

func TestVoiceManuscriptEventsContract(t *testing.T) {
	doc, err := GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	item := doc.Paths.Find("/v1/journal/voice/manuscripts/{taskID}/events")
	if item == nil || item.Get == nil || item.Get.OperationID != "StreamJournalVoiceManuscript" {
		t.Fatal("missing manuscript event stream")
	}
	response := item.Get.Responses.Status(200)
	if response == nil || response.Value == nil || response.Value.Content["text/event-stream"] == nil {
		t.Fatal("expected a server-sent event stream")
	}
}

func TestAudioStoryRecordingRequiresCueArray(t *testing.T) {
	doc, err := GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	schema := doc.Components.Schemas["AudioStoryRecording"].Value
	recording := map[string]any{"audio": "bXAz", "durationMS": float64(1200)}
	if err := schema.VisitJSON(recording); err == nil {
		t.Fatal("missing cues accepted")
	}
	recording["cues"] = nil
	if err := schema.VisitJSON(recording); err == nil {
		t.Fatal("null cues accepted")
	}
	recording["cues"] = []any{}
	if err := schema.VisitJSON(recording); err != nil {
		t.Fatalf("playable recording without timing rejected: %v", err)
	}
	recording["cues"] = []any{map[string]any{"phrase": float64(0), "startMS": float64(75)}}
	if err := schema.VisitJSON(recording); err != nil {
		t.Fatalf("timed recording rejected: %v", err)
	}
}

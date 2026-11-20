package voice

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

const (
	timelineInstruction = "把今天的行程整理成时间线。"
	timelineMorning     = "上午去了公园"
	timelineAfternoon   = "下午去了书店"
	timelineNarration   = timelineMorning + "，" + timelineAfternoon + "。"
)

func timelineCommandSnapshot(mixed bool) Snapshot {
	source := SourceUtterance{ID: uuid.NewString(), Text: timelineInstruction}
	s := Snapshot{
		Blocks:   []Block{{ID: uuid.NewString(), Text: "另写的私人段落", Style: "body"}},
		Revision: 2, DictationMode: true, PendingUtterances: []SourceUtterance{source},
	}
	if mixed {
		s.PendingUtterances[0].Text = timelineNarration + timelineInstruction
	} else {
		for _, quote := range []string{timelineMorning + "。", timelineAfternoon + "。"} {
			id := uuid.NewString()
			s.KnownSourceIDs = append(s.KnownSourceIDs, id)
			s.TimelineSourceContext = append(s.TimelineSourceContext, TableSource{SourceID: id, Anchor: TextAnchor{Quote: quote}})
		}
	}
	return s
}

func timelineCommandEvents(mixed bool) []compactTimelineEvent {
	events := []compactTimelineEvent{
		{Title: "去公园", Source: 1, Quote: timelineMorning, TimeExpression: "上午", Precision: "period", Period: "morning", Intent: "experience"},
		{Title: "去书店", Source: 2, Quote: timelineAfternoon, TimeExpression: "下午", Precision: "period", Period: "afternoon", Intent: "experience"},
	}
	if mixed {
		events[1].Source = 1
	}
	return events
}

func timelineCommandResponse(events []compactTimelineEvent, questions []string) string {
	encoded, _ := json.Marshal(map[string]any{"title": "一天的行程", "events": events, "questions": questions})
	return string(encoded)
}

func TestCompactTimelineExpandsTheSharedWireFormat(t *testing.T) {
	for _, mode := range []string{"previous turns", "facts first", "instruction first"} {
		t.Run(mode, func(t *testing.T) {
			s := timelineCommandSnapshot(mode != "previous turns")
			if mode == "instruction first" {
				s.PendingUtterances[0].Text = timelineInstruction + timelineNarration
			}
			raw := timelineCommandResponse(timelineCommandEvents(mode != "previous turns"), []string{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				body, err := io.ReadAll(req.Body)
				if err != nil || !strings.Contains(string(body), "journal_timeline_command_v1") ||
					strings.Contains(string(body), "journal_voice_incremental_") ||
					strings.Contains(string(body), "另写的私人段落") || len(body) > 6000 {
					t.Errorf("unexpected compact timeline body: bytes=%d, read=%v", len(body), err)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "output": []any{
					map[string]any{"content": []any{map[string]string{"type": "output_text", "text": raw}}},
				}})
			}))
			defer server.Close()
			result, err := (ArkRewriter{BaseURL: server.URL, APIKey: "fixture", Model: "fixture", HTTP: server.Client()}).Rewrite(t.Context(), s, 17)
			if err != nil {
				t.Fatalf("real response parser rejected a valid timeline: %s, %v", result.Diagnostics.Stage, err)
			}
			r := result.Revision
			if len(r.TimelineCreations) != 1 || r.BaseRevision != s.Revision || r.TranscriptRevision != 17 ||
				!slices.Equal(r.ConsumedSourceIDs, []string{s.PendingUtterances[0].ID}) || len(r.SourcePartitions) != 1 {
				t.Fatal("missing timeline or revision metadata")
			}
			c := r.TimelineCreations[0]
			p := r.SourcePartitions[0]
			if !validID(c.ID) || !validID(c.BlockID) || !validID(c.TimelineID) || c.Instruction != timelineInstruction ||
				c.AfterID == nil || *c.AfterID != s.Blocks[0].ID || len(c.Events) != 2 {
				t.Fatal("invalid proposal identities, placement or events")
			}
			var whole string
			for _, part := range p.Segments {
				whole += part.Text
			}
			if whole != s.PendingUtterances[0].Text {
				t.Fatal("the partition altered the user's original words")
			}
			if mode == "previous turns" {
				if len(p.Segments) != 1 || p.Segments[0].Role != "instruction" ||
					c.Events[0].Sources[0] != s.TimelineSourceContext[0] || c.Events[1].Sources[0] != s.TimelineSourceContext[1] {
					t.Fatal("historical speech was rewritten or consumed again")
				}
			} else {
				index := 0
				if mode == "instruction first" {
					index = 1
				}
				if len(p.Segments) != 2 || p.Segments[index].Text != timelineNarration || p.Segments[index].Role != "content" ||
					p.Segments[1-index].Role != "instruction" || c.Events[1].Sources[0].SourceID != p.SourceID ||
					c.Events[1].Sources[0].Anchor.Quote != timelineAfternoon {
					t.Fatal("facts were confused with the creation request")
				}
			}
			wire, _ := json.Marshal(r)
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(wire, &fields); err != nil {
				t.Fatal(err)
			}
			for _, field := range []string{"formatCommands", "paragraphCommands", "timelineEdits", "tableCreations", "journeyCreations"} {
				if string(fields[field]) != "[]" {
					t.Fatalf("wire must carry an empty %s", field)
				}
			}
		})
	}
}

func TestCompactTimelineRejectsUngroundedSourcesTimesAndOrdering(t *testing.T) {
	s := timelineCommandSnapshot(true)
	request := timelineCommand(s)
	if request == nil {
		t.Fatal("missing mixed timeline request")
	}
	self := 1
	for label, change := range map[string]func(*compactTimelineEvent){
		"unknown source":    func(event *compactTimelineEvent) { event.Source = 2 },
		"instruction quote": func(event *compactTimelineEvent) { event.Quote, event.TimeExpression = timelineInstruction, "" },
		"invented time":     func(event *compactTimelineEvent) { event.TimeExpression = "晚上" },
		"cycle":             func(event *compactTimelineEvent) { event.After = &self },
	} {
		t.Run(label, func(t *testing.T) {
			events := timelineCommandEvents(true)
			change(&events[0])
			if _, err := request.expand(timelineCommandResponse(events, []string{}), s, 1); err == nil {
				t.Fatal("invalid proposal was accepted")
			}
		})
	}
	r, err := request.expand(timelineCommandResponse([]compactTimelineEvent{}, []string{"要整理哪一天的行程？"}), s, 1)
	if err != nil || len(r.Questions) != 1 || len(r.TimelineCreations) != 0 {
		t.Fatalf("clarification should preserve the original instead of creating a timeline: %v", err)
	}
}

func TestCompactTimelineLeavesOtherRequestsOnTheGeneralPath(t *testing.T) {
	for _, text := range []string{
		"把图书馆活动改到上午10点。", "请把时间线里的公园去掉。", "把这些整理成表格和时间线。",
		"她说：“请把这些整理成时间线。”", "请把这段改成标题。把这些整理成时间线。",
	} {
		s := timelineCommandSnapshot(false)
		s.PendingUtterances[0].Text = text
		prepared, err := PrepareRewrite(context.Background(), s, 1, "fixture")
		if err != nil || prepared.timeline != nil || !strings.Contains(string(prepared.Body), "journal_voice_incremental_") {
			t.Fatalf("a different operation was intercepted: %q, %v", text, err)
		}
	}
}

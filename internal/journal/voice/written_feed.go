package voice

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
)

// A subscription is a read-only observer. The worker owns both the provider
// request and the bounded replay window. Other replicas use encrypted snapshots.
type WrittenFeeds struct {
	active sync.Map
	once   sync.Once
	wake   chan struct{}
}

// Coalesce local submissions. The periodic database scan still covers restarts
// and work submitted to a different replica.
func (f *WrittenFeeds) ready() chan struct{} {
	if f == nil {
		return nil
	}
	f.once.Do(func() { f.wake = make(chan struct{}, 2) })
	return f.wake
}

type WrittenUpdate struct {
	Seq  int
	Kind string
	Data []byte
}
type writtenFeed struct {
	sync.Mutex
	cancel  context.CancelFunc
	changed chan struct{}
	events  []WrittenUpdate
	seq     int
	latest  *WrittenResult
}

func (s *OrganizationService) WrittenUpdates(owner, id string, after int) ([]WrittenUpdate, <-chan struct{}) {
	if s.Feeds == nil {
		return nil, nil
	}
	value, ok := s.Feeds.active.Load([2]string{owner, id})
	if !ok {
		return nil, nil
	}
	f := value.(*writtenFeed)
	f.Lock()
	defer f.Unlock()
	if f.latest != nil && after < f.seq && (len(f.events) == 0 || after+1 < f.events[0].Seq) {
		data, _ := json.Marshal(f.latest)
		return []WrittenUpdate{{f.seq, "snapshot", data}}, f.changed
	}
	for i, e := range f.events {
		if e.Seq > after {
			return slices.Clone(f.events[i:]), f.changed
		}
	}
	return nil, f.changed
}
func (f *writtenFeed) emit(kind string, data any) {
	payload, _ := json.Marshal(data)
	f.seq++
	f.events = append(f.events, WrittenUpdate{f.seq, kind, payload})
	if len(f.events) > 128 {
		f.events = slices.Delete(f.events, 0, len(f.events)-128)
	}
}
func (f *writtenFeed) publish(next *WrittenResult) int {
	f.Lock()
	defer f.Unlock()
	prev := f.latest
	if prev == nil {
		prev = &WrittenResult{}
	}
	seq := f.seq
	if next.Mode == "proofread" {
		blocks := slices.Clone(next.Checked)
		if next.ActiveBlock != 0 {
			blocks = append(blocks, next.ActiveBlock)
		}
		for _, b := range blocks[len(prev.Checked):] {
			if b != prev.ActiveBlock {
				f.emit("proof.block", b)
			}
			for _, e := range next.Edits[len(prev.Edits):] {
				if e.Block == b {
					f.emit("proof.edit", e)
				}
			}
			if next.ActiveBlock != b {
				f.emit("proof.end", b)
			}
		}
	} else {
		if next.Direction != "" && next.Direction != prev.Direction {
			f.emit("rewrite.note", next.Direction)
		}
		for i, p := range next.Paragraphs {
			var old WrittenParagraph
			if i < len(prev.Paragraphs) {
				old = prev.Paragraphs[i]
			}
			if old.Closed {
				continue
			}
			if p.Note != "" && old.Note != p.Note {
				f.emit("rewrite.note", p.Note)
			}
			if len(p.Text) > len(old.Text) && strings.HasPrefix(p.Text, old.Text) {
				f.emit("rewrite.delta", map[string]any{"id": p.ID, "group": p.Group, "from": p.From, "offset": len(old.Text), "text": p.Text[len(old.Text):], "note": p.Note})
			}
			if p.Closed {
				f.emit("rewrite.paragraph", p)
			}
		}
		if next.Summary != "" && next.Summary != prev.Summary {
			note := next.Summary
			if i := strings.IndexAny(note, "。！？!?"); i >= 0 {
				note = note[:i]
			}
			// Keep a whole clause in the two-line footer. The complete
			// explanation remains available in the comparison.
			if chars := []rune(note); len(chars) > 36 {
				note = string(chars[:36])
				if i := strings.LastIndexAny(note, "，；,;"); i > 0 {
					note = note[:i]
				} else {
					note += "…"
				}
			}
			if note = writtenString(note, 64); note != "" {
				f.emit("rewrite.note", note)
			}
		}
	}
	f.latest = next
	if f.seq != seq {
		close(f.changed)
		f.changed = make(chan struct{})
	}
	return f.seq
}

func (s *OrganizationService) attachWritten(ctx context.Context, job *OrganizationJob, work *Snapshot, stop context.CancelFunc) func() {
	key := [2]string{job.OwnerID, job.ID}
	feed := &writtenFeed{cancel: stop, changed: make(chan struct{}), seq: job.Progress.Sequence, latest: job.Progress.Written}
	if s.Feeds != nil {
		s.Feeds.active.Store(key, feed)
	}
	var last time.Time
	work.publishWritten = func(result *WrittenResult) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if prev := feed.latest; prev != nil && (len(prev.Checked) > len(result.Checked) || len(prev.Edits) > len(result.Edits) || len(prev.Paragraphs) > len(result.Paragraphs)) {
			return nil
		}
		seq := feed.publish(result)
		if seq == job.Progress.Sequence {
			return nil
		}
		job.Progress.Written = result
		job.Progress.Sequence = seq
		if time.Since(last) < 600*time.Millisecond {
			return nil
		}
		last = time.Now()
		// Compare and swap against the running lease without changing its revision.
		if store, ok := s.Store.(interface {
			SaveWrittenSnapshot(context.Context, OrganizationJob) error
		}); ok {
			if err := store.SaveWrittenSnapshot(ctx, *job); err != nil {
				if errors.Is(err, ErrOrganizationConflict) {
					return err
				}
				// The final transaction remains authoritative after a temporary DB outage.
				return nil
			}
		}
		return nil
	}
	return func() {
		if s.Feeds != nil {
			s.Feeds.active.CompareAndDelete(key, feed)
		}
		feed.Lock()
		defer feed.Unlock()
		close(feed.changed)
	}
}

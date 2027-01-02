package voice

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/tellyouwhat/backend/internal/journalhttpapi"
)

type Manuscript journalhttpapi.VoiceManuscript

// A worker owns a single immutable preview at a time. Observers may come and
// go without owning the request. Only stage boundaries enter encrypted storage.
type ManuscriptFeeds struct{ live sync.Map }

type manuscriptFeed struct {
	current atomic.Pointer[Manuscript]
	stop    context.CancelFunc
}

func (f *ManuscriptFeeds) cancel(owner, id string) {
	if v, ok := f.live.LoadAndDelete([2]string{owner, id}); ok {
		v.(*manuscriptFeed).stop()
	}
}

func (f *ManuscriptFeeds) Latest(owner, id string) *Manuscript {
	value, ok := f.live.Load([2]string{owner, id})
	if !ok {
		return nil
	}
	copy := *value.(*manuscriptFeed).current.Load()
	return &copy
}

func (f *ManuscriptFeeds) attach(owner, id string, initial *Manuscript, snap *Snapshot, stop context.CancelFunc) (*Manuscript, func()) {
	key := [2]string{owner, id}
	m := &Manuscript{Stage: "writing"}
	if initial != nil && initial.Draft != "" {
		*m = *initial
		m.Stage = "reviewing"
	}
	feed := &manuscriptFeed{stop: stop}
	publish := func() {
		copy := *m
		feed.current.Store(&copy)
	}
	publish()
	f.live.Store(key, feed)
	snap.publishManuscript = func(summary, text string) {
		if utf8.RuneCountInString(text) > MaxContextCharacters {
			return
		}
		if utf8.RuneCountInString(summary) > MaxContextCharacters {
			summary = string([]rune(summary)[:MaxContextCharacters])
		}
		if m.Stage == "reviewing" {
			m.ReviewSummary, m.FinalText = summary, text
		} else {
			m.WritingSummary, m.Draft = summary, text
		}
		publish()
	}
	return m, func() { f.live.CompareAndDelete(key, feed) }
}

func (m *Manuscript) settle(reviewed bool, text string) {
	if reviewed {
		m.Stage, m.FinalText = "finished", text
	} else {
		m.Stage, m.FinalText = "fallback", ""
	}
}

// Only an unedited, contiguous recording can be freely reordered. Never cross
// handwritten paragraphs, confirmed identity boundaries, or protected edits.
func (p OrganizationPlan) canDraftDictation() bool {
	if p.Version != FinalOrganizationVersion || len(p.Sections) != 1 || p.Sections[0].Polish == nil {
		return false
	}
	q := p.Sections[0].Polish
	if len(q.ConfirmedDetails) != 0 || q.SelectionContext != nil {
		return false
	}
	for _, t := range q.Targets {
		if !t.CompleteSource || t.Style != "body" || len(t.Turns) == 0 {
			return false
		}
		for _, u := range t.Turns {
			if strings.TrimSpace(u.content()) == "" {
				return false
			}
		}
	}
	return true
}

func (s *OrganizationService) deliverFirstPass(ctx context.Context, job OrganizationJob) error {
	prev := job.Revision
	job.Revision++
	job.State, job.Problem = "succeeded", ""
	job.LeaseUntil = time.Time{}
	job.Plan, job.Policy = nil, nil
	m := *job.Progress.Manuscript
	m.settle(false, "")
	job.Progress.Manuscript = &m
	return s.Store.Save(ctx, job, prev)
}

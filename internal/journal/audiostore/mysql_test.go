package audiostore_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/attestation"
	"github.com/tellyouwhat/backend/internal/journal/audiostore"
	story "github.com/tellyouwhat/backend/internal/journal/audiostory"
	"github.com/tellyouwhat/backend/internal/privacy"
	"github.com/tellyouwhat/backend/internal/storage/mysqlstore"
	"github.com/tellyouwhat/backend/internal/testutil"
)

type generate func(context.Context, story.Input, func() error) (story.Result, error)

func (g generate) Generate(ctx context.Context, in story.Input, check func() error) (story.Result, error) {
	return g(ctx, in, check)
}

const owner = "owner"

var text = []string{"今天摘了两颗小番茄。", "一颗给了邻居。"}
var recording = story.Result{Audio: []byte("synthetic mp3"), DurationMS: 9000, Cues: []story.Cue{{Phrase: 0, StartMS: 88}, {Phrase: 1, StartMS: 5100}}}

func fixture(t *testing.T) (audiostore.Store, func(bool), time.Time) {
	t.Helper()
	ctx := t.Context()
	db := testutil.MySQL(t)
	cipher, err := mysqlstore.NewPayloadCipher(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{12}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	s := audiostore.Store{DB: db, Cipher: cipher}
	if err = s.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	keys := mysqlstore.NewKeyRepository(db, "journal")
	for _, k := range []string{owner, "other"} {
		if err = keys.Register(ctx, attestation.RegisteredKey{KeyID: k, DeviceID: k, PublicKey: []byte("synthetic"), Receipt: []byte("synthetic"), Environment: "production"}); err != nil {
			t.Fatal(err)
		}
	}
	service := privacy.NewService(mysqlstore.NewPrivacyRepository(db, "journal"), nil, nil, func() time.Time { return now })
	consent := func(allow bool) {
		t.Helper()
		if _, err := service.RecordConsents(ctx, attestation.Principal{AppID: "journal", KeyID: owner, DeviceID: owner}, privacy.JournalCloudAIConsents(allow)); err != nil {
			t.Fatal(err)
		}
	}
	consent(true)
	return s, consent, now
}

func noPayload(t *testing.T, s audiostore.Store, id string) {
	t.Helper()
	var count int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM journal_audio_stories WHERE request_id=? AND (ciphertext IS NOT NULL OR nonce IS NOT NULL)`, id).Scan(&count); err != nil || count != 0 {
		t.Fatal("payload retained", count, err)
	}
}

func TestConcurrentEnqueueAndClaimProtectDelivery(t *testing.T) {
	s, consent, now := fixture(t)
	ctx := t.Context()
	id := uuid.NewString()
	var calls atomic.Int32
	generator := generate(func(ctx context.Context, p story.Input, check func() error) (story.Result, error) {
		calls.Add(1)
		if len(p.Phrases) != 2 || p.Phrases[1] != text[1] || check() != nil {
			t.Error("wrong dispatch")
		}
		noPayload(t, s, id)
		return recording, nil
	})
	service := story.NewService(s, generator, func(context.Context, string) bool { return true })
	var g sync.WaitGroup
	for range 8 {
		g.Go(func() {
			if j, e := service.Create(ctx, owner, id, story.Input{Stage: "script", Phrases: text}, now); e != nil || j.State != "queued" {
				t.Error(j, e)
			}
		})
	}
	g.Wait()
	var data []byte
	if err := s.DB.QueryRow(`SELECT ciphertext FROM journal_audio_stories WHERE request_id=?`, id).Scan(&data); err != nil || len(data) == 0 || bytes.Contains(data, []byte(text[0])) {
		t.Fatal("plaintext request", err)
	}
	if _, err := service.Create(ctx, owner, id, story.Input{Stage: "script", Phrases: []string{"不同正文。"}}, now); !errors.Is(err, story.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := service.Create(ctx, owner, uuid.NewString(), story.Input{Stage: "script", Phrases: text}, now.Add(-time.Second)); !errors.Is(err, privacy.ErrInvalidConsent) {
		t.Fatal("accepted an older submission", err)
	}
	for range 5 {
		g.Go(func() {
			if err := service.ProcessNext(ctx); err != nil && !errors.Is(err, story.ErrNotFound) {
				t.Error(err)
			}
		})
	}
	g.Wait()
	if calls.Load() != 1 {
		t.Fatal("repeated dispatch", calls.Load())
	}
	if _, err := s.Result(ctx, "other", id, now); !errors.Is(err, story.ErrNotFound) {
		t.Fatal("cross-owner result", err)
	}
	if err := service.Cancel(ctx, "other", id); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got, e := s.Result(ctx, owner, id, now)
		if e != nil || !bytes.Equal(got.Audio, recording.Audio) || len(got.Cues) != 2 {
			t.Fatal(e)
		}
	}
	if err := s.DB.QueryRow(`SELECT ciphertext FROM journal_audio_stories WHERE owner_key_id=? AND request_id=?`, owner, id).Scan(&data); err != nil || bytes.Contains(data, recording.Audio) || bytes.Contains(data, []byte(base64.StdEncoding.EncodeToString(recording.Audio))) {
		t.Fatal("plaintext result", err)
	}
	consent(false)
	consent(true)
	if _, err := s.Result(ctx, owner, id, now); !errors.Is(err, story.ErrConflict) {
		t.Fatal(err)
	}
	noPayload(t, s, id)
}

func TestCancellationReceiptLateResultExpiredLeaseAndDeletion(t *testing.T) {
	s, consent, now := fixture(t)
	ctx := t.Context()
	gen := generate(func(context.Context, story.Input, func() error) (story.Result, error) { return recording, nil })
	service := story.NewService(s, gen, func(context.Context, string) bool { return true })
	create := func(id string) story.Job {
		t.Helper()
		j, e := service.Create(ctx, owner, id, story.Input{Stage: "script", Phrases: text}, now)
		if e != nil {
			t.Fatal(e)
		}
		return j
	}
	before := uuid.NewString()
	if err := service.Cancel(ctx, owner, before); err != nil || create(before).State != "cancelled" {
		t.Fatal("lost early cancellation", err)
	}
	for _, reason := range []string{"cancel", "withdraw", "timeout", "delivered", "expired", "delete"} {
		id := uuid.NewString()
		create(id)
		j, p, err := s.Claim(ctx, now)
		if err != nil || len(p.Phrases) != 2 {
			t.Fatal(err)
		}
		switch reason {
		case "cancel":
			err = service.Cancel(ctx, owner, id)
		case "withdraw":
			consent(false)
			consent(true)
		case "timeout":
			err = s.Expire(ctx, now.Add(story.RunLimit+time.Minute))
		case "delivered", "expired", "delete":
			if err = s.Finish(ctx, j, &recording, "", now); err != nil {
				t.Fatal(err)
			}
			if reason == "delivered" {
				err = service.Cancel(ctx, owner, id)
			} else if reason == "expired" {
				if _, err = s.Result(ctx, owner, id, j.ExpiresAt); !errors.Is(err, story.ErrNotFound) {
					t.Fatal("expired result returned")
				}
				err = s.Expire(ctx, j.ExpiresAt)
			} else {
				_, err = s.DB.Exec(`DELETE FROM app_attest_keys WHERE app_id='journal' AND key_id=?`, owner)
			}
		}
		if err != nil {
			t.Fatal(reason, err)
		}
		if err = s.Finish(ctx, j, &recording, "", now); !errors.Is(err, story.ErrConflict) {
			t.Fatal(reason, "late result accepted", err)
		}
		noPayload(t, s, id)
	}
}

func TestWorkerStopsOnCancelAndRestrictedContentIsTerminal(t *testing.T) {
	s, _, now := fixture(t)
	started := make(chan struct{})
	gen := generate(func(ctx context.Context, _ story.Input, _ func() error) (story.Result, error) {
		close(started)
		select {
		case <-ctx.Done():
			return story.Result{}, ctx.Err()
		case <-time.After(4 * time.Second):
			return recording, nil
		}
	})
	service := story.NewService(s, gen, func(context.Context, string) bool { return true })
	id := uuid.NewString()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := service.Create(ctx, owner, id, story.Input{Stage: "script", Phrases: text}, now); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- service.ProcessNext(ctx) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := service.Cancel(ctx, owner, id); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, story.ErrConflict) {
		t.Fatal(err)
	}
	noPayload(t, s, id)
	service.Generator = generate(func(context.Context, story.Input, func() error) (story.Result, error) {
		return story.Result{}, story.ErrRestricted
	})
	id = uuid.NewString()
	if _, err := service.Create(ctx, owner, id, story.Input{Stage: "script", Phrases: text}, now); err != nil {
		t.Fatal(err)
	}
	if err := service.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
	if j, err := s.Get(ctx, owner, id, now); err != nil || j.State != "failed" || j.Problem != "restricted" {
		t.Fatal(err, j)
	}
	if err := service.ProcessNext(ctx); !errors.Is(err, story.ErrNotFound) {
		t.Fatal("unexpected retry", err)
	}
	noPayload(t, s, id)
}

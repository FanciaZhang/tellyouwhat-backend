package illustrationstore

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/attestation"
	"github.com/tellyouwhat/backend/internal/entitlement"
	"github.com/tellyouwhat/backend/internal/journal/illustration"
	"github.com/tellyouwhat/backend/internal/journal/simulatortest"
	"github.com/tellyouwhat/backend/internal/platform/appregistry"
	"github.com/tellyouwhat/backend/internal/privacy"
	"github.com/tellyouwhat/backend/internal/storage/mysqlstore"
	"github.com/tellyouwhat/backend/internal/storage/redisstore"
	"github.com/tellyouwhat/backend/internal/testutil"
)

func simulatorImageIdentity(t *testing.T, owner string) *simulatortest.Service {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, value any) {
		t.Helper()
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	public, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	start, end := time.Now().Add(-time.Minute), time.Now().Add(time.Hour)
	write("registry.json", simulatortest.Registry{Version: 1, Credentials: []simulatortest.Credential{{
		KeyID: owner, PublicKey: base64.StdEncoding.EncodeToString(public), SubjectID: uuid.NewString(),
		IssuedAt: start, ExpiresAt: end, JournalCharacters: 10000, PreviewCharacters: 1000,
	}}})
	write("development-grants.json", []entitlement.DevelopmentGrant{{KeyID: owner, DeviceID: owner, StartedAt: start, ExpiresAt: end}})
	app := appregistry.App{ID: appregistry.Journal, BundleID: simulatortest.BundleID, Hosts: []string{simulatortest.Host}}
	s, err := simulatortest.New(filepath.Join(dir, "registry.json"), "development", app, attestation.NewMemoryNonceStore(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSimulatorIllustrationStore(t *testing.T) {
	url := strings.TrimSpace(os.Getenv("REDIS_TEST_URL"))
	if url == "" {
		t.Skip("REDIS_TEST_URL is required")
	}
	ctx, db := t.Context(), testutil.MySQL(t)
	client, err := redisstore.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	owner, device := "simulator_"+uuid.NewString(), uuid.NewString()
	key := simulatorJobsKey(owner)
	due, spent := key+":due", key+":spent"
	t.Cleanup(func() {
		defer client.Close()
		if err := client.Del(context.Background(), key, due, spent).Err(); err != nil {
			t.Error(err)
		}
	})
	cipher, err := mysqlstore.NewPayloadCipher(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	base := Store{Database: db, Cipher: cipher}
	store := &SimulatorStore{Store: base, Client: client, Simulator: simulatorImageIdentity(t, owner)}
	repo := simulatortest.PrivacyRepository{Repository: mysqlstore.NewJournalPrivacyRepository(db, base.Withdraw),
		DB: db, Simulator: store.Simulator, WithdrawImages: store.WithdrawSimulator}
	consents := privacy.NewService(repo, nil, nil, time.Now)
	consent := func(id string, granted bool) {
		t.Helper()
		p := attestation.Principal{AppID: "journal", KeyID: id, DeviceID: id}
		if _, err := consents.RecordConsents(ctx, p, privacy.JournalCloudAIConsents(granted)); err != nil {
			t.Fatal(err)
		}
	}
	const prompt = "private scene"
	queued := func() illustration.Job {
		t.Helper()
		task, err := illustration.NewTask("journal", owner, "image-model", illustration.Confirmation{
			RequestID: uuid.NewString(), VersionID: uuid.NewString(), ConsentRevision: privacy.JournalIllustrationDocumentVersion,
			Brief: illustration.Brief{Title: prompt, Details: []illustration.Detail{{Kind: "other", Text: prompt}}},
		}, nil, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		return illustration.Job{Task: task, Input: &illustration.Input{Prompt: prompt}}
	}
	if _, err := store.Create(ctx, queued()); !errors.Is(err, illustration.ErrConsentRequired) {
		t.Fatal("admission without simulator consent", err)
	}
	consent(owner, true)
	job, err := store.Create(ctx, queued())
	if err != nil {
		t.Fatal(err)
	}
	if tasks, err := store.Pending(ctx, time.Now(), 10); err != nil || len(tasks) != 1 || tasks[0].OwnerID != owner || tasks[0].ID != job.Task.ID {
		t.Fatal("simulator job missing from pending queue", err)
	}
	changed := job
	changed.Task.RequestDigest = strings.Repeat("f", 64)
	if _, err := store.Create(ctx, changed); !errors.Is(err, illustration.ErrTaskConflict) {
		t.Fatal("changed request accepted", err)
	}
	if got, err := store.Get(ctx, owner, job.Task.ID); err != nil || got.Input == nil || got.Input.Prompt != prompt {
		t.Fatal("missing encrypted input", err)
	}
	checkEncrypted := func(task illustration.Task, plaintext string) {
		t.Helper()
		fields, err := client.HGetAll(ctx, key).Result()
		if err != nil || len(fields) != 4 || fields[task.ID+":revision"] != strconv.FormatUint(task.Revision, 10) ||
			fields[task.ID+":state"] != string(task.State) {
			t.Fatal("unexpected Redis job fields", len(fields), err)
		}
		data, nonce := fields[task.ID+":data"], fields[task.ID+":nonce"]
		clear, err := cipher.Decrypt([]byte(data), []byte(nonce), illustrationAAD(owner, task.ID))
		if err != nil || strings.Contains(data, plaintext) || !bytes.Contains(clear, []byte(plaintext)) {
			t.Fatal("expected encrypted job payload", err)
		}
	}
	checkEncrypted(job.Task, prompt)
	if _, err := base.Get(ctx, owner, job.Task.ID); !errors.Is(err, illustration.ErrNotFound) {
		t.Fatal("simulator job reached the attested store", err)
	}

	// Use the same request ID for an ordinary device to exercise both owner namespaces.
	if err := mysqlstore.NewKeyRepository(db, "journal").Register(ctx, attestation.RegisteredKey{
		KeyID: device, DeviceID: device, PublicKey: []byte("synthetic"), Receipt: []byte("synthetic"), Environment: "production",
	}); err != nil {
		t.Fatal(err)
	}
	consent(device, true)
	ordinary := job
	ordinary.Task.OwnerID, ordinary.Task.CreatedAt = device, time.Now().UTC()
	if _, err := store.Create(ctx, ordinary); err != nil {
		t.Fatal(err)
	}

	start := func(j illustration.Job) illustration.Job {
		t.Helper()
		if err := j.Task.Start(1, time.Now()); err != nil {
			t.Fatal(err)
		}
		j.LeaseUntil = time.Now().Add(5 * time.Minute)
		return j
	}
	running := start(job)
	var winners atomic.Int32
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if err := store.Save(ctx, running, 1); err == nil {
				winners.Add(1)
			} else if !errors.Is(err, illustration.ErrTaskConflict) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if ok, err := store.HasRunningClaim(ctx, running.Task); err != nil || !ok || winners.Load() != 1 {
		t.Fatal("expected exactly one running claim", winners.Load(), err)
	}
	if got, err := store.Create(ctx, job); err != nil || !got.Task.SameRequest(job.Task) || got.Task.State != illustration.TaskRunning || got.Task.Revision != running.Task.Revision {
		t.Fatal("idempotent retry did not preserve the claim", err)
	}
	var imageBytes bytes.Buffer
	if err := png.Encode(&imageBytes, image.NewRGBA(image.Rect(0, 0, 12, 8))); err != nil {
		t.Fatal(err)
	}
	result := &illustration.Result{Image: imageBytes.Bytes(), MIME: "image/png", Width: 12, Height: 8}
	complete := func(j illustration.Job) illustration.Job {
		t.Helper()
		if deliver, err := j.Task.RecordOutcome(2, result, nil, time.Now()); err != nil || !deliver {
			t.Fatal("invalid synthetic outcome", err)
		}
		j.Input, j.Result, j.LeaseUntil = nil, result, time.Time{}
		return j
	}
	completed := complete(running)
	if err := store.Save(ctx, completed, 2); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get(ctx, owner, job.Task.ID); err != nil || got.Result == nil || !bytes.Equal(got.Result.Image, result.Image) {
		t.Fatal("completed result missing", err)
	}
	checkEncrypted(completed.Task, base64.StdEncoding.EncodeToString(result.Image))
	late, err := store.Create(ctx, queued())
	if err != nil {
		t.Fatal(err)
	}
	late = start(late)
	if err := store.Save(ctx, late, 1); err != nil {
		t.Fatal(err)
	}
	checkTTL := func(k string) {
		t.Helper()
		if ttl, err := client.PTTL(ctx, k).Result(); err != nil || ttl <= 0 || ttl > time.Hour+time.Second {
			t.Fatal("invalid simulator expiry", k, ttl, err)
		}
	}
	checkTTL(key)
	checkTTL(due)
	consent(owner, false)
	if n, err := client.Exists(ctx, key, due).Result(); err != nil || n != 0 {
		t.Fatal("withdrawal left payloads or queue entries", n, err)
	}
	checkTTL(spent)
	if ids, err := client.SMembers(ctx, spent).Result(); err != nil || len(ids) != 2 ||
		!slices.Contains(ids, job.Task.ID) || !slices.Contains(ids, late.Task.ID) {
		t.Fatal("withdrawal must retain only spent request IDs", err)
	}
	consent(owner, true)
	job.Task.CreatedAt = time.Now().UTC()
	if _, err := store.Create(ctx, job); !errors.Is(err, illustration.ErrTaskConflict) {
		t.Fatal("spent request ID reusable after regrant", err)
	}
	if ok, err := store.HasRunningClaim(ctx, late.Task); err != nil || ok {
		t.Fatal("withdrawn claim survived regrant", err)
	}
	if err := store.Save(ctx, complete(late), 2); !errors.Is(err, illustration.ErrTaskConflict) {
		t.Fatal("late worker did not lose its claim", err)
	}
	for _, id := range []string{job.Task.ID, late.Task.ID} {
		if _, err := store.Get(ctx, owner, id); !errors.Is(err, illustration.ErrNotFound) {
			t.Fatal("withdrawn result remained accessible", err)
		}
	}
	if got, err := base.Get(ctx, device, job.Task.ID); err != nil || !got.Task.SameRequest(ordinary.Task) {
		t.Fatal("ordinary MySQL job lost", err)
	}

	if _, err := store.Create(ctx, queued()); err != nil {
		t.Fatal(err)
	}
	checkTTL(key)
}

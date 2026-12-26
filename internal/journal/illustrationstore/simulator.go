package illustrationstore

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/tellyouwhat/backend/internal/journal/illustration"
	"github.com/tellyouwhat/backend/internal/journal/simulatortest"
	"github.com/tellyouwhat/backend/internal/privacy"
)

// SimulatorStore is wired only for the signed development registry. Real Apple
// owners retain the MySQL consent and App Attest foreign keys. Test jobs share
// the normal encryption, worker and cost ledger but last at most one grant.
type SimulatorStore struct {
	Store
	Client    *redis.Client
	Simulator *simulatortest.Service
}

func simulatorJobsKey(owner string) string {
	return "journal:simulator:illustrations:{" + owner + "}"
}

// Keep the encrypted payload, revision and due index in one atomic operation.
// Retain spent IDs across consent withdrawal so a retry cannot buy another image.
var writeSimulatorJob = redis.NewScript(`
local id, previous = ARGV[1], ARGV[2]
if previous == '0' then
    if redis.call('SISMEMBER', KEYS[3], id) == 1 then return 0 end
    if redis.call('SCARD', KEYS[3]) >= 16 then return -1 end
    redis.call('SADD', KEYS[3], id)
    redis.call('PEXPIREAT', KEYS[3], ARGV[8])
elseif redis.call('HGET', KEYS[1], id..':revision') ~= previous then
    return 0
end
redis.call('HSET', KEYS[1], id..':revision', ARGV[3], id..':state', ARGV[4],
    id..':data', ARGV[5], id..':nonce', ARGV[6])
if ARGV[7] ~= '' then
    redis.call('ZADD', KEYS[2], ARGV[7], id)
else
    redis.call('ZREM', KEYS[2], id)
end
redis.call('PEXPIREAT', KEYS[1], ARGV[8])
redis.call('PEXPIREAT', KEYS[2], ARGV[8])
return 1
`)

func (s SimulatorStore) write(ctx context.Context, job illustration.Job, previous uint64) error {
	t := job.Task
	credential, err := s.Simulator.Lookup(t.OwnerID)
	if err != nil {
		return illustration.ErrConsentRequired
	}
	encrypted, nonce, err := s.encode(job)
	if err != nil {
		return err
	}
	var due string
	if t.State == illustration.TaskQueued || t.State == illustration.TaskRunning {
		due = strconv.FormatInt(job.LeaseUntil.UnixMilli(), 10)
	}
	key := simulatorJobsKey(t.OwnerID)
	n, err := writeSimulatorJob.Run(ctx, s.Client, []string{key, key + ":due", key + ":spent"},
		t.ID, previous, t.Revision, string(t.State), encrypted, nonce, due, credential.ExpiresAt.UnixMilli()).Int()
	if err != nil {
		return err
	}
	if n < 0 {
		return illustration.ErrInput
	}
	if n == 0 {
		return illustration.ErrTaskConflict
	}
	return nil
}

func (s SimulatorStore) Create(ctx context.Context, job illustration.Job) (illustration.Job, error) {
	t := job.Task
	if !simulatortest.IsKey(t.OwnerID) {
		return s.Store.Create(ctx, job)
	}
	if t.Revision != 1 || t.State != illustration.TaskQueued || job.Input == nil || job.Result != nil {
		return illustration.Job{}, illustration.ErrInput
	}
	if t.ConsentRevision != privacy.JournalIllustrationDocumentVersion {
		return illustration.Job{}, illustration.ErrConsentRequired
	}
	tx, err := s.Database.BeginTx(ctx, nil)
	if err != nil {
		return illustration.Job{}, err
	}
	defer tx.Rollback()
	// The simulator's unified consent decision uses the historical read-aloud
	// scope. Serialize admission against withdrawal on that same row.
	var granted bool
	var recorded, expires time.Time
	err = tx.QueryRowContext(ctx, `SELECT granted,recorded_at,expires_at FROM journal_simulator_read_aloud_consents
		WHERE key_id=? AND scope=? AND document_version=? FOR SHARE`,
		t.OwnerID, privacy.JournalReadAloudScope, t.ConsentRevision).Scan(&granted, &recorded, &expires)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return illustration.Job{}, err
	}
	if !granted || recorded.After(t.CreatedAt) || !t.CreatedAt.Before(expires) {
		return illustration.Job{}, illustration.ErrConsentRequired
	}
	if t.ExpiresAt.After(expires) {
		job.Task.ExpiresAt = expires
	}
	err = s.write(ctx, job, 0)
	if errors.Is(err, illustration.ErrTaskConflict) {
		existing, readErr := s.Get(ctx, t.OwnerID, t.ID)
		if readErr == nil && existing.Task.SameRequest(t) {
			return existing, nil
		}
		if readErr != nil && !errors.Is(readErr, illustration.ErrNotFound) {
			return illustration.Job{}, readErr
		}
	}
	if err != nil {
		return illustration.Job{}, err
	}
	return job, nil
}

func (s SimulatorStore) Get(ctx context.Context, owner, id string) (illustration.Job, error) {
	if !simulatortest.IsKey(owner) {
		return s.Store.Get(ctx, owner, id)
	}
	if _, err := s.Simulator.Lookup(owner); err != nil {
		return illustration.Job{}, illustration.ErrConsentRequired
	}
	v, err := s.Client.HMGet(ctx, simulatorJobsKey(owner), id+":revision", id+":state", id+":data", id+":nonce").Result()
	if err != nil {
		return illustration.Job{}, err
	}
	if v[0] == nil {
		return illustration.Job{}, illustration.ErrNotFound
	}
	raw, _ := v[0].(string)
	revision, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return illustration.Job{}, err
	}
	state, _ := v[1].(string)
	data, _ := v[2].(string)
	nonce, _ := v[3].(string)
	return s.decode(owner, id, []byte(data), []byte(nonce), revision, state)
}

func (s SimulatorStore) Save(ctx context.Context, job illustration.Job, previous uint64) error {
	if !simulatortest.IsKey(job.Task.OwnerID) {
		return s.Store.Save(ctx, job, previous)
	}
	if previous == 0 || job.Task.Revision != previous+1 {
		return illustration.ErrTaskConflict
	}
	return s.write(ctx, job, previous)
}

func (s SimulatorStore) HasRunningClaim(ctx context.Context, t illustration.Task) (bool, error) {
	if !simulatortest.IsKey(t.OwnerID) {
		return s.Store.HasRunningClaim(ctx, t)
	}
	if _, err := s.Simulator.Lookup(t.OwnerID); err != nil {
		return false, err
	}
	v, err := s.Client.HMGet(ctx, simulatorJobsKey(t.OwnerID), t.ID+":revision", t.ID+":state").Result()
	return err == nil && v[0] == strconv.FormatUint(t.Revision, 10) && v[1] == string(illustration.TaskRunning), err
}

func (s SimulatorStore) Pending(ctx context.Context, now time.Time, limit int) ([]illustration.Task, error) {
	tasks, err := s.Store.Pending(ctx, now, limit)
	if err != nil || len(tasks) == limit {
		return tasks, err
	}
	owners, err := s.Simulator.ActiveKeys()
	if err != nil {
		return tasks, err
	}
	for _, owner := range owners {
		ids, err := s.Client.ZRangeByScore(ctx, simulatorJobsKey(owner)+":due", &redis.ZRangeBy{
			Min: "-inf", Max: strconv.FormatInt(now.UnixMilli(), 10), Count: int64(limit - len(tasks)),
		}).Result()
		if err != nil {
			return tasks, err
		}
		for _, id := range ids {
			tasks = append(tasks, illustration.Task{OwnerID: owner, ID: id})
		}
		if len(tasks) == limit {
			break
		}
	}
	return tasks, nil
}

func (s SimulatorStore) WithdrawSimulator(ctx context.Context, owner string) error {
	if !simulatortest.IsKey(owner) {
		return illustration.ErrInput
	}
	key := simulatorJobsKey(owner)
	return s.Client.Del(ctx, key, key+":due").Err()
}

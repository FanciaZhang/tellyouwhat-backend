// Package audiostore owns Journal audio jobs. Manuscripts and results have
// disjoint encrypted lifetimes. Both stages use the same private lifecycle.
package audiostore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/tellyouwhat/backend/internal/journal/audiostory"
	"github.com/tellyouwhat/backend/internal/journal/simulatortest"
	"github.com/tellyouwhat/backend/internal/privacy"
	"github.com/tellyouwhat/backend/internal/storage/mysqlstore"
)

type Store struct {
	DB     *sql.DB
	Cipher *mysqlstore.PayloadCipher
}

func (s Store) Ready(ctx context.Context) error {
	if s.DB == nil || s.Cipher == nil {
		return audiostory.ErrUnavailable
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT owner_key_id,attested_key_id,request_id,request_digest,state,problem,created_at,expires_at,lease_until,ciphertext,nonce FROM journal_audio_stories LIMIT 0`)
	if err != nil {
		return err
	}
	return rows.Close()
}

func binding(owner, id, state string) []byte {
	return []byte(fmt.Sprintf("journal-audio-story:%d:%s:%s:%s", len(owner), owner, id, state))
}

func attested(owner string) any {
	if simulatortest.IsKey(owner) {
		return nil
	}
	return owner
}

// Consent changes and admission are serialized by the same rows. The simulator
// has its own signed identity and an independently expiring consent ledger.
func lockConsent(ctx context.Context, tx *sql.Tx, j audiostory.Job) error {
	for _, scope := range []string{privacy.ManagedAIScope, privacy.JournalReadAloudScope} {
		var granted bool
		var recorded time.Time
		var err error
		if simulatortest.IsKey(j.Owner) {
			if scope == privacy.ManagedAIScope {
				continue
			}
			err = tx.QueryRowContext(ctx, `SELECT granted,recorded_at FROM journal_simulator_read_aloud_consents WHERE key_id=? AND scope=? AND document_version=? AND expires_at>? FOR UPDATE`, j.Owner, scope, privacy.JournalCloudAIDocumentVersion, j.CreatedAt).Scan(&granted, &recorded)
		} else {
			err = tx.QueryRowContext(ctx, `SELECT granted,recorded_at FROM privacy_consents WHERE app_id='journal' AND key_id=? AND scope=? AND document_version=? FOR UPDATE`, j.Owner, scope, privacy.JournalCloudAIDocumentVersion).Scan(&granted, &recorded)
		}
		if errors.Is(err, sql.ErrNoRows) || err == nil && (!granted || recorded.After(j.CreatedAt)) {
			return privacy.ErrInvalidConsent
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s Store) Enqueue(ctx context.Context, j audiostory.Job, input audiostory.Input) (audiostory.Job, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return j, err
	}
	aad := binding(j.Owner, j.ID, "queued")
	digest := sha256.Sum256(append(aad, raw...))
	encrypted, nonce, err := s.Cipher.Encrypt(raw, aad)
	if err != nil {
		return j, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return j, err
	}
	defer tx.Rollback()
	if err = lockConsent(ctx, tx, j); err != nil {
		return j, err
	}
	var prev []byte
	old := audiostory.Job{Owner: j.Owner, ID: j.ID}
	err = tx.QueryRowContext(ctx, `SELECT state,problem,created_at,expires_at,request_digest FROM journal_audio_stories WHERE owner_key_id=? AND request_id=? FOR UPDATE`, j.Owner, j.ID).Scan(&old.State, &old.Problem, &old.CreatedAt, &old.ExpiresAt, &prev)
	if err == nil {
		if !old.ExpiresAt.After(j.CreatedAt) || old.State != "cancelled" && !bytes.Equal(prev, digest[:]) {
			return j, audiostory.ErrConflict
		}
		return old, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return j, err
	}
	var active int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM journal_audio_stories WHERE owner_key_id=? AND state IN ('queued','running','succeeded') AND expires_at>?`, j.Owner, j.CreatedAt).Scan(&active); err != nil {
		return j, err
	}
	if active >= 4 {
		return j, audiostory.ErrBusy
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO journal_audio_stories (owner_key_id,attested_key_id,request_id,request_digest,state,created_at,expires_at,ciphertext,nonce)
 VALUES (?,?,?,?,'queued',?,?,?,?)`, j.Owner, attested(j.Owner), j.ID, digest[:], j.CreatedAt, j.ExpiresAt, encrypted, nonce)
	if err != nil {
		return j, err
	}
	return j, tx.Commit()
}

func (s Store) Get(ctx context.Context, owner, id string, now time.Time) (audiostory.Job, error) {
	job := audiostory.Job{Owner: owner, ID: id}
	err := s.DB.QueryRowContext(ctx, `SELECT state,problem,created_at,expires_at FROM journal_audio_stories WHERE owner_key_id=? AND request_id=? AND expires_at>?`, owner, id, now).Scan(&job.State, &job.Problem, &job.CreatedAt, &job.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		err = audiostory.ErrNotFound
	}
	return job, err
}

func (s Store) Result(ctx context.Context, owner, id string, now time.Time) (audiostory.Result, error) {
	var result audiostory.Result
	var data, nonce []byte
	var state string
	err := s.DB.QueryRowContext(ctx, `SELECT state,ciphertext,nonce FROM journal_audio_stories WHERE owner_key_id=? AND request_id=? AND expires_at>?`, owner, id, now).Scan(&state, &data, &nonce)
	if errors.Is(err, sql.ErrNoRows) {
		return result, audiostory.ErrNotFound
	}
	if err != nil {
		return result, err
	}
	if state != "succeeded" {
		return result, audiostory.ErrConflict
	}
	if len(nonce) != 12 {
		return result, audiostory.ErrIncomplete
	}
	raw, err := s.Cipher.Decrypt(data, nonce, binding(owner, id, "succeeded"))
	if err != nil || json.Unmarshal(raw, &result) != nil {
		return audiostory.Result{}, audiostory.ErrIncomplete
	}
	return result, nil
}

// A tombstone also handles DELETE winning a race against the matching POST.
func (s Store) Cancel(ctx context.Context, owner, id string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO journal_audio_stories(owner_key_id,attested_key_id,request_id,state,created_at,expires_at)
 VALUES (?,?,?,'cancelled',?,?)
 ON DUPLICATE KEY UPDATE state='cancelled',problem='',request_digest=NULL,ciphertext=NULL,nonce=NULL,lease_until=NULL`, owner, attested(owner), id, now, now.Add(audiostory.Lifetime))
	return err
}

func (s Store) Claim(ctx context.Context, now time.Time) (audiostory.Job, audiostory.Input, error) {
	var j audiostory.Job
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return j, audiostory.Input{}, err
	}
	defer tx.Rollback()
	var data, nonce []byte
	err = tx.QueryRowContext(ctx, `SELECT owner_key_id,request_id,created_at,expires_at,ciphertext,nonce FROM journal_audio_stories
 WHERE state='queued' AND expires_at>? ORDER BY created_at LIMIT 1 FOR UPDATE SKIP LOCKED`, now).Scan(&j.Owner, &j.ID, &j.CreatedAt, &j.ExpiresAt, &data, &nonce)
	if errors.Is(err, sql.ErrNoRows) {
		return j, audiostory.Input{}, audiostory.ErrNotFound
	}
	if err != nil {
		return j, audiostory.Input{}, err
	}
	var input audiostory.Input
	if len(nonce) == 12 {
		raw, decErr := s.Cipher.Decrypt(data, nonce, binding(j.Owner, j.ID, "queued"))
		if decErr == nil && json.Unmarshal(raw, &input) == nil && input.Validate() == nil {
			j.State = "running"
		}
	}
	var lease any
	if j.State == "running" {
		lease = now.Add(audiostory.RunLimit + time.Minute)
	} else {
		j.State, j.Problem = "failed", "incomplete"
	}
	_, err = tx.ExecContext(ctx, `UPDATE journal_audio_stories SET state=?,problem=?,lease_until=?,ciphertext=NULL,nonce=NULL WHERE owner_key_id=? AND request_id=?`, j.State, j.Problem, lease, j.Owner, j.ID)
	if err != nil {
		return j, audiostory.Input{}, err
	}
	if err = tx.Commit(); err != nil {
		return j, audiostory.Input{}, err
	}
	if j.State != "running" {
		return j, audiostory.Input{}, audiostory.ErrIncomplete
	}
	return j, input, nil
}

func (s Store) Finish(ctx context.Context, j audiostory.Job, result *audiostory.Result, problem string, now time.Time) error {
	state := "failed"
	var encrypted, nonce []byte
	if result != nil {
		raw, err := json.Marshal(result)
		if err != nil {
			return err
		}
		state = "succeeded"
		encrypted, nonce, err = s.Cipher.Encrypt(raw, binding(j.Owner, j.ID, state))
		if err != nil {
			return err
		}
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE journal_audio_stories SET state=?,problem=?,lease_until=NULL,ciphertext=?,nonce=?
 WHERE owner_key_id=? AND request_id=? AND created_at=? AND state='running' AND lease_until>? AND expires_at>?`, state, problem, encrypted, nonce, j.Owner, j.ID, j.CreatedAt, now, now)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return audiostory.ErrConflict
	}
	return err
}

func (s Store) Expire(ctx context.Context, now time.Time) error {
	if _, err := s.DB.ExecContext(ctx, `UPDATE journal_audio_stories SET state='failed',problem='unavailable',lease_until=NULL
 WHERE state='running' AND lease_until<=?`, now); err != nil {
		return err
	}
	for {
		res, err := s.DB.ExecContext(ctx, `DELETE FROM journal_audio_stories WHERE expires_at<=? LIMIT 50`, now)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n < 50 {
			return err
		}
	}
}

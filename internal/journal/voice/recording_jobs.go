package voice

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/attestation"
)

type RecordingJobState string

const (
	RecordingUploaded   RecordingJobState = "uploaded"
	RecordingSubmitting RecordingJobState = "submitting"
	RecordingProcessing RecordingJobState = "processing"
	RecordingOrganizing RecordingJobState = "organizing"
	RecordingDrafting   RecordingJobState = "drafting"
	RecordingCompleted  RecordingJobState = "completed"
	RecordingFailed     RecordingJobState = "failed"
	RecordingCancelled  RecordingJobState = "cancelled"
)

// ProviderTaskID is persisted before any paid submission. Revision fences stop
// late workers from overwriting a newer retry/cancellation decision.
type RecordingJob struct {
	ID             string             `json:"id"`
	ProviderTaskID string             `json:"providerTaskID"`
	AudioHash      string             `json:"audioHash"`
	Milliseconds   int                `json:"milliseconds"`
	State          RecordingJobState  `json:"state"`
	Revision       int                `json:"revision"`
	UpdatedAt      time.Time          `json:"updatedAt"`
	Result         *RecordingAnalysis `json:"result,omitempty"`
	ErrorCode      string             `json:"errorCode,omitempty"`
	Manuscript     *Manuscript        `json:"manuscript,omitempty"`
	Draft          []byte             `json:"draft,omitempty"`
	owner          string
	wavBytes       int64
	createdAt      time.Time
	draftStyle     string
	principal      *attestation.Principal
	ip             string
}

// This store is private temporary processing storage, not journal sync/storage.
// The authenticated caller supplies owner; no client-supplied filesystem path
// is accepted. Processes sharing the same private filesystem use OS locks.
type RecordingJobStore struct {
	Manuscripts ManuscriptFeeds
	root        string
	now         func() time.Time
	cipher      RecordingCipher
}

func NewRecordingJobStore(root string, now func() time.Time) (*RecordingJobStore, error) {
	if root == "" {
		return nil, ErrInvalid
	}
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	if err := os.Chmod(root, 0700); err != nil {
		return nil, err
	}
	store := &RecordingJobStore{root: root, now: now}
	if err := store.Cleanup(); err != nil {
		return nil, err
	}
	return store, nil
}

type recordingJobDisk struct {
	RecordingJob
	Owner      string                 `json:"owner,omitempty"`
	WAVBytes   int64                  `json:"wavBytes,omitempty"`
	CreatedAt  time.Time              `json:"createdAt,omitempty"`
	DraftStyle string                 `json:"draftStyle,omitempty"`
	Principal  *attestation.Principal `json:"principal,omitempty"`
	IP         string                 `json:"ip,omitempty"`
}

func (s *RecordingJobStore) UseCipher(cipher RecordingCipher) { s.cipher = cipher }

func (s *RecordingJobStore) prefix(owner, id string) (string, error) {
	parsed, err := uuid.Parse(id)
	if owner == "" || err != nil || len(id) != 36 {
		return "", ErrInvalid
	}
	if err := s.checkOwner(owner); err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(owner))
	return filepath.Join(s.root, hex.EncodeToString(digest[:])+"-"+parsed.String()), nil
}
func (s *RecordingJobStore) read(path string) (RecordingJob, error) {
	file, err := os.Open(path + ".json")
	if err != nil {
		return RecordingJob{}, err
	}
	defer file.Close()
	const overhead = 32
	raw, err := io.ReadAll(io.LimitReader(file, maxRecordingResponseBytes+overhead+1))
	if err != nil || len(raw) > maxRecordingResponseBytes+overhead {
		return RecordingJob{}, ErrInvalid
	}
	if bytes.HasPrefix(raw, []byte("JREC")) {
		if s.cipher == nil || len(raw) <= overhead {
			return RecordingJob{}, ErrInvalid
		}
		raw, err = s.cipher.Decrypt(raw[16:], raw[4:16], []byte("journal-recording-state:"+filepath.Base(path)))
		if err != nil {
			return RecordingJob{}, err
		}
	}
	var saved recordingJobDisk
	if json.Unmarshal(raw, &saved) != nil {
		return RecordingJob{}, ErrInvalid
	}
	job := saved.RecordingJob
	job.owner, job.wavBytes, job.createdAt, job.draftStyle = saved.Owner, saved.WAVBytes, saved.CreatedAt, saved.DraftStyle
	job.principal, job.ip = saved.Principal, saved.IP
	if job.createdAt.IsZero() {
		job.createdAt = job.UpdatedAt
	}
	if _, err := uuid.Parse(job.ID); err != nil {
		return job, ErrInvalid
	}
	if _, err := uuid.Parse(job.ProviderTaskID); err != nil {
		return job, ErrInvalid
	}
	digest, err := hex.DecodeString(job.AudioHash)
	if err != nil || len(digest) != 32 || job.Revision < 1 || (job.Milliseconds < 1 && job.State != RecordingCancelled) || job.Milliseconds > SessionMilliseconds || job.UpdatedAt.IsZero() || len(job.ErrorCode) > 128 {
		return job, ErrInvalid
	}
	switch job.State {
	case RecordingUploaded, RecordingSubmitting, RecordingProcessing, RecordingOrganizing, RecordingDrafting, RecordingCompleted, RecordingFailed, RecordingCancelled:
	default:
		return job, ErrInvalid
	}
	return job, nil
}
func (s *RecordingJobStore) Get(owner, id string) (RecordingJob, error) {
	unlock, err := s.lock()
	if err != nil {
		return RecordingJob{}, err
	}
	defer unlock()
	path, err := s.prefix(owner, id)
	if err != nil {
		return RecordingJob{}, err
	}
	return s.read(path)
}

// Upload hashes actual bytes and atomically publishes only validated canonical
// audio. Repeated IDs with identical bytes reuse the original provider task.
func (s *RecordingJobStore) Upload(ctx context.Context, owner, id string, input io.Reader) (RecordingJob, error) {
	return s.upload(ctx, owner, id, input, time.Time{}, "", nil, "")
}

func (s *RecordingJobStore) UploadAuthorized(ctx context.Context, principal attestation.Principal, ip, id string, input io.Reader, issued time.Time, style string) (RecordingJob, error) {
	if issued.IsZero() || s.cipher == nil || principal.AppID != "journal" || principal.KeyID == "" ||
		principal.DeviceID == "" || net.ParseIP(ip) == nil {
		return RecordingJob{}, ErrInvalid
	}
	return s.upload(ctx, principal.KeyID, id, input, issued, style, &principal, ip)
}

func (s *RecordingJobStore) upload(ctx context.Context, owner, id string, input io.Reader, issued time.Time, style string, principal *attestation.Principal, ip string) (RecordingJob, error) {
	path, err := s.prefix(owner, id)
	if err != nil {
		return RecordingJob{}, err
	}
	unlockCreation, err := s.lock()
	if err != nil {
		return RecordingJob{}, err
	}
	if err := s.checkOwner(owner); err != nil {
		unlockCreation()
		return RecordingJob{}, err
	}
	temp, err := os.CreateTemp(s.root, "upload-"+filepath.Base(path)+"-*")
	unlockCreation()
	if err != nil {
		return RecordingJob{}, err
	}
	defer os.Remove(temp.Name())
	defer temp.Close()
	digest := sha256.New()
	limited := io.LimitReader(input, SessionMilliseconds*64+45)
	header := make([]byte, 44)
	if _, err = io.ReadFull(limited, header); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return RecordingJob{}, ErrInvalid
		}
		return RecordingJob{}, err
	}
	audio := io.TeeReader(io.MultiReader(bytes.NewReader(header), limited), digest)
	n, err := writeRecordingAudio(temp, audio, s.cipher, filepath.Base(path))
	if err != nil {
		return RecordingJob{}, err
	}
	if err = ctx.Err(); err != nil {
		return RecordingJob{}, err
	}
	milliseconds := recordingWAVDuration(header, n)
	if milliseconds == 0 {
		return RecordingJob{}, ErrInvalid
	}
	sum := hex.EncodeToString(digest.Sum(nil))
	finish, err := lockRecordingFile(path+".execution.lock", true)
	if err != nil {
		return RecordingJob{}, err
	}
	defer finish()
	unlock, err := s.lock()
	if err != nil {
		return RecordingJob{}, err
	}
	defer unlock()
	if err := s.checkOwner(owner); err != nil {
		return RecordingJob{}, err
	}
	if !issued.IsZero() {
		if err = s.checkGrant(owner, issued); err != nil {
			return RecordingJob{}, err
		}
	}
	previous, err := s.read(path)
	if err == nil {
		if previous.State == RecordingCancelled {
			return RecordingJob{}, ErrConflict
		}
		if previous.AudioHash != sum || previous.draftStyle != style {
			return RecordingJob{}, ErrConflict
		}
		if previous.State == RecordingFailed {
			if err = temp.Sync(); err != nil {
				return RecordingJob{}, err
			}
			if err = temp.Close(); err != nil {
				return RecordingJob{}, err
			}
			if err = os.Rename(temp.Name(), path+".wav"); err != nil {
				return RecordingJob{}, err
			}
		}
		return previous, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return RecordingJob{}, err
	}
	if err = temp.Sync(); err != nil {
		return RecordingJob{}, err
	}
	if err = temp.Close(); err != nil {
		return RecordingJob{}, err
	}
	if err = os.Rename(temp.Name(), path+".wav"); err != nil {
		return RecordingJob{}, err
	}
	job := RecordingJob{ID: id, ProviderTaskID: uuid.NewString(), AudioHash: sum, Milliseconds: milliseconds,
		State: RecordingUploaded, Revision: 1, UpdatedAt: s.now(), createdAt: s.now(), wavBytes: n, draftStyle: style}
	if !issued.IsZero() {
		job.owner = owner
		job.principal, job.ip = principal, ip
	}
	if err = s.write(path, job); err != nil {
		return RecordingJob{}, err
	}
	return job, nil
}
func (s *RecordingJobStore) write(path string, job RecordingJob) error {
	data, err := json.Marshal(recordingJobDisk{RecordingJob: job, Owner: job.owner, WAVBytes: job.wavBytes,
		CreatedAt: job.createdAt, DraftStyle: job.draftStyle, Principal: job.principal, IP: job.ip})
	if err != nil {
		return err
	}
	if len(data) > maxRecordingResponseBytes {
		return ErrInvalid
	}
	if s.cipher != nil {
		ciphertext, nonce, err := s.cipher.Encrypt(data, []byte("journal-recording-state:"+filepath.Base(path)))
		if err != nil {
			return err
		}
		data = append(append([]byte("JREC"), nonce...), ciphertext...)
	}
	file, err := os.CreateTemp(s.root, "state-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err = file.Write(data); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	if err = os.Rename(file.Name(), path+".json"); err != nil {
		return err
	}
	dir, err := os.Open(s.root)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (s *RecordingJobStore) Advance(owner, id string, revision int, state RecordingJobState, result *RecordingAnalysis, errorCode string) (RecordingJob, error) {
	unlock, err := s.lock()
	if err != nil {
		return RecordingJob{}, err
	}
	defer unlock()
	path, err := s.prefix(owner, id)
	if err != nil {
		return RecordingJob{}, err
	}
	job, err := s.read(path)
	if err != nil {
		return job, err
	}
	if job.Revision != revision {
		return job, ErrConflict
	}
	allowed := map[RecordingJobState]map[RecordingJobState]bool{
		RecordingUploaded:   {RecordingSubmitting: true, RecordingFailed: true},
		RecordingSubmitting: {RecordingProcessing: true, RecordingOrganizing: true, RecordingCompleted: true, RecordingFailed: true},
		RecordingProcessing: {RecordingProcessing: true, RecordingOrganizing: true, RecordingCompleted: true, RecordingFailed: true},
		RecordingOrganizing: {RecordingDrafting: true, RecordingCompleted: true},
		RecordingDrafting:   {RecordingCompleted: true, RecordingOrganizing: true},
		// Retry always queries the persisted provider task before deciding to submit.
		RecordingFailed: {RecordingProcessing: true, RecordingCompleted: true, RecordingUploaded: true},
	}
	if job.State == RecordingFailed && state == RecordingUploaded && job.ErrorCode != "analysis_submission_missing" {
		return job, ErrInvalid
	}
	if !allowed[job.State][state] || len(errorCode) > 128 {
		return job, ErrInvalid
	}
	if state == RecordingCompleted || state == RecordingOrganizing || state == RecordingDrafting {
		if result == nil || result.TaskID != job.ProviderTaskID || absDuration(result.Milliseconds-job.Milliseconds) > 100 {
			return job, ErrInvalid
		}
		if err := (RecordingContext{Mode: "narrative", Analysis: *result}).Validate(result.Text); err != nil {
			return job, err
		}
	} else if result != nil {
		return job, ErrInvalid
	}
	job.State = state
	job.Result = result
	job.ErrorCode = errorCode
	job.Revision++
	job.UpdatedAt = s.now()
	if err = s.write(path, job); err != nil {
		return job, err
	}
	// Publish the result durably BEFORE deleting temporary audio. Cleanup can
	// repeat safely after a crash between these two operations.
	if state == RecordingCompleted || state == RecordingFailed || state == RecordingOrganizing {
		if err = os.Remove(path + ".wav"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return job, err
		}
	}
	return job, nil
}
func absDuration(value int) int {
	if value < 0 {
		return -value
	}
	return value
}

func (j RecordingJob) Expired(now time.Time) bool {
	return !now.Before(j.createdAt.Add(24*time.Hour)) || j.ErrorCode == "analysis_result_expired"
}

func (s *RecordingJobStore) AudioPath(owner, id string) (string, error) {
	unlock, err := s.lock()
	if err != nil {
		return "", err
	}
	defer unlock()
	path, err := s.prefix(owner, id)
	if err != nil {
		return "", err
	}
	job, err := s.read(path)
	if err != nil {
		return "", err
	}
	if job.State == RecordingCompleted || job.State == RecordingCancelled {
		return "", ErrInvalid
	}
	return path + ".wav", nil
}

// Cleanup is repeatable after process termination. Result content is a temporary
// delivery cache (24 hours), while its small identity/hash tombstone prevents
// accidental re-submission. The App owns the durable document/result.
func (s *RecordingJobStore) Cleanup() error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		path := filepath.Join(s.root, name)
		if strings.HasPrefix(name, "upload-") || strings.HasPrefix(name, "state-") {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if s.now().Sub(info.ModTime()) > time.Hour {
				if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
			continue
		}
		if strings.HasSuffix(name, ".wav") {
			prefix := strings.TrimSuffix(path, ".wav")
			if _, err := os.Stat(prefix + ".json"); errors.Is(err, os.ErrNotExist) {
				info, err := entry.Info()
				if err != nil {
					return err
				}
				if s.now().Sub(info.ModTime()) > time.Hour {
					if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
						return err
					}
				}
			}
			continue
		}
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		prefix := strings.TrimSuffix(path, ".json")
		if err := s.cleanupJob(prefix); err != nil {
			return err
		}
	}
	return nil
}

func (s *RecordingJobStore) cleanupJob(prefix string) error {
	finish, err := lockRecordingFile(prefix+".execution.lock", true)
	if errors.Is(err, ErrConflict) {
		return nil
	}
	if err != nil {
		return err
	}
	defer finish()
	job, err := s.read(prefix)
	if err != nil {
		return err
	}
	if s.now().Sub(job.createdAt) > 8*24*time.Hour && (job.owner != "" || job.State == RecordingCancelled) {
		return errors.Join(removeRecordingFile(prefix+".wav"), removeRecordingFile(prefix+".json"))
	}
	if job.State != RecordingCancelled && s.now().Sub(job.createdAt) > 24*time.Hour && (job.principal != nil || job.Result != nil || job.State != RecordingCompleted && job.State != RecordingFailed) {
		if job.State != RecordingCompleted {
			job.State = RecordingFailed
		}
		job.Result = nil
		job.Draft = nil
		job.Manuscript = nil
		job.principal, job.ip = nil, ""
		job.ErrorCode = "analysis_result_expired"
		job.Revision++
		job.UpdatedAt = s.now()
		if err = s.write(prefix, job); err != nil {
			return err
		}
	}
	if job.State == RecordingCompleted || job.State == RecordingFailed || job.State == RecordingCancelled {
		if err = os.Remove(prefix + ".wav"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

package voice

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

func (s *RecordingJobStore) ownerFence(owner string) (string, error) {
	if owner == "" {
		return "", ErrInvalid
	}
	sum := sha256.Sum256([]byte(owner))
	return filepath.Join(s.root, hex.EncodeToString(sum[:])+".deleted"), nil
}
func (s *RecordingJobStore) checkOwner(owner string) error {
	path, err := s.ownerFence(owner)
	if err != nil {
		return err
	}
	_, err = os.Lstat(path)
	if err == nil {
		return os.ErrNotExist
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// DeleteOwner fences future and in-flight writes before erasing private content.
// Lock files remain: removing one can split mutual exclusion across processes.
func (s *RecordingJobStore) DeleteOwner(owner string) error {
	fence, err := s.ownerFence(owner)
	if err != nil {
		return err
	}
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	marker, err := os.CreateTemp(s.root, "state-")
	if err != nil {
		return err
	}
	defer os.Remove(marker.Name())
	defer marker.Close()
	if err = marker.Sync(); err != nil {
		return err
	}
	if err = marker.Close(); err != nil {
		return err
	}
	if err = os.Rename(marker.Name(), fence); err != nil {
		return err
	}
	dir, err := os.Open(s.root)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err = dir.Sync(); err != nil {
		return err
	}
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return err
	}
	prefix := strings.TrimSuffix(filepath.Base(fence), ".deleted") + "-"
	for _, entry := range entries {
		ownedContent := strings.HasPrefix(entry.Name(), prefix) && (strings.HasSuffix(entry.Name(), ".json") || strings.HasSuffix(entry.Name(), ".wav"))
		if !entry.IsDir() && (ownedContent || strings.HasPrefix(entry.Name(), "upload-"+prefix)) {
			if err = os.Remove(filepath.Join(s.root, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return dir.Sync()
}

func removeRecordingFile(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (s *RecordingJobStore) checkGrant(owner string, issued time.Time) error {
	fence, err := s.ownerFence(owner)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(fence + ".revoked")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	at, err := time.Parse(time.RFC3339Nano, string(raw))
	if err != nil {
		return err
	}
	if !issued.After(at) {
		return ErrConflict
	}
	return nil
}

func (s *RecordingJobStore) Cancel(owner, id string) (RecordingJob, error) {
	unlock, err := s.lock()
	if err != nil {
		return RecordingJob{}, err
	}
	defer unlock()
	path, err := s.prefix(owner, id)
	if err != nil {
		return RecordingJob{}, err
	}
	return s.cancel(path, owner, id)
}

func (s *RecordingJobStore) cancel(path, owner, id string) (RecordingJob, error) {
	job, err := s.read(path)
	if errors.Is(err, os.ErrNotExist) {
		job = RecordingJob{ID: id, ProviderTaskID: uuid.NewString(), AudioHash: strings.Repeat("0", 64),
			owner: owner, createdAt: s.now()}
	} else if err != nil {
		return RecordingJob{}, err
	}
	if job.State != RecordingCancelled {
		job.Manuscript = nil
		job.State, job.Result, job.Draft, job.ErrorCode = RecordingCancelled, nil, nil, ""
		job.principal, job.ip = nil, ""
		job.UpdatedAt = s.now()
		job.Revision++
		if err := s.write(path, job); err != nil {
			return job, err
		}
	}
	s.Manuscripts.cancel(owner, id)
	return job, removeRecordingFile(path + ".wav")
}

// Withdrawal fences previously issued upload credentials without blocking a later grant.
func (s *RecordingJobStore) Withdraw(owner string) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	fence, err := s.ownerFence(owner)
	if err != nil {
		return err
	}
	if err := os.WriteFile(fence+".revoked", []byte(s.now().UTC().Format(time.RFC3339Nano)), 0600); err != nil {
		return err
	}
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return err
	}
	prefix := strings.TrimSuffix(filepath.Base(fence), ".deleted") + "-"
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".json")
		if _, err := s.cancel(filepath.Join(s.root, strings.TrimSuffix(name, ".json")), owner, id); err != nil {
			return err
		}
	}
	return nil
}

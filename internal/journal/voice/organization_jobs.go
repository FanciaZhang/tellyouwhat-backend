package voice

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/attestation"
	"github.com/tellyouwhat/backend/internal/costcontrol"
	journalcontracts "github.com/tellyouwhat/backend/internal/journal/contracts"
	"github.com/tellyouwhat/backend/internal/lifecycle"
	"github.com/tellyouwhat/backend/internal/promptconfig"
	"github.com/tellyouwhat/backend/internal/quota"
)

var ErrOrganizationNotFound = errors.New("organization task not found")
var ErrOrganizationConflict = errors.New("organization task changed")
var ErrOrganizationExpired = errors.New("organization task expired")

// Leave time for settlement before the platform's 15-minute cost lease
// expires. A complete recording can take several minutes to render.
const (
	organizationTimeout        = 14 * time.Minute
	organizationLease          = organizationTimeout + time.Minute
	organizationTimeoutSeconds = int(organizationTimeout / time.Second)
)

type OrganizationJob struct {
	IP                                            string
	Principal                                     attestation.Principal
	ID, OwnerID, Digest, State, Problem           string
	Revision                                      uint64
	CreatedAt, ExpiresAt, AvailableAt, LeaseUntil time.Time
	Plan                                          *OrganizationPlan
	Progress                                      OrganizationState
	Policy                                        *promptconfig.Revision
	Metadata                                      bool
	PostMetadata                                  bool
	PostOptions                                   *postOrganizationOptions `json:",omitempty"`
	MetadataInput                                 *journalcontracts.OrganizeRequest
	MetadataResult                                *journalcontracts.OrganizeResponse
}

type OrganizationStore interface {
	Create(context.Context, OrganizationJob) (OrganizationJob, error)
	Get(context.Context, string, string) (OrganizationJob, error)
	Save(context.Context, OrganizationJob, uint64) error
	Pending(context.Context, time.Time, int) ([][2]string, error)
	ForgetOwner(context.Context, string) error
}

type OrganizationService struct {
	Manuscripts     ManuscriptFeeds
	Feeds           *WrittenFeeds
	Store           OrganizationStore
	Model           Rewriter
	Prompts         *promptconfig.Cache
	Authorize       func(context.Context, string) bool
	Admit           RewriteAdmission
	Usage           func(context.Context, string, string, RewriteResult)
	Now             func() time.Time
	ExecuteMetadata func(context.Context, OrganizationJob) (*journalcontracts.OrganizeResponse, string, string)
}

func (s *OrganizationService) Create(ctx context.Context, principal attestation.Principal, id, digest string, data []byte, ip string) (OrganizationJob, error) {
	owner := principal.KeyID
	hash := sha256.Sum256(data)
	if s.Store == nil || s.Model == nil || s.Now == nil || principal.AppID != "journal" || principal.DeviceID == "" || net.ParseIP(ip) == nil || strings.TrimSpace(owner) == "" || len(owner) > 512 || uuid.Validate(id) != nil || id != strings.ToLower(id) ||
		len(data) == 0 || len(data) > MaxOrganizationBytes || digest != hex.EncodeToString(hash[:]) {
		return OrganizationJob{}, ErrInvalid
	}
	if s.Authorize == nil || !s.Authorize(ctx, owner) {
		return OrganizationJob{}, ErrInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var plan OrganizationPlan
	if err := decoder.Decode(&plan); err != nil {
		return OrganizationJob{}, ErrInvalid
	}
	if decoder.Decode(new(any)) != io.EOF || plan.Validate() != nil {
		return OrganizationJob{}, ErrInvalid
	}
	now := s.Now()
	job := OrganizationJob{Principal: principal, IP: ip, ID: id, OwnerID: owner, Digest: digest, State: "queued", Revision: 1, CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour), AvailableAt: now, Plan: &plan}
	if plan.Version == OrganizationVersion {
		job.Progress.TotalFragments = plan.fragmentCount()
	}
	if s.Prompts != nil {
		policy, err := s.Prompts.CurrentJournalText()
		if err != nil {
			return OrganizationJob{}, err
		}
		job.Policy = &policy
	}
	existing, err := s.Store.Create(ctx, job)
	if err == nil && !s.Now().Before(existing.ExpiresAt) {
		return OrganizationJob{}, ErrOrganizationExpired
	}
	if err == nil && plan.Version == WrittenVersion && existing.State == "queued" {
		select {
		case s.Feeds.ready() <- struct{}{}:
		default:
		}
	}
	return existing, err
}

func (s *OrganizationService) Get(ctx context.Context, owner, id string) (OrganizationJob, error) {
	job, err := s.Store.Get(ctx, owner, id)
	if err != nil {
		return job, err
	}
	if !s.Now().Before(job.ExpiresAt) && job.State != "expired" {
		previous := job.Revision
		job.Revision++
		job.State = "expired"
		job.Plan = nil
		job.MetadataInput = nil
		job.MetadataResult = nil
		job.Policy = nil
		job.Progress = OrganizationState{}
		if err := s.Store.Save(ctx, job, previous); err != nil {
			return OrganizationJob{}, err
		}
	}
	return job, nil
}

func (s *OrganizationService) Retry(ctx context.Context, owner, id string, revision uint64) (OrganizationJob, error) {
	job, err := s.Get(ctx, owner, id)
	if err != nil {
		return job, err
	}
	if job.Revision != revision || job.Plan == nil || job.Plan.Version == FinalOrganizationVersion || job.Plan.Version == WrittenVersion || (job.State != "failed" && job.State != "uncertain") {
		return OrganizationJob{}, ErrOrganizationConflict
	}
	if s.Authorize == nil || !s.Authorize(ctx, owner) {
		return OrganizationJob{}, ErrInvalid
	}
	previous := job.Revision
	job.Revision++
	job.State = "queued"
	job.Problem = ""
	job.Progress.InvalidResultRetries = 0
	job.LeaseUntil = time.Time{}
	job.AvailableAt = s.Now()
	return job, s.Store.Save(ctx, job, previous)
}

func (s *OrganizationService) Cancel(ctx context.Context, principal attestation.Principal, id string, revision uint64) (OrganizationJob, error) {
	return s.cancel(ctx, principal, id, revision, false)
}

func (s *OrganizationService) CancelMetadata(ctx context.Context, principal attestation.Principal, id string) (OrganizationJob, error) {
	return s.cancel(ctx, principal, id, 1, true)
}

func (s *OrganizationService) cancel(ctx context.Context, principal attestation.Principal, id string, revision uint64, metadata bool) (OrganizationJob, error) {
	owner := principal.KeyID
	if revision == 0 || s.Now == nil || principal.AppID != "journal" || owner == "" || uuid.Validate(id) != nil {
		return OrganizationJob{}, ErrInvalid
	}
	// A task ID never changes input; cancelling it includes newer worker progress.
	for range 4 {
		job, err := s.Get(ctx, owner, id)
		if errors.Is(err, ErrOrganizationNotFound) {
			// An in-flight create must not resurrect a task cancelled before its receipt.
			now := s.Now()
			job = OrganizationJob{Principal: principal, ID: id, OwnerID: owner, Digest: strings.Repeat("0", 64), Metadata: metadata, State: "cancelled", Revision: 1, CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour), AvailableAt: now}
			job, err = s.Store.Create(ctx, job)
			if errors.Is(err, ErrOrganizationConflict) {
				continue
			}
			return job, err
		}
		if err != nil {
			return job, err
		}
		if job.Metadata != metadata {
			return OrganizationJob{}, ErrOrganizationNotFound
		}
		if job.State == "cancelled" || job.State == "expired" {
			return job, nil
		}
		previous := job.Revision
		job.Revision++
		job.State = "cancelled"
		job.Plan = nil
		job.MetadataInput = nil
		job.MetadataResult = nil
		job.Policy = nil
		job.Progress = OrganizationState{}
		job.LeaseUntil = time.Time{}
		err = s.Store.Save(ctx, job, previous)
		if err == nil {
			s.Manuscripts.cancel(owner, id)
		}
		if err == nil && s.Feeds != nil {
			if v, ok := s.Feeds.active.LoadAndDelete([2]string{owner, id}); ok {
				v.(*writtenFeed).cancel()
			}
		}
		if !errors.Is(err, ErrOrganizationConflict) {
			return job, err
		}
	}
	return OrganizationJob{}, ErrOrganizationConflict
}

// One bounded batch per claim gives other recordings a turn between model calls.
func (s *OrganizationService) Process(ctx context.Context, owner, id string) error {
	job, err := s.Get(ctx, owner, id)
	if err != nil {
		return err
	}
	dictation := job.Plan != nil && job.Plan.Source == dictationSource
	reviewing := dictation && job.Progress.Manuscript != nil && job.Progress.Manuscript.Draft != ""
	if job.State == "running" && !s.Now().Before(job.LeaseUntil) {
		if reviewing {
			if s.Authorize == nil || !s.Authorize(ctx, owner) {
				_, err := s.Cancel(ctx, job.Principal, id, job.Revision)
				return err
			}
			return s.deliverFirstPass(ctx, job)
		}
		previous := job.Revision
		job.Revision++
		job.State = "uncertain"
		job.Problem = "voice_rewrite_interrupted"
		if job.Metadata {
			job.Problem = "metadata_execution_interrupted"
			job.MetadataInput = nil
			job.Policy = nil
		}
		return s.Store.Save(ctx, job, previous)
	}
	if job.Metadata {
		return s.processMetadata(ctx, job)
	}
	if job.State != "queued" || job.Plan == nil || s.Now().Before(job.AvailableAt) {
		return nil
	}
	if s.Authorize == nil || !s.Authorize(ctx, owner) {
		previous := job.Revision
		job.Revision++
		job.State = "cancelled"
		job.Problem = "voice_access_required"
		job.Plan = nil
		job.Policy = nil
		job.Progress = OrganizationState{}
		return s.Store.Save(ctx, job, previous)
	}
	work, err := job.Progress.Work(*job.Plan)
	if err != nil {
		return err
	}
	if s.Admit == nil {
		return ErrInvalid
	}
	frozen := ctx
	if job.Policy != nil {
		frozen = promptconfig.WithRevision(frozen, *job.Policy)
	}
	previous := job.Revision
	job.Revision++
	job.State = "running"
	started := s.Now()
	job.LeaseUntil = started.Add(organizationLease)
	if err := s.Store.Save(ctx, job, previous); err != nil {
		return err
	}
	claimed := job.Revision
	release, err := s.Admit(frozen, job.Principal, job.IP)
	if err != nil {
		if reviewing {
			return s.deliverFirstPass(ctx, job)
		}
		previous := job.Revision
		job.Revision++
		job.State = "queued"
		job.LeaseUntil = time.Time{}
		job.Problem = "voice_organization_unavailable"
		job.AvailableAt = s.Now().Add(5 * time.Second)
		if errors.Is(err, quota.ErrExceeded) {
			// A rate or concurrency slot can become available while the App is away.
			job.Problem = "voice_session_busy"
		}
		if errors.Is(err, quota.ErrInvalidIdentity) {
			job.State = "failed"
		}
		if code := serviceClientCode(err); code != "" && code != "voice_session_busy" {
			job.State, job.Problem = "failed", code
		}
		if job.State == "failed" && job.Plan.Version == FinalOrganizationVersion {
			job.Progress.Omitted = nil
		}
		return s.Store.Save(ctx, job, previous)
	}
	if release == nil {
		return ErrInvalid
	}
	call, stop := context.WithTimeout(costcontrol.WithAccess(frozen, owner, true), organizationTimeout)
	written := job.Plan.Version == WrittenVersion
	if written {
		// Wake subscribers after the authoritative state has been committed.
		detach := s.attachWritten(call, &job, &work.Snapshot, stop)
		defer detach()
		if work.Snapshot.invalidResultRetries > 0 && job.Progress.Written != nil {
			// A new draft cannot append deltas to the previous attempt's preview.
			work.Snapshot.publishWritten = nil
		}
	}
	var manuscript *Manuscript
	if dictation {
		var detach func()
		manuscript, detach = s.Manuscripts.attach(owner, id, job.Progress.Manuscript, &work.Snapshot, stop)
		defer detach()
	}
	result, callErr := s.Model.Rewrite(call, work.Snapshot, 0)
	stop()
	release()
	if s.Usage != nil {
		s.Usage(ctx, owner, uuid.NewSHA1(uuid.NameSpaceOID, []byte(id+"/"+strconv.FormatUint(claimed, 10))).String(), result)
	}
	current, err := s.Store.Get(ctx, owner, id)
	if err != nil {
		return err
	}
	// A cancellation/deletion is final even when the provider finishes later.
	if current.Revision != claimed || current.State != "running" {
		return nil
	}
	if s.Authorize == nil || !s.Authorize(ctx, owner) {
		_, err := s.Cancel(ctx, job.Principal, id, claimed)
		return err
	}
	if reviewing && usableRecordingDraft(result, callErr) == nil {
		current.Progress.Manuscript = manuscript
		return s.deliverFirstPass(ctx, current)
	}
	current.Revision++
	current.LeaseUntil = time.Time{}
	current.AvailableAt = s.Now()
	final := job.Plan.Version == FinalOrganizationVersion
	if written {
		current.Progress.Sequence = job.Progress.Sequence + 1
		current.Progress.Written = job.Progress.Written
		switch {
		case callErr == nil && result.Written != nil && result.Written.Version == WrittenVersion:
			current.State, current.Problem = "succeeded", ""
			current.Progress.Written = result.Written
		case errors.Is(callErr, costcontrol.ErrConcurrencyExceeded):
			current.State, current.Problem = "queued", rewriteClientCode(callErr)
			current.AvailableAt = s.Now().Add(3 * time.Second)
		case result.Diagnostics.Stage == "http_transport" || result.Diagnostics.Stage == "read_http_response" || ctx.Err() != nil:
			current.State, current.Problem = "uncertain", "voice_rewrite_interrupted"
		case job.Plan.Sections[0].WritingStyle != writtenProofreadStyle &&
			current.Progress.InvalidResultRetries < maxWrittenRetries && retryableWrittenResult(result, callErr):
			current.Progress.InvalidResultRetries++
			current.State, current.Problem = "queued", ""
		default:
			current.State, current.Problem = "failed", rewriteClientCode(callErr)
			if job.Plan.Sections[0].WritingStyle != writtenProofreadStyle {
				current.Progress.Written = nil
			}
			if callErr == nil || result.Diagnostics.ValidationCode != "" {
				current.Problem = "voice_rewrite_invalid_result"
			}
		}
		if current.State != "queued" {
			current.Plan = nil
			current.Policy = nil
		}
		err = s.Store.Save(ctx, current, claimed)
		if err == nil {
			mode := "rewrite"
			if job.Plan.Sections[0].WritingStyle == writtenProofreadStyle {
				mode = "proofread"
			}
			slog.InfoContext(ctx, "journal written task settled", "mode", mode, "attempt", work.Snapshot.invalidResultRetries+1, "state", current.State, "queue_ms", started.Sub(job.AvailableAt).Milliseconds(), "elapsed_ms", s.Now().Sub(job.CreatedAt).Milliseconds(), "stage", result.Diagnostics.Stage, "validation_code", result.Diagnostics.ValidationCode, "problem", current.Problem)
		}
		return err
	}
	var invalidResult, completedBatch bool
	switch {
	case callErr == nil:
		if final {
			if value := result.FinalOrganization; value != nil && len(value.Revisions) > 0 && value.Version == FinalOrganizationVersion {
				current.Progress.Results = value.Revisions
				current.Progress.FinalMetadata = &value.Metadata
				current.Progress.PreservedSource = value.PreservedSource
			} else {
				invalidResult = true
			}
		} else {
			invalidResult = current.Progress.Advance(*current.Plan, work, result.Polish) != nil
		}
		completedBatch = !invalidResult
	case result.Diagnostics.Stage == "http_transport" || result.Diagnostics.Stage == "read_http_response" || ctx.Err() != nil:
		current.State, current.Problem = "uncertain", "voice_rewrite_interrupted"
	case errors.Is(callErr, costcontrol.ErrConcurrencyExceeded):
		current.State, current.Problem = "queued", rewriteClientCode(callErr)
		current.AvailableAt = s.Now().Add(3 * time.Second)
	case strings.HasPrefix(result.Diagnostics.Stage, "validate_polish"),
		final && (result.Diagnostics.Stage == "validate_final_organization" || result.Diagnostics.Stage == "decode_provider_envelope" || result.Diagnostics.Stage == "response_too_large"),
		result.Diagnostics.Stage == "provider_completion_status" && result.Diagnostics.ProviderStatus == "incomplete":
		invalidResult = true
	default:
		current.State, current.Problem = "failed", rewriteClientCode(callErr)
	}
	if invalidResult {
		current.Problem = "voice_rewrite_invalid_result"
		if current.Progress.InvalidResultRetries == 0 {
			current.Progress.InvalidResultRetries++
			if final {
				current.Progress.Omitted = result.finalOmissions
			}
			current.State = "queued"
			current.AvailableAt = s.Now().Add(time.Second)
		} else if final {
			current.State = "failed"
			current.Plan = nil
			current.Policy = nil
		} else if current.Progress.Advance(*current.Plan, work, work.preservingSource()) == nil {
			current.Progress.PreservedSource = true
			completedBatch = true
		} else {
			current.State = "failed"
		}
	}
	if completedBatch && dictation {
		current.Progress.Manuscript = manuscript
		if !reviewing && strings.TrimSpace(result.OutputText) != "" {
			manuscript.Draft, manuscript.Stage = result.OutputText, "reviewing"
			current.State, current.Problem = "queued", ""
			current.Progress.InvalidResultRetries = 0
			return s.Store.Save(ctx, current, claimed)
		}
		manuscript.settle(true, result.OutputText)
	}
	if completedBatch {
		current.State, current.Problem = "queued", ""
		if final || current.Progress.Section == len(current.Plan.Sections) {
			current.State = "succeeded"
			if current.Progress.PreservedSource {
				current.Problem = "voice_organization_preserved_source"
			}
			current.Plan = nil
			current.Policy = nil
		}
	}
	if final && current.State != "queued" {
		current.Progress.Omitted = nil
	}
	// Deployment draining keeps this root context alive through settlement.
	return s.Store.Save(ctx, current, claimed)
}

func retryableWrittenResult(result RewriteResult, err error) bool {
	switch result.Diagnostics.Stage {
	case "validate_written", "decode_provider_envelope", "response_too_large":
		return true
	case "validate_written_stream":
		return result.Diagnostics.ValidationCode != "written_provider_refused"
	case "provider_completion_status":
		return result.Diagnostics.ProviderStatus == "incomplete" && result.Diagnostics.ProviderErrorCode == "max_output_tokens"
	default:
		return err == nil && (result.Written == nil || result.Written.Version != WrittenVersion)
	}
}

func (s *OrganizationService) Run(ctx context.Context) {
	var workers sync.WaitGroup
	for i := 0; i < 2; i++ {
		workers.Add(1)
		go func() { defer workers.Done(); s.run(ctx) }()
	}
	workers.Wait()
}

func (s *OrganizationService) run(ctx context.Context) {
	for lifecycle.Wait(ctx) {
		jobs, err := s.Store.Pending(ctx, s.Now(), 16)
		if err != nil && ctx.Err() == nil {
			slog.Warn("Journal voice organization queue unavailable")
		}
		for _, job := range jobs {
			done, admitted := lifecycle.Begin(ctx)
			if !admitted {
				return
			}
			err := s.Process(ctx, job[0], job[1])
			done()
			if err != nil && !errors.Is(err, ErrOrganizationConflict) && !errors.Is(err, ErrOrganizationNotFound) && ctx.Err() == nil {
				slog.Warn("Journal voice organization settlement unavailable")
			}
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.Feeds.ready():
			timer.Stop()
		case <-timer.C:
		}
	}
}

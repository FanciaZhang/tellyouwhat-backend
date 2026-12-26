package voice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/attestation"
	journalcontracts "github.com/tellyouwhat/backend/internal/journal/contracts"
	"github.com/tellyouwhat/backend/internal/promptconfig"
)

// OrganizeRequest deliberately hides server-selected switches from public
// JSON. Bind them to the job digest and keep them across queue round trips.
type postOrganizationOptions struct {
	GenerateTitle                  bool
	IllustrationSuggestionsEnabled bool
}

func (s *OrganizationService) CreateMetadata(ctx context.Context, principal attestation.Principal, input journalcontracts.OrganizeRequest, ip string) (OrganizationJob, error) {
	if s.Store == nil || s.Now == nil || s.ExecuteMetadata == nil || principal.AppID != "journal" || principal.KeyID == "" ||
		principal.DeviceID == "" || net.ParseIP(ip) == nil || uuid.Validate(input.RequestID) != nil || input.Validate() != nil ||
		input.PostOrganization != (input.GenerateTitle || input.IllustrationSuggestionsEnabled) {
		return OrganizationJob{}, ErrInvalid
	}
	var post *postOrganizationOptions
	if input.PostOrganization {
		post = &postOrganizationOptions{input.GenerateTitle, input.IllustrationSuggestionsEnabled}
	}
	data, err := json.Marshal(struct {
		journalcontracts.OrganizeRequest
		PostOptions *postOrganizationOptions `json:",omitempty"`
	}{input, post})
	if err != nil {
		return OrganizationJob{}, err
	}
	digest := sha256.Sum256(data)
	now := s.Now()
	job := OrganizationJob{Principal: principal, IP: ip, ID: input.RequestID, OwnerID: principal.KeyID,
		Digest: hex.EncodeToString(digest[:]), State: "queued", Revision: 1, CreatedAt: now,
		ExpiresAt: now.Add(24 * time.Hour), AvailableAt: now, Metadata: true, PostMetadata: input.PostOrganization, PostOptions: post, MetadataInput: &input}
	if s.Prompts != nil {
		revision, err := s.Prompts.CurrentJournalText()
		if err != nil {
			return OrganizationJob{}, err
		}
		job.Policy = &revision
	}
	existing, err := s.Store.Create(ctx, job)
	if err == nil && !now.Before(existing.ExpiresAt) {
		return OrganizationJob{}, ErrOrganizationExpired
	}
	return existing, err
}

func (s *OrganizationService) processMetadata(ctx context.Context, job OrganizationJob) error {
	if job.State != "queued" || job.MetadataInput == nil || s.Now().Before(job.AvailableAt) || s.ExecuteMetadata == nil {
		return nil
	}
	previous := job.Revision
	job.Revision++
	job.State = "running"
	job.LeaseUntil = s.Now().Add(5 * time.Minute)
	if err := s.Store.Save(ctx, job, previous); err != nil {
		return err
	}

	work, stop := context.WithTimeout(ctx, 4*time.Minute)
	defer stop()
	if job.Policy != nil {
		work = promptconfig.WithRevision(work, *job.Policy)
	}
	if job.PostMetadata && (job.PostOptions == nil || !job.PostOptions.GenerateTitle && !job.PostOptions.IllustrationSuggestionsEnabled) {
		// Never send a title/scene request to the tags and books model.
		job.State, job.Problem = "failed", "metadata_options_unavailable"
	} else {
		if job.PostMetadata {
			input := *job.MetadataInput
			input.PostOrganization = true
			input.GenerateTitle = job.PostOptions.GenerateTitle
			input.IllustrationSuggestionsEnabled = job.PostOptions.IllustrationSuggestionsEnabled
			job.MetadataInput = &input
		}
		job.MetadataResult, job.State, job.Problem = s.ExecuteMetadata(work, job)
	}

	claimed := job.Revision
	job.Revision++
	job.LeaseUntil = time.Time{}
	job.MetadataInput = nil
	job.Policy = nil
	return s.Store.Save(ctx, job, claimed)
}

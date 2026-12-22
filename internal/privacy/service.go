package privacy

import (
	"context"
	"errors"
	"time"

	"github.com/tellyouwhat/backend/internal/attestation"
)

const (
	AdultScope                         = "adult"
	Age14PlusScope                     = "age_14_plus"
	HealthEligibilityScope             = "health_eligibility"
	HealthGeneralDocumentVersion       = "2026-10-01"
	HealthICloudDocumentVersion        = "2026-10-10"
	HealthCurrentDocumentVersion       = "2026-10-17"
	GuardianConsentScope               = "guardian_consent"
	PrivacyTermsScope                  = "privacy_and_terms"
	LifetimeBYOKScope                  = "lifetime_byok"
	ManagedAIScope                     = "managed_subscription"
	FreeRecognitionScope               = "free_managed_recognition"
	SensitiveHealthScope               = "sensitive_health_ai"
	JournalIllustrationScope           = "journal_illustration"
	JournalCloudAIDocumentVersion      = "2026-12-22.2"
	JournalIllustrationDocumentVersion = JournalCloudAIDocumentVersion
	JournalReadAloudScope              = "journal_read_aloud"
	JournalReadAloudDocumentVersion    = JournalCloudAIDocumentVersion

	GeneralDocumentVersion = "2026-08-24"
	AIDocumentVersion      = "2026-08-24"
)

var ErrInvalidConsent = errors.New("invalid privacy consent")
var ErrConsentUnavailable = errors.New("privacy consent status unavailable")

type Consent struct {
	Scope           string `json:"scope"`
	DocumentVersion string `json:"documentVersion"`
	Granted         bool   `json:"granted"`
}

type Record struct {
	KeyID           string
	DeviceID        string
	Scope           string
	DocumentVersion string
	Granted         bool
	RecordedAt      time.Time
}

type Repository interface {
	RecordConsents(context.Context, []Record) error
	PlanDeletion(context.Context, attestation.Principal) (DeletionPlan, error)
	DeletePrincipal(context.Context, attestation.Principal) error
	DeletionCompleted(context.Context, DeletionReceipt) (bool, error)
	DeletePrincipalWithReceipt(context.Context, attestation.Principal, DeletionReceipt) error
}

type ConsentReader interface {
	HasGrantedConsents(context.Context, string, []Consent) (bool, error)
}

type DeletionPlan struct {
	Principals     []attestation.Principal
	MediaObjectIDs []string
}

type ObjectCleaner interface {
	DeleteObject(context.Context, string) error
}

type CacheCleaner interface {
	DeletePrincipal(context.Context, attestation.Principal) error
}

type Service struct {
	repository Repository
	objects    ObjectCleaner
	cache      CacheCleaner
	now        func() time.Time
}

func NewService(repository Repository, objects ObjectCleaner, cache CacheCleaner, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{repository: repository, objects: objects, cache: cache, now: now}
}

func (service *Service) RecordConsents(ctx context.Context, principal attestation.Principal, values []Consent) (time.Time, error) {
	if service == nil || service.repository == nil || principal.KeyID == "" || principal.DeviceID == "" || len(values) == 0 || len(values) > 8 {
		return time.Time{}, ErrInvalidConsent
	}
	if principal.AppID == "journal" {
		for _, value := range values {
			if IsJournalCloudAIScope(value.Scope) && !ValidJournalCloudAIConsents(values) {
				return time.Time{}, ErrInvalidConsent
			}
		}
	}

	recordedAt := service.now().UTC().Truncate(time.Microsecond)
	records := make([]Record, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if (value.Scope == Age14PlusScope || value.Scope == GuardianConsentScope || (value.Scope == PrivacyTermsScope && value.DocumentVersion != GeneralDocumentVersion)) && principal.AppID != "health" {
			return time.Time{}, ErrInvalidConsent
		}
		if !validConsent(value, principal.AppID) || ((value.Scope == JournalIllustrationScope || value.Scope == JournalReadAloudScope) && principal.AppID != "journal") {
			return time.Time{}, ErrInvalidConsent
		}
		key := value.Scope + "\x00" + value.DocumentVersion
		if _, exists := seen[key]; exists {
			return time.Time{}, ErrInvalidConsent
		}
		seen[key] = struct{}{}
		records = append(records, Record{
			KeyID: principal.KeyID, DeviceID: principal.DeviceID, Scope: value.Scope,
			DocumentVersion: value.DocumentVersion, Granted: value.Granted, RecordedAt: recordedAt,
		})
	}
	if err := service.repository.RecordConsents(ctx, records); err != nil {
		return time.Time{}, err
	}
	return recordedAt, nil
}

func (service *Service) HasRequiredConsents(
	ctx context.Context,
	principal attestation.Principal,
	scopes []string,
) (bool, error) {
	if service == nil || principal.KeyID == "" || len(scopes) == 0 {
		return false, ErrConsentUnavailable
	}
	reader, ok := service.repository.(ConsentReader)
	if !ok {
		return false, ErrConsentUnavailable
	}
	if principal.AppID == "journal" {
		for _, scope := range scopes {
			if IsJournalCloudAIScope(scope) {
				// The consent is a single decision even when a feature asks for one scope.
				scopes = append(append([]string{}, scopes...), ManagedAIScope, JournalIllustrationScope, JournalReadAloudScope)
				break
			}
		}
	}

	requirements := make([]Consent, 0, len(scopes))
	healthEligibility := false
	seen := make(map[string]struct{}, len(scopes))
	for _, scope := range scopes {
		if _, exists := seen[scope]; exists {
			continue
		}
		seen[scope] = struct{}{}
		if scope == HealthEligibilityScope {
			if principal.AppID != "health" {
				return false, ErrInvalidConsent
			}
			healthEligibility = true
			continue
		}
		requirement := Consent{Scope: scope, Granted: true}
		switch scope {
		case JournalReadAloudScope:
			if principal.AppID != "journal" {
				return false, ErrInvalidConsent
			}
			requirement.DocumentVersion = JournalReadAloudDocumentVersion
		case JournalIllustrationScope:
			if principal.AppID != "journal" {
				return false, ErrInvalidConsent
			}
			requirement.DocumentVersion = JournalIllustrationDocumentVersion
		case AdultScope, PrivacyTermsScope:
			requirement.DocumentVersion = GeneralDocumentVersion
		case ManagedAIScope:
			requirement.DocumentVersion = AIDocumentVersion
			if principal.AppID == "journal" {
				requirement.DocumentVersion = JournalCloudAIDocumentVersion
			}
		case LifetimeBYOKScope, FreeRecognitionScope, SensitiveHealthScope:
			requirement.DocumentVersion = AIDocumentVersion
		default:
			return false, ErrInvalidConsent
		}
		requirements = append(requirements, requirement)
	}
	if healthEligibility {
		current, err := reader.HasGrantedConsents(ctx, principal.KeyID, []Consent{
			{Scope: PrivacyTermsScope, DocumentVersion: HealthCurrentDocumentVersion, Granted: true},
		})
		if err != nil {
			return false, err
		}
		// Published clients retain their original age declarations and document versions.
		for _, version := range []string{HealthICloudDocumentVersion, HealthGeneralDocumentVersion} {
			if current {
				break
			}
			current, err = reader.HasGrantedConsents(ctx, principal.KeyID, []Consent{
				{Scope: Age14PlusScope, DocumentVersion: HealthGeneralDocumentVersion, Granted: true},
				{Scope: PrivacyTermsScope, DocumentVersion: version, Granted: true},
			})
			if err != nil {
				return false, err
			}
		}
		if !current {
			legacy, err := reader.HasGrantedConsents(ctx, principal.KeyID, []Consent{
				{Scope: AdultScope, DocumentVersion: GeneralDocumentVersion, Granted: true},
				{Scope: PrivacyTermsScope, DocumentVersion: GeneralDocumentVersion, Granted: true},
			})
			if err != nil || !legacy {
				return false, err
			}
		}
	}
	if len(requirements) == 0 {
		return healthEligibility, nil
	}
	return reader.HasGrantedConsents(ctx, principal.KeyID, requirements)
}

func (service *Service) DeletePrincipal(ctx context.Context, principal attestation.Principal) error {
	return service.deletePrincipal(ctx, principal, nil)
}

func (service *Service) deletePrincipal(ctx context.Context, principal attestation.Principal, receipt *DeletionReceipt) error {
	if service == nil || service.repository == nil || service.objects == nil || principal.KeyID == "" || principal.DeviceID == "" {
		return errors.New("privacy deletion service unavailable")
	}
	plan, err := service.repository.PlanDeletion(ctx, principal)
	if err != nil {
		return err
	}
	for _, objectID := range plan.MediaObjectIDs {
		if err := service.objects.DeleteObject(ctx, objectID); err != nil {
			return err
		}
	}
	if service.cache != nil {
		for _, plannedPrincipal := range plan.Principals {
			if err := service.cache.DeletePrincipal(ctx, plannedPrincipal); err != nil {
				return err
			}
		}
	}
	if receipt != nil {
		return service.repository.DeletePrincipalWithReceipt(ctx, principal, *receipt)
	}
	return service.repository.DeletePrincipal(ctx, principal)
}

func IsJournalCloudAIScope(scope string) bool {
	return scope == ManagedAIScope || scope == JournalIllustrationScope || scope == JournalReadAloudScope
}

func JournalCloudAIConsents(granted bool) []Consent {
	return []Consent{
		{ManagedAIScope, JournalCloudAIDocumentVersion, granted},
		{JournalIllustrationScope, JournalCloudAIDocumentVersion, granted},
		{JournalReadAloudScope, JournalCloudAIDocumentVersion, granted},
	}
}

func ValidJournalCloudAIConsents(values []Consent) bool {
	if len(values) != 3 {
		return false
	}
	seen := map[string]bool{}
	for _, value := range values {
		if !IsJournalCloudAIScope(value.Scope) || seen[value.Scope] ||
			value.DocumentVersion != JournalCloudAIDocumentVersion || value.Granted != values[0].Granted {
			return false
		}
		seen[value.Scope] = true
	}
	return true
}

func validConsent(value Consent, appID string) bool {
	if appID == "journal" && IsJournalCloudAIScope(value.Scope) {
		return value.DocumentVersion == JournalCloudAIDocumentVersion
	}
	switch value.Scope {
	case JournalReadAloudScope:
		return value.DocumentVersion == JournalReadAloudDocumentVersion
	case JournalIllustrationScope:
		return value.DocumentVersion == JournalIllustrationDocumentVersion
	case Age14PlusScope:
		return value.DocumentVersion == HealthGeneralDocumentVersion
	case GuardianConsentScope:
		return value.DocumentVersion == HealthCurrentDocumentVersion
	case PrivacyTermsScope:
		return value.DocumentVersion == GeneralDocumentVersion || value.DocumentVersion == HealthGeneralDocumentVersion || value.DocumentVersion == HealthICloudDocumentVersion || value.DocumentVersion == HealthCurrentDocumentVersion
	case AdultScope:
		return value.DocumentVersion == GeneralDocumentVersion
	case LifetimeBYOKScope, ManagedAIScope, FreeRecognitionScope, SensitiveHealthScope:
		return value.DocumentVersion == AIDocumentVersion
	default:
		return false
	}
}

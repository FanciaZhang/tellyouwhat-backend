package voice

import (
	"context"
	"time"

	"github.com/tellyouwhat/backend/internal/attestation"
	"github.com/tellyouwhat/backend/internal/quota"
)

type RewriteAdmission func(context.Context, attestation.Principal, string) (release func(), err error)

// A manuscript and its retries need a request slot, independent of the token
// allowance for other AI actions. The provider and usage ledgers meter every
// attempt separately, including invalid drafts.
func NewRewriteAdmission(limiter quota.RequestLimiter, now func() time.Time) RewriteAdmission {
	return func(ctx context.Context, principal attestation.Principal, ip string) (func(), error) {
		account := principal.TransactionID
		if account == "" {
			account = principal.KeyID
		}
		return limiter.AcquireRequest(ctx, quota.Identity{
			DeviceID: principal.DeviceID, TransactionID: account, IP: ip,
		}, "journal.voice", now())
	}
}

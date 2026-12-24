package audiostory

import "context"

// restrictionRetries allows two more provider attempts after a sensitive
// content refusal. Each original batch or recording take gets at most three
// total attempts: the initial call plus two retries.
const restrictionRetries = 2

type restrictionBudget struct{ used int }

// retry records a provider refusal and decides whether another attempt may
// start. The caller checks cancellation and authorization before each attempt
// so a cancelled or revoked task never sends material again.
func (b *restrictionBudget) retry(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.used >= restrictionRetries {
		return ErrRestricted
	}
	b.used++
	return nil
}

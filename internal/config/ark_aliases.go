package config

import (
	"errors"
	"os"
	"regexp"

	"github.com/tellyouwhat/backend/internal/contracts"
)

var arkEndpointID = regexp.MustCompile(`^ep-[a-z0-9-]{1,125}$`)

// HealthEndpointAliases binds historical endpoint IDs to this deployment's
// Health routes. A retained slot reads the same policies with its own bindings.
func HealthEndpointAliases() (contracts.EndpointAliases, error) {
	reserved := map[string]bool{}
	for _, key := range []string{"JOURNAL_ARK_LITE_MODEL_ID", "JOURNAL_ARK_PRO_MODEL_ID", "JOURNAL_VOICE_MODEL_ID", "JOURNAL_IMAGE_MODEL_ID"} {
		reserved[os.Getenv(key)] = true
	}
	active := map[string]bool{}
	for _, key := range arkEndpointEnvironmentKeys {
		active[os.Getenv("HEALTH_"+key)] = true
	}
	aliases := contracts.EndpointAliases{}
	seen := map[string]bool{}
	for _, key := range arkEndpointEnvironmentKeys {
		old, present := os.LookupEnv("HEALTH_PREVIOUS_" + key)
		if !present {
			continue
		}
		current := os.Getenv("HEALTH_" + key)
		if !arkEndpointID.MatchString(old) || !arkEndpointID.MatchString(current) ||
			reserved[current] || reserved[old] || active[old] || aliases[old] != "" || seen[current] {
			return nil, errors.New("invalid or ambiguous Health endpoint migration")
		}
		aliases[old], seen[current] = current, true
	}
	return aliases, nil
}

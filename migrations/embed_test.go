package migrations

import (
	"io/fs"
	"strings"
	"testing"
)

func TestEmbeddedMigrationsStartFromCleanMultiAppSchema(t *testing.T) {
	t.Parallel()

	entries, err := fs.ReadDir(migrationFiles, ".")
	if err != nil {
		t.Fatal(err)
	}
	expected := []string{
		"0001_initial.sql",
		"0002_voice_subscription_anchor.sql",
		"0003_privacy_deletion_receipts.sql",
		"0004_ai_cost_control.sql",
		"0005_health_ai_config.sql",
		"0006_health_ai_rollout.sql",
		"0007_platform_operations.sql",
		"0008_operations_insights.sql",
		"0009_operations_automation.sql",
		"0010_prompt_configuration.sql",
		"0011_prompt_evaluations.sql",
		"0012_offer_delivery.sql",
		"0013_subscription_environment_bindings.sql",
		"0014_health_age_consent_scope.sql",
		"0015_journal_illustration_prompt_baseline.sql",
		"0065_journal_illustration_jobs.sql",
		"0066_privacy_consent_scopes.sql",
		"0066_verified_entitlement_environments.sql",
		"0067_journal_illustration_consent_scope.sql",
		"0068_journal_read_aloud_quota.sql",
		"0069_journal_voice_catalog.sql",
		"0070_journal_read_aloud_consent.sql",
		"0071_journal_simulator_read_aloud_consents.sql",
		"0072_health_guardian_consent_scope.sql",
		"0084_journal_voice_organization_jobs.sql",
		"0085_prompt_voice_debug_samples.sql",
		"0086_prompt_recording_inputs.sql",
		"0087_journal_metadata_jobs.sql",
		"0088_journal_audio_stories.sql",
	}
	if len(entries) != len(expected) {
		t.Fatalf("unexpected migration order: %+v", entries)
	}
	for index, entry := range entries {
		if entry.Name() != expected[index] {
			t.Fatalf("unexpected migration order: %+v", entries)
		}
		contents, err := migrationFiles.ReadFile(entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if len(contents) == 0 {
			t.Fatalf("migration is empty: %s", entry.Name())
		}
	}
}

func TestInitialSchemaUsesTwoRolesAndPasswordlessRecoveryInvitations(t *testing.T) {
	t.Parallel()
	contents, err := migrationFiles.ReadFile("0001_initial.sql")
	if err != nil {
		t.Fatal(err)
	}
	schema := string(contents)
	for _, required := range []string{
		"CHECK (role IN ('admin', 'operator'))",
		"CHECK (status IN ('active', 'disabled'))",
		"CREATE TABLE IF NOT EXISTS admin_control_state",
		"CREATE TABLE IF NOT EXISTS admin_user_apps",
		"CREATE TABLE IF NOT EXISTS admin_invitations",
		"CREATE TABLE IF NOT EXISTS admin_invitation_apps",
		"CREATE TABLE IF NOT EXISTS admin_audit_events",
		"session_version BIGINT UNSIGNED",
		"'health.premium.subscription.monthly'",
		"'free_managed_recognition'",
	} {
		if !strings.Contains(schema, required) {
			t.Fatalf("initial schema is missing %q", required)
		}
	}
	for _, obsolete := range []string{
		"admin_recovery_codes", "admin_app_roles", "CHECK (role IN ('owner'))", "password_hash", "totp_secret",
	} {
		if strings.Contains(schema, obsolete) {
			t.Fatalf("initial schema retained obsolete authentication surface %q", obsolete)
		}
	}
}

func TestMigrationFileFilterRejectsHiddenMetadata(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"._0001_initial.sql", ".0001_initial.sql", "README.md"} {
		if isMigrationFile(name) {
			t.Fatalf("unexpected migration file: %s", name)
		}
	}
	if !isMigrationFile("0001_initial.sql") {
		t.Fatal("numbered SQL migration was rejected")
	}
}

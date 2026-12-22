# Shared-host retention and recovery

Each producer owns its build artifacts, registration, recovery selections and cleanup on the shared host.

## Ownership and retention

| Producer | Required entry point | Retention |
| --- | --- | --- |
| Production CI | `release.py deploy` | Current and verified previous slot, immutable image digests, active candidate/recovery references |
| Shared Journal recording processing | Production `release.py deploy` or owned platform-test deployment provisions its mount; gateway and `cmd/maintenance` own content retention | Private environment directory outside slots; 24-hour task lifetime, active execution locks protected; deletion fences and lock files retained. Not a disposable deployment artifact or configuration-backup input |
| Journal development | JournalApp `scripts/journal-development.py` | Authenticated current service and stopped previous service, matching binary and base image |
| Platform test | Owned producer invocation with `--owner platform-test` | Registered current and previous `tellyouwhat-platform-test-*` images and matching configuration |
| Apple development delivery | Owned producer invocation with `--owner apple-development` | Current/previous `tellyouwhat-apple-development:*` and matching configuration; IPA/grant expiry is collected separately by this owner's registered image |
| Host maintenance | `operations.py maintenance` | Removes scoped retired artifacts older than 48 hours OR outside the newest five versions per owner; build cache target 2 GB |
| Host journal | systemd-journald | 512 MB, 14 days, with 1 GB free-space reservation |

An artifact expires after 48 hours OR when its revision falls outside the newest five versions of its owner. Service images sharing a revision count as one version. Release directories and compiler-cache generations each use the same five-version/time boundary. Live and stopped-container references, rollback configuration, and owner registrations take precedence. Unmanaged images, source, credentials, volumes and state are preserved. Registration records contain owner, source revision/run, paths and image references; repeating the same deployment does not overwrite its previous selection.

Full image inventory includes legacy intermediate images. Known platform compiler commands establish build ownership; untagged outputs inherit owner and revision from a matching source-tar hash. Their unreferenced parent chains are removed child-first only when every child is also selected. Unknown images and shared parents remain. Historical lifecycle-labelled outputs without recoverable owner/revision metadata are adopted only by full maintenance after 48 hours; their age cannot be replaced by a guessed version rank. Deletion rechecks the plan and aliases and never forces image removal or implicitly prunes parents.

Retire disposable inputs at the end of the producing operation. Nightly maintenance collects expired artifacts independently of activation. New releases require at least 8 GiB and 20 percent disk space free.

Production containers that have exited for 48 hours may be retired only in stable deployment state, for known production Compose projects and application services, and when neither their image nor its aliases belong to any recovery selection. Container removal never uses force or removes volumes. Running, recent, unknown and current/previous containers remain protected. The owner rechecks state immediately before removal, then recalculates image/file retention.

The same image may carry a test alias and a production digest. Only full maintenance may remove it, after checking both owners, protected selections and all containers.

After the external TEST checks pass, the host records the selected commit, build run, configuration hashes and six digests in `.operations/verified-test.json`. Maintenance protects these digests, including adminctl, until a newer verified selection supersedes them. The TEST workflow removes its own upload using the run and attempt marker. Interrupted uploads remain subject to scoped maintenance.

Register the verified current selection before an update. Register its replacement only after readiness succeeds under both operations and deployment locks.

Run the wrapper and registration as the backend directory owner (`ubuntu`), including when calling the Python functions directly. A different effective user is rejected before the producer runs or any recovery registration is replaced. Root-owned mode-600 records prevent the scheduled operator from reading the protected selections.

The independent `compose.platform-test.yaml` stack uses owner `platform-test`, subnet `172.29.93.0/24` and readiness `http://127.0.0.1:18790/readyz` with Host `api-test.health.tellyouwhat.cn`.

`promote.py` stages the new release under `.platform-test/releases/<SHA>` using the registered test environment and CI archive. It checks all six image labels and digests and invokes `platform_test_deploy.py --update-from <running SHA>` under the platform-test producer. Repeating a release verifies actual containers and keeps the previous selection.

Platform updates compare every selected migration and the actual applied names. Reviewed forward transitions use the exact SQL hashes in `platform_test_schema.py`. They include illustration jobs, verified entitlement environments, independent illustration consent, read-aloud character accounts, voice catalog, independent read-aloud consent, and simulator-only consent storage. The read-aloud changes add separate tables and widen the existing consent constraint while preserving every previous scope; they do not delete existing rows or change old columns. Recovery keeps the forward schema and records it even if candidate activation fails. Never undo these changes or restore the control-plane-only checkpoint over live test data. SQL admission does not enable TTS, admit new credentials, or prove deployment and recovery on the host. The reviewed Compose transitions in `platform_test_storage.py` cover the recording mount and adoption of CI images. Unknown changes fail closed.

The two reviewed `0067` and `0070` consent SQL revisions may replace their registered historical hashes only when the prior selection includes the exact `0072` guardian-consent migration. The applied-name check still runs before activation; already-applied migrations are not rerun, and any other SQL change remains blocked.

The existing host maintenance operation runs the registered test selection's maintenance image independently of API availability. Its image is part of `platform-test` current/previous registration, with its source-bound mount and configuration. A test cleanup failure is reported as overall maintenance failure without skipping other cleanup. No new scheduler or backup copy of temporary recording content is introduced. A real timer run and real mounted-container acceptance remain deployment gates.

Existing databases retain previously applied migrations and application records. Fresh installs use only the active schema. The test deployment checks the exact retired source manifest and the complete set of retained migration receipts. Any other removal or unknown receipt blocks activation. For a historical backup with additional recovery components, use the matching archived tools and source revision.

Apple development delivery uses owner `apple-development`, readiness `http://127.0.0.1:18791/readyz`, and private data at `.apple-delivery/data`. Its recovery state must bind the cleanup image to the current owner registration. Scheduled operations report expired lease/package cleanup failures; dry-run remains read-only. Installation links are credentials and must not appear in proxy logs. See [Apple development delivery](apple-development-delivery.md) for the supported transport and remaining deployment acceptance.

Its `apple_delivery_deploy.py` entry point invokes that same owner wrapper, checks file hashes and operator ownership, and restores the prior image/configuration if activation fails. Retired source-bound directories under `.apple-delivery/releases/<40-hex-source>` are collected after 48 hours or outside the newest five versions unless protected by current/previous or a live container reference. The private data directory and unknown files are excluded.

## Promotion and failure recovery

Production verifies the registered test selection, its running images and the complete operations package against the same CI archive. It uses the verified digests without rebuilding. The operations and deployment locks protect migration and activation. The reconciler takes only the deployment lock.

Install the versioned operations package together after internal checks. Restore the prior files on installation failure. If activation fails, switch back to the previous service with the forward-compatible schema. Preserve prior credentials and configuration with their slot.

Local backup schedules, COS transfer and isolated restore drills are retired. Keep the historical files and keys outside artifact collection. Existing cloud expiration policies and native database snapshots are independent.

## Acceptance

- Actual filesystem recovery and unchanged live services.
- Protected current/previous image and configuration references survive cleanup.
- Failed activation keeps prior artifacts and recovers the previously active service.
- Check both environments over HTTPS, recent host health and scheduled maintenance independently of activation.
- Check that backup and restore timers are disabled and inactive. Never start them for acceptance.

Baseline evidence: system disk 85 percent used, 342 images, 98 Journal binaries, build-cache logical size 7.65 GB. After initial cleanup, disk usage was 36 percent with about 25 GB available, 47 images and about 2 GB build cache. Docker's virtual sizes overlap; physical `df` recovery is the capacity evidence.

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

Each producer must finish its own cleanup before claiming completion. Nightly maintenance repairs missed cleanup and reports partial failure. Disk capacity alone does not mean a backup or a deployment succeeded. New production releases require at least 8 GiB and 20 percent disk space free.

Production containers that have exited for 48 hours may be retired only in stable deployment state, for known production Compose projects and application services, and when neither their image nor its aliases belong to any recovery selection. Container removal never uses force or removes volumes. Running, recent, unknown and current/previous containers remain protected. The owner rechecks state immediately before removal, then recalculates image/file retention.

Backup storage has a 6 GiB ceiling, additionally limited to one sixth of the containing filesystem, with at least 2 GiB free. Export checks before work and before committing the authenticated pair, and bounds compressed SQL while streaming with room reserved for encryption and recovery assembly. Temporary SQL client containers disable Docker logging. Exceeding capacity fails backup without deleting valid snapshots or shortening their 14-day retention. Interrupted `.backup-*` and `.recovery-*` temporary directories expire after 48 hours under the existing operations lock. Failed local pair assembly removes only its own unpublished files; an offsite transfer failure retains the complete authenticated local pair for diagnosis and normal retention.

Register the verified current selection before an update. Register its replacement only after readiness succeeds under both operations and deployment locks.

Run the wrapper and registration as the backend directory owner (`ubuntu`), including when calling the Python functions directly. A different effective user is rejected before the producer runs or any recovery registration is replaced. Root-owned mode-600 records prevent the scheduled operator from reading the protected selections.

The independent `compose.platform-test.yaml` stack uses owner `platform-test`, subnet `172.29.93.0/24` and readiness `http://127.0.0.1:18790/readyz` with Host `api-test.health.tellyouwhat.cn`.

`platform_test_deploy.py --source <full SHA>` bootstraps the isolated gateway, worker, MySQL and Redis from the private selection under `.platform-test/releases/<SHA>`. It checks each enabled development identity, build list, test subnet and isolated credentials. Use `--update-from <running SHA>` for an existing stack.

The shared backup task includes a separate `platform_test_artifacts.py` checkpoint after this stack is registered. It reuses the existing local-first control-plane row allowlist, with a test-only SELECT account and an independent SQL encryption key. The encrypted SQL/manifest and source-bound configuration travel inside the existing authenticated COS recovery bundle; its inner key stays in `/opt/tellyouwhat/platform-test/backup.env` and separate restricted escrow. App identities, purchases, AI requests and media rows are deliberately not restored, matching the existing production retention policy. An isolated restore and actual timer evidence remain separate acceptance requirements.

Platform updates compare every selected migration and the actual applied names. Reviewed forward transitions use the exact SQL hashes in `platform_test_schema.py`. They include illustration jobs, verified entitlement environments, independent illustration consent, read-aloud character accounts, voice catalog, independent read-aloud consent, and simulator-only consent storage. The read-aloud changes add separate tables and widen the existing consent constraint while preserving every previous scope; they do not delete existing rows or change old columns. Recovery keeps the forward schema and records it even if candidate activation fails. Never undo these changes or restore the control-plane-only checkpoint over live test data. SQL admission does not enable TTS, admit new credentials, or prove deployment and recovery on the host. The only reviewed topology transition is the exact Compose pair in `platform_test_storage.py`, adding the private development recording mount and maintenance service; unknown changes fail closed. Deploy a mounted Journal baseline with generation disabled before enabling recordings, so rollback retains deletion and retention capability.

The two reviewed `0067` and `0070` consent SQL revisions may replace their registered historical hashes only when the prior selection includes the exact `0072` guardian-consent migration. The applied-name check still runs before activation; already-applied migrations are not rerun, and any other SQL change remains blocked.

The existing host maintenance operation runs the registered test selection's maintenance image independently of API availability. Its image is part of `platform-test` current/previous registration, and its mount/configuration is already included in the selected source/Compose backup. A test cleanup failure is reported as overall maintenance failure without skipping other cleanup. No new scheduler or backup copy of temporary recording content is introduced. A real timer run and real mounted-container acceptance remain deployment gates.

Existing databases retain previously applied migrations and application records. Fresh installs use only the active schema. The test deployment checks the exact retired source manifest and the complete set of retained migration receipts. Any other removal or unknown receipt blocks activation. For a historical backup with additional recovery components, use the matching archived tools and source revision.

Apple development delivery uses owner `apple-development`, readiness `http://127.0.0.1:18791/readyz`, and private data at `.apple-delivery/data`. Its recovery state must bind the cleanup image to the current owner registration. Scheduled operations report expired lease/package cleanup failures; dry-run remains read-only. Installation links are credentials and must not appear in proxy logs. See [Apple development delivery](apple-development-delivery.md) for the supported transport and remaining deployment acceptance.

Its `apple_delivery_deploy.py` entry point invokes that same owner wrapper, checks file hashes and operator ownership, and restores the prior image/configuration if activation fails. Retired source-bound directories under `.apple-delivery/releases/<40-hex-source>` are collected after 48 hours or outside the newest five versions unless protected by current/previous or a live container reference. The private data directory and unknown files are excluded. Encrypted offsite configuration snapshots include both protected service binaries and their matched configurations; authenticated per-file hashes are verified before recovery.

## Backups and deployment

Normal releases hold the operations lock for migration and activation. Scheduled whole-host backups run independently, with separate offsite and restore receipts. The slot reconciler uses only the deployment lock so it can continue during a scheduled backup. Backup, maintenance and restore jobs wait up to 10 minutes and retry bounded failures twice at two-minute intervals.

`ops_common.install_operations` updates shared operations tooling while retaining registered test producers' `platform_test_*.py` and `test_routes.py` in place. Production deployment also verifies the five shared operations modules against the authenticated registered test source before materialization and again under the operations lock before activation. A different installed or candidate toolchain is rejected; publishing unrelated business images cannot downgrade recovery tools. Production packaging never assembles a mixed staged toolchain or replaces those independently installed readers. Test producers must use a reviewed source compatible with the installed shared operations API; earlier development branches do not authorize replacing shared backup policy.

Database export keeps every table schema and only the established control-plane row allowlist. It does not reintroduce App identities, consent, entitlements, AI/media tasks or private App data. See `data-retention.md` for the independent native-database snapshot boundary. Production database restoration is never automatic.

Offsite configuration is `/opt/tellyouwhat/backup/cos.env` (operator owned, mode 600). After activation, `.operations/offsite-required` makes a missing config/SDK an error. The dedicated private bucket is `tellyouwhat-backups-1251995834`, prefix `backups/`, with 14-day expiry. The account's [policy](../deploy/tencent/backup-cos/policy.json) contains object upload/read/head and bucket ACL/lifecycle reads. It cannot delete objects, change policy or retention, create buckets, or access other buckets.

Each offsite snapshot consists of encrypted SQL, an encrypted configuration bundle for current/previous image selections, and the authenticated manifest uploaded last. Every object is read back and compared before the snapshot is successful. Configuration includes environment, signing material, isolated service credentials and operations scripts. The decryption key must be retained separately from the archive. Existing image digests remain in the registry and current/previous images remain on the host; the configuration bundle is not a Docker image export.

Managed test routing adds the actual native Caddy root, test fragment and routing state to the encrypted configuration bundle. Their individual hashes are included in the authenticated manifest and checked during recovery verification. Missing, modified or symlinked managed files block backup; older manifests without this optional selection remain readable. This preserves routing configuration, not the test services' databases or media; each test producer still owns its data backup acceptance.

To bootstrap an empty recovery host, install the reviewed operations source and run `install-operations.sh`; it installs the pinned COS SDK when offsite configuration is present. Provision the original backup decryption key from the separately protected copy. Run the isolated restore drill before applying any data or switching public traffic. When offsite backup is enabled, the drill downloads COS objects into a fresh private directory, authenticates the complete pair, validates the configuration archive, and restores SQL into a disposable MySQL container with no network or production mount. It compares every table and row count, then removes the container and temporary plaintext.

## Acceptance

- Actual filesystem recovery and unchanged live services.
- Protected current/previous image and configuration references survive cleanup.
- Failed activation keeps prior artifacts and recovers the previously active service.
- Fresh backup/maintenance and an isolated restore pass; offsite success requires remote readback.
- Verify two consecutive scheduled daily backup/maintenance runs after the fix. A manual `systemctl start` is not scheduled-run evidence.
- Native cloud snapshots are verified independently for schedule, retention and actual successful records. A successful local drill is not proof of a native cloud snapshot restore.

Baseline evidence: system disk 85 percent used, 342 images, 98 Journal binaries, build-cache logical size 7.65 GB. After initial cleanup, disk usage was 36 percent with about 25 GB available, 47 images and about 2 GB build cache. Docker's virtual sizes overlap; physical `df` recovery is the capacity evidence.

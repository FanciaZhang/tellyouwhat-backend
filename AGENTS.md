# Shared Tencent host operations

Keep docs/ and plans/ local at every directory level, regardless of case. References to those directories point to local records. Deployment instructions are in deploy/tencent/README.md.

Only Health has published users and requires backward-compatible App/API upgrades. Journal migrates directly to the target environment and contract; do not add adapters or keep old test routes solely for earlier development builds. This does not authorize deleting existing data, backups or uncommitted source.

For shared-backend delivery, follow `~/.codex/skills/tellyouwhat-app-architecture/references/delivery.md`. When an authorized release does not specify an environment, deliver and verify the same target source in both platform test and production; an explicitly limited request takes precedence. Check each environment's actual active version, enabled routes and scheduled maintenance independently. Report any environment still pending or blocked.

For `/opt/tellyouwhat` on the shared production host, the producer owns cleanup of its disposable artifacts. Do not deploy through an unregistered ad hoc Docker/SSH command.

Run artifact registration and its deployment wrapper as the owner of `/opt/tellyouwhat/backend` (`ubuntu` on the current host). Do not run them through `sudo root`: private registration files must remain readable by scheduled operations. Restrict any required sudo use to the individual privileged action inside the producer.

- For TEST only, follow [the deployment guide](deploy/tencent/README.md#仅发布测试环境). Keep the reviewed commit on a task branch and dispatch the protected workflow from main with its full candidate SHA. Never push main for a TEST-only request. Check TEST HTTPS, the active SHA and unchanged production.
- After approval to promote, fast-forward main to the exact tested commit and push that SHA. Verify the original build run and all six digests. A changed commit needs its own test. Ordinary main pushes still deploy through TEST before production.
- Production releases use `deploy/tencent/release.py deploy`. Its operations lock protects migration and its deployment lock spans activation. Preserve failed-release rollback and keep automatic backup, offsite transfer and restore drills disabled. Do not run an independent migration or substitute a mutable image tag.
- Journal private development uses JournalApp's `scripts/journal-development.py`. It verifies the authenticated contract, keeps the stopped previous service, records binary hash/source, and invokes scoped cleanup.
- Platform test deployments run through `deploy/tencent/ops_artifacts.py --apply --register --owner ... --source ... --source-run ... --image ... --verify-url ... --run <producer command>`. The producer command must perform its own failure recovery and must not include unrelated production changes. The private OTA service is retired. Use the shared GitHub Releases publisher and the read-only test admission check in `deploy/tencent/README.md`. Historical recovery verification does not reactivate a service.
- Retain the active version, the previous selection needed for drainage or recovery, and any running or referenced candidate. A new deployment must include the correct image/configuration/signing material as one recovery selection. A stored older image is not evidence of schema-compatible rollback.
- Delete only scoped, regenerable binaries, retired image tags and build caches. Preserve databases, Docker volumes, development state, credentials, and evidence requested by the user. Never use global `docker system prune --volumes`, image removal with force, or volume deletion as a cleanup shortcut.
- Report maintenance separately from activation. Never prune historical backups or keys as release artifacts.

# Durable final voice organization

Final organization of a saved, closed recording uses `journal-voice-organization-v2` over the Journal HTTP API. Streaming ASR, live lightweight cleanup, identity resolution and spoken editing commands use WebSocket. Completed recordings and imports can also use the file path below.

The App saves a task ID, input SHA256 and bounded plan before submission. A plan contains the entire eligible recording, split at manual or non-text boundaries. The server validates the plan, freezes the published prompt policy and persists it before dispatch. Reads are owner-bound; creation and retry additionally require the managed subscription, cloud consent and enabled voice operation. Authenticated cancellation remains available after consent or entitlement ends and includes newer worker progress for that immutable task ID.

`journal_voice_organization_jobs` stores encrypted payloads. Workers claim tasks by revision and lease. HTTP disconnection does not cancel accepted work. A lost running lease becomes `uncertain` to avoid replaying a potentially paid request.

## Manuscript generation

Voice cleanup, recording drafts, written rewrites and proofreading omit `max_output_tokens` on provider requests. Voice model token settings are used to estimate project spend. Each metered attempt settles at actual usage, including rejected drafts. An unmetered failure retains the project reservation. The daily and monthly token counters for other AI actions do not gate manuscripts or retries. Rate and concurrency contention requeues work. Subscription access, consent, recording minutes, project spend controls and transport safety remain in effect.

The full recording task uses a single 14-minute deadline inside its 15-minute worker lease. The source plan accepts up to 2 MiB, 256 sections, 1024 original targets and 60000 unique source characters. Drafts can expand beyond the source length. The receiver bounds the encoded task response independently.

The decoder accepts consecutive paragraphs returned separately for the same target. Only a verified omission can remove an utterance. The decoder restores disputed speech from the original transcript or leaves the affected blocks untouched. It also checks similar records for distinct numeric details. A task can report `voice_organization_preserved_source` alongside an accepted edit. Missing targets, ungrounded drafts and an entirely failed repair still require recovery.

## Fragment processing in v1

Plans are bounded to 2 MiB, 256 sections, 1024 original targets and 60000 unique source characters. Each source fragment is at most 900 characters; at most two bounded preceding output paragraphs are reconsidered. Original styles, source identity and manual boundaries remain authoritative. Results are published only when all sections finish and use the existing validated PolishRevision format.

Short, complete, identity-confirmed narratives can be organized in one request after sorting their original utterances by recording time. Other content uses bounded batches while preserving source identity and manual boundaries. The former compact-prompt path was removed when chronology handling changed; its old latency observations do not establish current end-to-end performance.

Long batches of complete, identity-confirmed prose can include up to 12 fragments and 1,600 characters of new source. A finished model response that fails validation retries once in a smaller window from the same cursor. If validation fails again, the worker retains that window's original transcription and organizes the rest. The optional response progress reports saved fragments rather than elapsed time. A completed job reports when it retained any original fragments.

Payloads and results expire 24 hours after creation. Maintenance and expired-task reads remove encrypted payloads, including failures and cancellations. Metadata tombstones expire seven days later. Owner erasure deletes the task rows; compare-and-swap updates cannot recreate erased or cancelled tasks. The task table is included in operational queue metrics and patrol.

Verification uses an isolated MySQL instance, deterministic provider fixtures for logic, and explicitly enabled synthetic audio/text against the configured providers for capability checks. The loopback candidate uses an expiring operator grant and a cumulative cost ledger; it does not manufacture an Apple purchase or prove production deployment. Deployment and RC delivery remain separate authorized steps.

## Metadata and recording files

For `journal-written-v1` rewrites and `journal-voice-organization-v2` final voice
or written rewrites, decode the successful task's base64 JSON `result` and read
optional `metadata.inspiration`. The same path applies inside a recording's
decoded `draft`. See [the shared inspiration fields](journal-organization-quality.md).
They are independent of `suggestLibrary` and `suggestIllustration`. Proofreading,
partial snapshots and intermediate speech edits do not generate suggestions.
Verbatim excerpts are checked against returned paragraphs after quotation repair,
speech cleanup and omission handling. The provider gets no extra material.

`POST /v1/journal/metadata-jobs` admits an owner-bound tags/books or title/scene task and returns 202. The GET operation reads the saved state and result. DELETE clears private content and fences replay. Both modes use the existing encrypted organization queue, with the published prompt revision pinned at submission. Consent withdrawal clears the affected rows in the consent transaction.

The App obtains a recording-specific upload authorization through App Attest, then presents it to upload the WAV. Scope includes the owner, ID, byte count, SHA-256 and requested writing style. The shared gateway encrypts the spool, validates the actual bytes and enqueues the task. Its worker drives ASR and, when requested for a complete recording, final organization. GET reads only the saved result. The App keeps the task ID when pausing its wait. Recovery queries a previously dispatched provider task ID before taking any further action. Recording minutes use the existing voice allowance, and final organization uses the same account token quota as other voice organization. Interrupted or quota-limited drafting keeps the original transcription available.

The gateway and maintenance process use the same private recording volume and payload cipher. Enable `JOURNAL_RECORDING_ENABLED` on the Journal gateway and provision the existing environment-specific volume for file jobs. Terminal jobs release server audio. Private result material expires 24 hours after admission. Consent withdrawal clears stored jobs and fences earlier upload authorizations even while processing is disabled. The client retains its original recording.

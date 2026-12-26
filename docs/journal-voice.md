# Journal voice service

This is opt-in (`JOURNAL_VOICE_ENABLED=false`). The iOS client sends only to the
Journal host; there is no client-side provider key or credential forwarding.

## Admission and wire contract

`POST /v1/journal/voice/sessions` uses the existing App Attest headers and
`X-Tellyouwhat-Request-ID`. JSON: `{sessionID: UUID, consentVersion:
"journal-voice-v31"}`. An active Journal subscription, verified original purchase
anchor, and managed-AI consent are required. An older transaction without its
original purchase date must be restored/synchronized, never guessed.

201: `{sessionID, token, remainingMilliseconds, maximumMilliseconds, resetsAt}`.
Use the 30-second single-use token in `Authorization: Bearer ...` on
`GET /v1/journal/voice/sessions/{sessionID}/stream`. Renew App Attest admission to
reconnect, retaining the same session and segment UUIDs. Tokens are never in URLs.

WebSocket messages are JSON. Client messages:

- `snapshot`: `{snapshot:{revision,blocks:[{id,text}],transcript,editedBlockIDs,mediaOnlyBlockIDs,manualEdits,words,writingStyle}}`.
  Blocks are stable UUIDs. Client archives and recovery text are not model inputs.
- `audio`: `{segmentID,pcm:base64 PCM16 little-endian mono 16000Hz,final:bool}`.
  Frames are at most 6400 bytes (200ms); segments at most 480000 bytes (15s).
- `capture_closed`: the microphone has stopped and local audio is saved. Continue accepting audio and ASR; keep the current model call, but coalesce new ordinary rewrite work until transcription is complete.
- `finish`: audio receipts are complete; flush the remaining final rewrite. Send the last audio frame with final=true first.
- `ping`: application heartbeat, receives `pong`.

Server messages: `ready`, `transcript` (segmentID/text/stable), `receipt`
(segmentID/sha256/text/milliseconds and remainingMilliseconds), `revision`
(baseRevision/transcriptRevision/patches/questions), `processing` (stage `organizing`, `structuring`, or `idle`), `finished`, and `error`.
Processing events are informational and carry no document changes or receipts.
A paused ordinary `snapshot.polish` cancels only its in-flight model request;
ASR and audio receipts continue. A canceled result does not count as a rewrite
failure. Explicit structural commands keep their separate processing budget.

Spoken text color and reading guides use `formatCommands` with `mark`
`foregroundColor` (a named editor color in `value`) or `ruby` (a reading
in `value`). `excerpt` applies the native paragraph preset. To excerpt a
sentence within a paragraph, a `reflow` can set `paragraphPreset` to
`excerpt` on a body fragment. Reflow still requires the exact original text.
New tables can cite cells dictated by row or by column across multiple
current utterances. Instruction and data retain distinct source fragments
and the app previews the table before insertion.

In v31, `snapshot.identity` resolves people before ordinary prose. It carries a
SHA-256 fingerprint, bounded original turns, known speaker/person names and
explicit-claim flags, and the current narrator. The model returns `identity`
with grounded assignments, narrator operations, and exact removable command
spans. A client snapshot acknowledging that fingerprint advances to prose.
`identity_error` returns the failed request separately from rewrite errors;
the client may proceed with prose and retry identity on new evidence. Identity
failure must not stop ASR or discard audio. Names retain the complete original
appellation. Quoted introductions, mentions, or matching names alone do not
establish identity. A command assignment or narrator change requires a valid
original command span in the cited evidence. Source turns retain that evidence
while `excludedText` removes only the exact spans from prose-model input.

In v30, both ordinary polish and structural snapshots carry an optional
`narrator:{personID:UUID,name}` and confirmed `personID` on source turns. Provider
speaker labels are scoped to the segment/connection; they are not a persistent
person identity. The client defaults the first substantive speaker as the author
and retains that viewpoint; explicit user/spoken corrections take precedence. The model
uses that author's first-person perspective while keeping other people's
experiences attributed to them, and must not infer gender from a name. Ordinary
multi-speaker polish continues with numbered unknown people; identity inference
does not force the user to fill in names before writing.
The server echoes the trusted narrator and target baselines on polish results.
An acknowledgement that changes the author or identity-rewrite flags releases
the old result so the corrected snapshot can run.

Polish targets carry `identityCorrection` and `completeSource`. When both are
true, the model input is rebuilt from original turns and confirmed identities,
excluding old generated attribution. A bounded source window keeps retained
facts when `completeSource` is false. Wire targets remain unchanged so the App
can fence current text, current source identities, and author before applying
the result. Identity edits do not reset the consumed transcript prefix.

Raw ASR utterances/turns now have separate temporary body blocks. Their input
boundaries are reading aids; the model merges related targets or splits topics
into natural paragraphs. The last organized voice paragraph can absorb related
new speech, while older paragraphs stay read-only context. App projection keeps
unconsumed speech in separate raw blocks during in-flight revisions.

The v31 foundation has local real-model identity evidence for six synthetic
contexts and real two-voice App evidence for automatic appellations, author
attribution and persistence. Whole App live-paragraph acceptance still fails
when the provider emits no completed turns before capture ends. A separate real
continuous-connection probe with natural phrase pauses succeeds before final
input. This does not prove long App capture: audio checkpoints and recognition
connections are still coupled to the 15-second segment lifecycle. They must be
decoupled and verified with long capture/reconnect cases before claiming the
complete natural-transcription product goal. This protocol has not been deployed.

### Continuous recognition foundation (2026-10-10)

The provider adapter can now keep one acoustic connection across rolling
15-second budget reservations, settling each completed window before reserving
the next. The shared two-attempt limit still permits one simultaneous rewrite;
budget or settlement rejection stops audio before uncovered bytes reach the
provider. This does not yet change the WebSocket segment lifecycle above.

Utterance timing is bounded to the 30-minute capture limit, independently of
audio checkpoint size. Canonical metadata can retain up to 8,192 turns within
the existing 60,000-character bound. Overflow is an explicit error retaining
previous confirmed evidence, rather than a silent conversion to unlabelled
text. A later empty or omitted window cannot erase an earlier definite turn;
nonempty overlapping corrections are accepted. Provisional text is never
promoted to rescue an empty completion. Original provider full text remains
available separately when confirmed evidence repairs an omitted window.

Full-text/utterance whitespace differences are aligned at matching content
boundaries without losing speaker, word or time metadata. Empty provider
placeholders do not flatten the other valid turns. ASR disfluency cleanup is
disabled so raw speech is not edited before the separate reversible rewrite.
This follows the provider's description of `enable_ddc`:
<https://docs.volcengine.com/docs/DoubaoVoice/LargemodelstreamingautomaticspeechrecognitionAPI?lang=zh>.

Explicit real-provider checks use 138.306 seconds of synthetic Reed/Tingting
dialogue. The first run exposed whitespace flattening and an empty second-pass
turn; that run failed before the model request. A subsequent complete real ASR
and configured AI request retained 20 turns and automatically assigned the exact
reciprocal appellations with the first speaker still the author. The empty-turn
observation alone does not establish that disfluency cleanup caused it.
The final fifth complete real request passed on the current implementation;
the fourth had failed solely on an unchanged-author echo, now normalized to no
operation unless an actual author instruction provides command evidence. The
latest voice/development/journaldevserver race suites and vet also passed.
Failures and repeats are retained at
`/Users/harborzeng/Documents/JournalAppAcceptance/20261010-continuous-asr`.

These are provider/budget/canonical-source checks, not whole App acceptance.
The paired protocol and App must still separate durable audio receipts from
recognition completion, persist independent recognition scopes and offsets,
drain captured audio before closing recognition, and verify live App editing,
reconnect, undo and reopen. Production and TestFlight remain unchanged.

For complete confirmed first-person sources, the polish decoder also normalizes
sentence-initial reporting clauses such as `小林说，他…` to `小林…` when the
original turns provide no third-person pronoun. It preserves quoted statements,
source-supported third-person references, and incompletely sourced retained
prose. A name alone is not evidence for a gendered pronoun.

Local real-provider acceptance on 2026-10-09 used a 10.10-second synthetic
two-voice recording, including an author who spoke second. The App persisted
correct author/other-person attribution and the original PCM, then corrected
the other person's name through a second real AI request. Race tests and vet
passed for voice, development, and journaldevserver. This implementation has
not been deployed by that acceptance; new App and backend must ship together.
Ordinary polish uses a server-side omission guard: every substantive input turn
must share a small lexical window with an output paragraph or the stable,
read-only request context. Historical turns can span a stabilized paragraph
and the active paragraph; they must not force the model to repeat that context.
The guard ignores case,
punctuation, and whitespace, and permits repeated speech to share an anchor.
Long turns require two distinct three-character anchors. The same check also
covers their long sentences when within the existing 32-sentence cue bound,
so a merged acoustic turn cannot hide an entirely missing experience behind
another sentence. Short ASR fragments keep their whole-turn guard, requiring
up to two content characters. Ordered small-gap anchors permit ordinary
linguistic editing. This coarse check does not prove all facts survived and does not replace real
semantic acceptance. The model does not copy source UUIDs or validation quotes.
An output body paragraph identical to stable body context (ignoring case,
spacing, and punctuation) is rejected, rather than duplicating that paragraph.
Rejection diagnostics expose only a fixed reason code, never journal content.
The App can explicitly mark at most two complete, automatic context blocks in
`reusableContextIDs`. A body paragraph identical to one of those blocks (apart
from outer whitespace) reuses its unchanged baseline, position and original
block ID, adding the new source dependencies. An empty provider paragraph is
filled only when every referenced target contains exactly that existing text
and no additional retained facts. Punctuation, decimals, signs and emoji are
not discarded when comparing reusable text. Unmarked context stays read-only.
The App checks the baseline and automatic ownership again when applying the
result; manual or edited blocks cannot be claimed. Existing rich text, media
and both original recordings remain linked to the single visible paragraph.
Explicit requests to turn an enumeration into a list use a paragraph reflow
proposal. A list-style command cannot satisfy a request to split multiple
enumerated items into separate entries; a single existing item may still use
a style command.
Patches contain id/text/afterID. Empty afterID replaces an existing text block;
otherwise insert a new UUID immediately after an existing block. Blocks and media
are not deleted or reordered. Only `mediaOnlyBlockIDs` are excluded from text
replacement. `editedBlockIDs` is advisory history, not an immutable paragraph lock.

`manualEdits` contains at most 24 recent local changes, capped at 4096 Unicode
scalars across their before/after/context fields. Each entry carries `blockID`,
`before`, `after`, `contextBefore`, `contextAfter`, and `transcriptOffset` (a Unicode
scalar offset in this recording's cumulative transcript when the edit occurred).
The client resets inherited offsets to zero for a new recording. Before calling
the model, the backend splits the transcript at those boundaries, preserving each
character once; the model does not have to count offsets itself. Earlier speech,
including an earlier explicit correction, should not undo a later manual edit.
New explicit corrections may revise the same words in place. User-expressed
uncertainty may remain uncertainty in the body; it must not become invented
certainty. These are editorial instructions, not a deterministic semantic guarantee.

The current body remains authoritative context when no exact hint is available.
Formatting-only changes do not generate text hints. Large replacements are not
truncated into misleading exact edits. Hints no longer matching the current body
are omitted. Raw audio and transcript archives remain local and recoverable; only
the bounded hints join the already consented rewriting request. No content is
added to service logs or usage metrics.

Persist an entire validated revision atomically, then acknowledge with a snapshot
at baseRevision+1, including when patches is empty. No-op acknowledgements do not
trigger another model request. Persist receipts before acknowledging the final
revision. Stale results must not overwrite user edits. A failed model request
keeps the audio and transcript recoverable and must not imply successful final
organization.

## Privacy-safe diagnostics

Every voice stream receives a random `voice_trace_id`. Rewrite attempts use an
incrementing `rewrite_attempt`, so the stream, model call and result can be
correlated without logging an account, device, session, segment, journal or
recording identifier. The production gateway and private development service
emit the same structured fields.

Rewrite logs include the finalization state, document/transcript revision,
generation, counts of blocks, characters, edits, media and vocabulary, provider
call duration, HTTP status, response size/content type, allow-listed provider
request/error identifiers, provider completion status, selected model, prompt
configuration version, token counts and the exact validation stage. A successful
result also records patch/question/emotion counts. Storage, ASR, protocol and
lease failures record a stable processing stage and Go error class.

These logs must never include journal or transcript text, prompts, vocabulary
values, audio bytes, provider response text/error messages, owner/device/session
identifiers, request bodies, authorization values, API keys or WebSocket tickets.
Provider response metadata is allow-listed rather than logging a raw error body.
Tests exercise both the useful fields and these negative privacy guarantees.

For a reported time window, locate the active Compose gateway and filter by the
component and trace ID. The private development service can be queried in the
same way:

```sh
gateway_container="$(docker ps --filter label=com.docker.compose.service=gateway --format '{{.Names}}' | head -n 1)"
docker logs --since 2026-09-13T14:35:00Z --until 2026-09-13T14:50:00Z "$gateway_container" 2>&1 \
  | jq -c 'select(.component == "journal_voice")'
docker logs --since 2026-09-13T14:35:00Z --until 2026-09-13T14:50:00Z journal-private-development 2>&1 \
  | jq -c 'select(.component == "journal_voice")'
```

## Durability, limits, and privacy

The subscription-wide fenced lease and idempotent segment ledger use shared Redis;
production must enable AOF, backups, and a no-eviction policy for these keys. Missing
storage fails closed. Never use the development memory store in production.
Receipts are AES-GCM encrypted with application/owner/session/segment-bound AAD,
expire in 24 hours, and lose their text on final client acknowledgement. Monthly
counters contain no journal text. Non-content billed segment hashes and session
durations survive transcript expiry so a retry in a later month cannot charge
again. Account deletion clears these and all other Journal owner voice keys.
Clearing a receipt removes its cached text record rather than replacing its
transcript with an empty string. Replaying already billed audio regenerates the
transcript when needed, even at zero remaining allowance, and verifies the
original audio hash before accepting it. A retained receipt avoids that provider
call. Neither recovery path charges the subscriber again.

iOS persists `submittedAt` before sending the first audio frame. It never splits
an uncertain upload merely because the next ticket reports less allowance.
A quota rejection identifies the unbilled segment and current allowance, allowing
that segment to be safely split while retaining its unprocessed tail locally.
Subscription contention is returned as a structured WebSocket error so the app
can explain that another device is recording instead of endlessly reconnecting.
The existing payload encryption key and capability secret are used.

Only successful, unique segments consume minutes, including their natural pauses.
User-paused intervals and provider failures do not. The 120-minute allowance is
anchored to the verified original purchase, clamping month ends; annual plans use
the same monthly periods. Completed and retried segment hashes prevent double
charging. Per-session success duration cannot exceed 30 minutes. Audio never
persists on the gateway; unacknowledged audio must be retained on iOS for replay.

The normal speech endpoint is `.../api/v3/sauc/bigmodel_async`, Resource ID
`volc.seedasr.sauc.duration`. New console X-Api-Key and old App-Key/Access-Key
credentials are both supported. Vocabulary has a conservative 96 UTF-8 byte cap
for the documented bidirectional 100-token hotword budget. It is not a 5000-word
batch-ASR list. See https://www.volcengine.com/docs/6561/1354869 .

## Before enabling

Apply migration 0002, configure speech credentials and JOURNAL_VOICE_MODEL_ID
(defaults to the existing Pro endpoint), then run the deterministic voice and
admission tests. Verify live ASR framing, supported region, vocabulary quality,
provider retention and actual billing in the speech console. Evaluate Chinese
corrections, detail retention and total 30-minute token cost with consented test
recordings. Do not log audio, body, vocabulary, tokens, or ticket headers. Enable
only after physical-device background/offline acceptance and the cost gate.


## Deployment on 2026-09-04

- Running source: `85dd734d5e9335337111d6db59cb8787be1415dc`. All six service images
  are installed as `tellyouwhat-ai-release-<service>:voice-85dd734`; gateway,
  worker and admin were recreated and passed their individual readiness checks.
- Images were built from the committed source, transferred over SSH with SHA-256
  verification and loaded into Docker on the server. Git and registry images
  were not pushed. The deployment used the existing release lock, validation,
  migration, runtime snapshot, activation and rollback helpers.
- Migration 0002 added the nullable original-subscription-start column. An encrypted
  pre-deployment database backup is retained on the server in
  `/var/backups/tellyouwhat-voice-20260904/mysql-20260904T144644Z-96d878.sql.gz.enc`.
- `go test -race ./...` passed. The routes now come from the canonical OpenAPI
  contract, including the WebSocket upgrade; a real loopback WebSocket test
  checks the ready frame and rejection of a reused ticket. iOS carries the same
  generated public contract.
- The gateway-only App Attest hotfix override was retired. The deployment record
  in `.operations/release.json` recorded the previous image set with that
  assertion fix. Current releases use the [blue-green runbook](single-host-blue-green-runbook.md).
- The public IP HTTPS readiness check passes. The existing `api-key-journalpp`
  speech credential is now configured as `JOURNAL_SPEECH_API_KEY` on the server,
  and the existing Ark key and Pro model supply diary rewriting. No new key or
  entitlement was created. The key was transferred over SSH without putting its
  value in source, logs, command arguments, or a local file.
- `TestLiveSpeechAndDiaryRewrite` passed on the server with synthetic PCM speech:
  21 provider frames, 36 transcription characters, one valid diary patch, and
  663 input / 79 output model tokens. The check retained the park and tea details
  and the corrected name 小林. It requires `JOURNAL_VOICE_LIVE_CHECK=1` and the
  documented synthetic PCM fixture; ordinary tests skip it.
- After the provider check, `JOURNAL_VOICE_ENABLED=true` was activated and the
  gateway was recreated. All service readiness checks still pass. The deployment
  snapshot and `.operations/voice-enable.json` record the configured state;
  unsigned voice admission requests return 401. Real paid-device recording,
  background behavior and recovery remain a separate acceptance requiring an
  active synchronized subscription. No user audio or diary was used in this check.

## Preset writing styles

A snapshot accepts `writingStyle`: `natural` (the default), `lively`,
`documentary`, `daybook`, or `essay`. Unknown identifiers are rejected before
calling a provider. An omitted preference uses the product default. ASR and
personal vocabulary are unchanged: the style applies only to body rewriting.

The app resolves the per-entry override before its synced Settings default and
sends only the resolved identifier. Each preset is mapped to trusted instructions
on the server, underneath common fidelity, chronology, manual-edit protection,
and strict patch validation rules. Freeform instructions are not accepted.
Source text remains untrusted even when it contains commands. This reduces the
instruction surface; it does not guarantee that generated prose is factually
correct. The model has no tools and cannot access other journals or credentials.

Changing a preference does not start processing a saved entry. While capture or
rewriting is active, the next snapshot carries the new style and document
revision. A style change invalidates prior in-flight results, and a newer client
revision supersedes an older outstanding acknowledgement. Audio capture and
receipts continue on the same connection. Body recovery retains the current
style preference, original transcript, and recording resources.


## 2026-09-08 manual-edit acceptance

Source commit `09fdb0d` was built as `journaldevserver-e496dd00bf1e2a5f` and deployed
only to `journal-private-development`. Five synthetic cases passed through the
actual development HTTPS consent/ticket flow, WebSocket revision and client
acknowledgement: long-paragraph punctuation plus name correction, a later explicit
correction to hand-edited words, old recognition preserving a manual name edit,
an old explicit correction preserving a later manual amount edit, and expressed
uncertainty staying uncertain. Race tests and vet passed for `internal/journal/voice`
and `cmd/journaldevserver`. These are concrete samples, not universal model guarantees.

Production gateway, worker and admin container IDs/start times were unchanged.
Because the repository's `PRODUCTION_DEPLOY_ENABLED` variable is currently true,
this source push intentionally uses a `[skip ci]` documentation commit so it does
not redeploy the shared production stack. This uses GitHub's documented
[per-push workflow skip](https://docs.github.com/en/actions/how-tos/manage-workflow-runs/skip-workflow-runs);
it does not change any workflow or deployment variable. A later ordinary
production release can include this Journal-only source change.

## 2026-09-08 late-recognition review repair

Manual edits now include `pendingEarlierSpeech`. While audio captured before an
edit is awaiting its final receipt, the editorial adapter treats all in-flight
recognition as earlier speech. Once the receipt arrives, the client supplies the
boundary derived from recorded segment identities; later audio can explicitly
correct the edit. The adapter clones hints before deriving boundaries, so model
input cannot mutate session state.

Race tests and vet passed for voice and journaldevserver. Six synthetic scenarios
passed through the deployed private development HTTPS/WebSocket service, including
pending earlier audio containing an explicit correction. Gateway, worker and admin
container IDs were unchanged across deployment. Only `journal-private-development`
was replaced. This commit uses `[skip ci]` to avoid triggering a shared production
deployment; no workflow, production entitlement or Health configuration changed.

## Answerable clarification choices

Model schema `journal_voice_narrative_v39` distinguishes a speaker correcting a mistake from a plan or measurement changing over time. It keeps both values for a real change and retains a confirmed speaker’s self-introduced name. It generates `paragraphs` before structured `questions`, so choices can anchor to the actual final wording. The decoder normalizes those questions into the public `PolishRevision.clarifications` field. The outer WebSocket protocol and the HTTP organization task envelope are unchanged. HTTP task `result` still encodes validated `PolishRevision` values; no separate clarification API or extra model call is required for an answer.

Each clarification has a server-generated `id`, one concrete `question`, relevant original `sourceIDs`, and 2–4 `choices`. A choice has a server-generated `id`, a direct answer `label`, the confirmed `fact`, and `edits`. Each edit contains an exact `anchor` (`quote`, `prefix`, `suffix`) in the final prose and a `replacement`. An empty edit list explicitly keeps the current wording. Different choices must have distinct effects. Equal replacements from a provider are normalized to explicit no-change confirmations before validation. The decoder bounds questions/edits, validates source ownership, rejects ambiguous or overlapping anchors and disallows multiline/structural operations.

Only ambiguities that affect the recorded meaning warrant a question. A uniquely grounded correction is applied directly. Missing incidental background and the author's own expressed uncertainty do not require completion. These are general rules: no user-specific names, examples or replacement vocabulary are registered in the clarification prompt. The public wire's legacy string `questions` stays empty; model `questions` contains structured choices rather than advisory strings. Old free-text questions can be regenerated by the updated client.

The native client binds each received edit to a stable manuscript block before displaying its choices. It applies the selected option locally and atomically, preserving formatting, media and original recognition/audio; answers and reversible text receipts live in the journal document. A changed/missing target is a conflict, never permission to search for another identical paragraph. Explicitly retaining the original does not assert a new fact.

The next `PolishRequest.confirmedDetails` carries at most 32 confirmed facts from the same journal. Final prose, lightweight cleanup and durable organization all receive them. Facts are data, not new source speech or executable instructions. Durable continuation protects paragraphs carrying unanswered choices. If later prose makes an old proposal ambiguous, retain the prose and omit the unsafe proposal instead of failing the whole recording.

Client and backend must be delivered together for the new choices to be generated. This source change alone does not publish prompt configuration, deploy a service or update installed apps.

### Historical budget rejection classification (2026-11-14)

The following release record predates the removal of monthly spending limits. New calls use service protection, concurrency and subscription checks. Cost reservations are retained for reporting.

Speech open/send/receive and narrative failures preserve project budget, protection and configuration denials. Budget exhaustion emits `voice_service_budget_exhausted` and closes the stream instead of producing a retryable ASR or polish error. Temporary concurrency remains retryable. Durable organization admission and model failures retain the same problem codes, stop exhausted jobs and preserve their inputs for explicit retry. Existing App error codes and the voice protocol are unchanged. Synthetic socket tests cover all three speech stages, dictation and durable admission/model paths; focused race checks and positive socket/clarification regressions pass. No private recording was used. The implementation was tested before deployment; the separately approved shared-test management budget was published as CNY 50 without clearing used or unknown amounts.


Shared-test source `31ed4cba393410d4d35b945c0618db5de2a7344e` was activated with registered rollback `af0a61972607ef92bfb00331641e62b467a8b9f9`. The paired Ad Hoc 1.0 (47) uses App source `63ad30fe21d2999ebf2141251bacd5bff612fbf5`. Five public test readiness checks, before/after authenticated offsite recovery, image/source checks, scoped cleanup and full IPA readback passed. Schema/provider configuration and production processes were unchanged. The separately authorized CNY 50 management policy remained published; no existing charge or unknown amount was cleared. This delivery did not perform a new provider call, private-recording replay or phone acceptance. See [delivery evidence](evidence/journal-voice-budget-adhoc47-2026-11-14.json).

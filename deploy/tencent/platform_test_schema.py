"""Reviewed forward-only test migrations whose old APIs can still run safely."""

import hashlib
from pathlib import Path
import re
import tarfile

from ops_common import OperationError

# Exact reviewed changes preserve existing data and the previous API. Do not infer safety from SQL keywords.
ADDITIONS = {'migrations/0087_journal_metadata_jobs.sql': 'bc7fe4f612a555ecafd54e2e4f5aa6337e8591e4d38ca1bfb7760726c87f8495',
             'migrations/0085_prompt_voice_debug_samples.sql': '5792d54a5ce8ef99890028cbfea44a8077dc5201957b66989972b766404d88c2',
             'migrations/0086_prompt_recording_inputs.sql': 'bcc6040a222f62c25cc5b25910d13ebc419ae78704390f79c359d54243694f30',
             'migrations/0084_journal_voice_organization_jobs.sql': '26fed8215a2ed95c813ed6f5f7a48641d8ca245ec836be13949ea7faa33a4e25',
             'migrations/0066_privacy_consent_scopes.sql': 'd9c4daee552a498e258166107dbce5a79b4da91e3aa84abe7ffd204dd0b05068',
             'migrations/0065_journal_illustration_jobs.sql':
             '7788905018d96b960c109bad7a810fdfa503486c47975dbc59287811437c5ca6',
             'migrations/0066_verified_entitlement_environments.sql': '04b74a306bb945b495a7b842207a95234ea84d9d2f0df3f9d6090653ebeb00e9',
             'migrations/0067_journal_illustration_consent_scope.sql': '8e1ba4642191b15c8a5efe7891e6c445679ff38d9b49799bfce613baafff22cf',
             'migrations/0068_journal_read_aloud_quota.sql': '0133b95c95ae8d7297e8bc507d4f8aad9eff31089e4c1a2529ce55379533f7e0',
             'migrations/0069_journal_voice_catalog.sql': '3cc56f88627e5f31f952891e9ecc4bc829fb208d57d8f2d031a406cd60459c60',
             'migrations/0070_journal_read_aloud_consent.sql': '4b26bac5e6ef50e28c2284c888e077fb2fe7bff3ccef358daef4fd3a4e2e0a95',
             'migrations/0071_journal_simulator_read_aloud_consents.sql': '968c1b49952a41965312e9c47c88c08dc9c95affe5ea5d9a90dafb7b6f2b4631',
             'migrations/0072_health_guardian_consent_scope.sql': '987e13cd0bb2c6e06f3c9ef34349ff277dd58738d14cbe61724cc38982943574',
             'migrations/0073_album_development_subscription_products.sql': 'b2b984c582cb774881f06166716d600852da07b7b646e77c888744c01990e5f7',
             'migrations/0074_album_system_copy_locators.sql': 'd700b814fd9d1dcc8f3014f60db6677cc641cfa35faa6c7d2c3de4d149e16a0d',
             'migrations/0075_album_content_corrections.sql': '3c34d6cfdd03073c7ebbd41ed71edd48efdf76c303e6e96c8bfd20fded2dd63a',
             'migrations/0076_album_asset_favorites.sql': 'cd91317981f8d7215c06dc3af33c97cb3d6338a87ed620427e6dd43bfbbe32ff',
             'migrations/0077_album_collections.sql': '9a374139003cac4b9912f4be75c4f3542676dc5434479574f9835a07d825bdd4',
             'migrations/0078_album_asset_deletion_ledger.sql': 'ea23c6d57ad6c0929713049119a99ebc83cda71eb514d113469ee9efec23d194',
             'migrations/0079_platform_albums_app_attest.sql': '0aba31a0fd1e12eefff8952950a52af2d54918861dda5faf8a6174dade5104ab',
             'migrations/0080_album_photo_multipart.sql': 'b69af44ed45c2c2916266eb3d7c100e633a1fea07a4fd2a074f2a7d1b5c90fcc',
             'migrations/0081_album_photo_completion_fence.sql': '454ee51c7ed85cb4b5ed9297503468512d8cc268cb1a7fe61acb271eb5342bcd',
             'migrations/0082_album_retention_cleanup_schedule.sql': '7a62b38df7e4bc94e0dd67aa08bbd6714d34931546f1e9c30f5c4f6ad1e71eb1',
             'migrations/0083_album_record_erasure_schedule.sql': '536b576e4c0fc94c387aa288a0c550cee86068a3d1f39e552ad2c7f77326ecb1'}

# These revisions preserve the later, already-applied guardian and Journal scopes on replay.
CONSENT_REVISIONS = {
    'migrations/0067_journal_illustration_consent_scope.sql': (
        '8e1ba4642191b15c8a5efe7891e6c445679ff38d9b49799bfce613baafff22cf',
        '8e3c69abe8d8d93be346f10fb4b1baeec2c532a20f7e2aef467631553e4db7c1'),
    'migrations/0070_journal_read_aloud_consent.sql': (
        '4b26bac5e6ef50e28c2284c888e077fb2fe7bff3ccef358daef4fd3a4e2e0a95',
        '6b99f5815d58d2817d663789f7157e2a52a86004c81141d7ccd34e2c0c19ab53'),
}


def hashes(folder):
    with tarfile.open(folder / 'source.tar') as archive:
        members = [m for m in archive.getmembers() if m.isfile() and re.fullmatch(r'migrations/\d{4}_[^/]+\.sql', m.name)]
        if len({m.name for m in members}) != len(members):
            raise OperationError('duplicate database schemas in selected source')
        return {m.name: hashlib.sha256(archive.extractfile(m).read()).hexdigest() for m in members}


def plan(before, after):
    old, new = hashes(before), hashes(after)
    additions = {k: v for k, v in new.items() if k not in old}
    revisions = {k: (v, new.get(k)) for k, v in old.items() if new.get(k) != v}
    guardian = 'migrations/0072_health_guardian_consent_scope.sql'
    if (not old or any(CONSENT_REVISIONS.get(k) != v for k, v in revisions.items())
            or (revisions and old.get(guardian) != ADDITIONS[guardian])
            or any(v not in (ADDITIONS.get(k), CONSENT_REVISIONS.get(k, (None, None))[1])
                   or (k <= max(old) and k != 'migrations/0066_privacy_consent_scopes.sql')
                   for k, v in additions.items())):
        raise OperationError('unreviewed database schemas cannot be migrated or rolled back')
    return sorted(Path(k).name for k in old), sorted(Path(k).name for k in new)


def applied(runtime, project):
    return runtime.execute('platform-test-migration-names', [
        'docker', 'exec', project + '-mysql-1', 'sh', '-c',
        'MYSQL_PWD="$MYSQL_PASSWORD" exec mysql --user="$MYSQL_USER" --database=platform_test '
        '--batch --skip-column-names -e "SELECT name FROM schema_migrations ORDER BY name;"']).decode().splitlines()

import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

from platform_configuration import configure


class PlatformConfigurationTests(unittest.TestCase):
    def test_dedicated_flag_preserves_offer_and_credentials(self):
        with tempfile.TemporaryDirectory() as root:
            target = Path(root) / '.env.production'
            original = 'ADMIN_WRITES_ENABLED=false\nCREDENTIAL=fixture\n'
            target.write_text(original + 'PLATFORM_OPERATIONS_WRITES_ENABLED=false\n')
            target.chmod(0o600)
            configure(target, 'true')
            self.assertEqual(target.read_text(), original + 'PLATFORM_OPERATIONS_WRITES_ENABLED=true\n')
            self.assertEqual(target.stat().st_mode & 0o777, 0o600)
            configure(target, '')
            self.assertIn('PLATFORM_OPERATIONS_WRITES_ENABLED=true', target.read_text())
            with self.assertRaises(ValueError):
                configure(target, 'true\nADMIN_WRITES_ENABLED=true')
            self.assertTrue(target.read_text().startswith(original))

    def test_journal_quota_override_preserves_other_settings_and_rejects_invalid_values(self):
        with tempfile.TemporaryDirectory() as root:
            target = Path(root) / '.env.production'
            original = 'CREDENTIAL=fixture\nJOURNAL_TTS_MONTHLY_CHARACTERS=10000\n'
            target.write_text(original)
            target.chmod(0o600)
            configure(target, '', '50000')
            self.assertEqual(target.read_text(), 'CREDENTIAL=fixture\nJOURNAL_TTS_MONTHLY_CHARACTERS=50000\n')
            self.assertEqual(target.stat().st_mode & 0o777, 0o600)
            for value in ('0', '100000001', '-1', '5\nCREDENTIAL=other', '５０'):
                with self.subTest(value=value), self.assertRaises(ValueError):
                    configure(target, 'true', value)
                self.assertEqual(target.read_text(), 'CREDENTIAL=fixture\nJOURNAL_TTS_MONTHLY_CHARACTERS=50000\n')
            configure(target, '', '')
            self.assertIn('JOURNAL_TTS_MONTHLY_CHARACTERS=50000', target.read_text())

    def test_audio_pair_is_replaced_together_and_survives_repeated_staging(self):
        with tempfile.TemporaryDirectory() as root:
            target = Path(root) / '.env.production'
            original = 'JOURNAL_ARK_API_KEY=other-credential\nJOURNAL_TTS_MONTHLY_CHARACTERS=20000\n'
            target.write_text(original + 'JOURNAL_AUDIO_STORY_API_KEY=old\nJOURNAL_AUDIO_STORY_NANOS_PER_SECOND=1\n')
            target.chmod(0o600)
            for _ in range(2):
                configure(target, '', audio_key='dedicated-audio-credential', audio_rate='16666667')
            self.assertEqual(target.read_text(), original + 'JOURNAL_AUDIO_STORY_API_KEY=dedicated-audio-credential\n'
                             'JOURNAL_AUDIO_STORY_NANOS_PER_SECOND=16666667\n')
            self.assertEqual(target.stat().st_mode & 0o777, 0o600)

    def test_invalid_audio_pair_does_not_modify_any_setting_or_disclose_keys(self):
        with tempfile.TemporaryDirectory() as root:
            target = Path(root) / '.env.production'
            original = 'JOURNAL_ARK_API_KEY="another-platform-credential"\n'
            target.write_text(original)
            valid = 'dedicated-audio-credential'
            for key, rate in [('', '1'), (valid, ''), (valid, '0'), (valid, '1000000001'),
                              (valid, '5\nOTHER=true'), (valid, '５０'), (valid + '\nOTHER=true', '1'),
                              ('another-platform-credential', '1')]:
                with self.subTest(rate=rate), self.assertRaises(ValueError) as error:
                    configure(target, 'true', '10000', audio_key=key, audio_rate=rate)
                if key:
                    self.assertNotIn(key, str(error.exception))
                self.assertEqual(target.read_text(), original)

    @unittest.skipUnless(shutil.which('docker'), 'Docker Compose required')
    def test_only_production_gateway_inherits_audio_settings(self):
        compose = Path(__file__).resolve().parents[2] / 'compose.production.yaml'
        with tempfile.TemporaryDirectory() as root:
            target = Path(root) / '.env.production'
            target.touch(mode=0o600)
            configure(target, '', audio_key='dedicated-audio-credential', audio_rate='16666667')
            result = subprocess.run(
                ['docker', 'compose', '--env-file', str(target), '--profile', 'operations',
                 '-f', str(compose), 'config', '--format', 'json'],
                env={**os.environ, 'TELLYOUWHAT_ENV_FILE': str(target)},
                check=True, capture_output=True)
            services = json.loads(result.stdout)['services']
            self.assertIn('gateway', services)
            for name, service in services.items():
                env = service.get('environment', {})
                self.assertEqual(env.get('JOURNAL_AUDIO_STORY_API_KEY', ''),
                                 'dedicated-audio-credential' if name == 'gateway' else '', name)
                self.assertEqual(env.get('JOURNAL_AUDIO_STORY_NANOS_PER_SECOND', ''),
                                 '16666667' if name == 'gateway' else '', name)

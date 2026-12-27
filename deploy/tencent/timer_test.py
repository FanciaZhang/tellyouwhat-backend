"""Simulate the systemd boundary without touching a real host."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


class TimerTests(unittest.TestCase):
    def test_disabled_schedules_drift_repair_and_repeat_install(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            system = root / 'units'
            system.mkdir()
            (root / 'deploy/tencent').mkdir(parents=True)
            (root / 'deploy/tencent/operations.py').touch()
            (root / '.env.production').touch()
            installer = Path(__file__).with_name('install-operations.sh').read_text()
            script = root / 'install.sh'
            script.write_text(installer.replace('/opt/tellyouwhat/backend', tmp).replace('/etc/systemd/system', str(system)))
            for name, body in {
                'sudo': 'shift; exec "$@"',
                'id': 'exit 0',
                'stat': 'echo operator',
                'systemd-analyze': 'exit 0',
                'systemctl': """
                echo "$@" >> events
                case "$1" in
                is-active|is-enabled) test -f "$3";;
                disable) rm -f "$3";;
                enable) touch "$3";;
                daemon-reload) true;;
                *) exit 8;;
                esac"""
            }.items():
                f = root / name
                f.write_text('#!/bin/bash\n' + body)
                f.chmod(0o700)
            def run():
                (root / 'events').write_text('')
                subprocess.run(['bash', str(script)], cwd=tmp, check=True, capture_output=True,
                               env={**os.environ, 'PATH': tmp + ':' + os.environ['PATH']})
                return (root / 'events').read_text()
            for old in ['backup', 'restore']:
                (root / ('tellyouwhat-' + old + '.timer')).touch()
            events = run()
            self.assertEqual(events.count('disable --now'), 2)
            self.assertEqual(events.count('enable --now'), 3)
            self.assertIn('daemon-reload', events)
            events = run()
            self.assertNotIn('daemon-reload', events)
            self.assertNotIn('--now', events)
            (system / 'tellyouwhat-maintenance.timer').write_text('drift')
            self.assertIn('daemon-reload', run())
            (root / 'tellyouwhat-health.timer').unlink()
            self.assertIn('enable --now tellyouwhat-health.timer', run())
            service = system / 'tellyouwhat-operation@.service'
            self.assertIn('LoadCredential=production-env:', service.read_text())
            self.assertIn('TELLYOUWHAT_ENV_FILE=%d/production-env', service.read_text())
            (root / '.operations').mkdir()
            (root / '.operations/blue-green.json').write_text('{"current":{"path":".slots/blue/release"}}')
            (root / '.env.production').unlink()
            events = run()
            self.assertIn('daemon-reload', events)
            self.assertNotIn('--now', events)
            unit = service.read_text()
            self.assertIn('Environment=TELLYOUWHAT_REQUIRE_ACTIVE_SLOT=1', unit)
            self.assertNotIn('LoadCredential', unit)
            self.assertNotIn('.env.production', unit)
            self.assertNotIn('TELLYOUWHAT_ENV_FILE', unit)
            self.assertNotIn('daemon-reload', run())

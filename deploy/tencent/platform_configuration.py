#!/usr/bin/env python3
"""Apply dedicated operations settings to a staged release."""

import os
from pathlib import Path
import re
import sys

from ops_common import read_environment


def configure(filename, value, journal_tts_monthly_characters='', *, audio_key='', audio_rate=''):
    if not any((value, journal_tts_monthly_characters, audio_key, audio_rate)):
        return
    if value and value not in ('true', 'false'):
        raise ValueError('PLATFORM_OPERATIONS_WRITES_ENABLED must be true or false')
    if journal_tts_monthly_characters and (not journal_tts_monthly_characters.isascii()
            or not journal_tts_monthly_characters.isdecimal()
            or not 1 <= int(journal_tts_monthly_characters) <= 100_000_000):
        raise ValueError('JOURNAL_TTS_MONTHLY_CHARACTERS must be a bounded positive integer')
    updates = {}
    if value:
        updates['PLATFORM_OPERATIONS_WRITES_ENABLED'] = value
    if journal_tts_monthly_characters:
        updates['JOURNAL_TTS_MONTHLY_CHARACTERS'] = journal_tts_monthly_characters
    if audio_key or audio_rate:
        if (not re.fullmatch(r'[a-zA-Z0-9._-]{20,256}', audio_key)
                or not re.fullmatch(r'[1-9][0-9]{0,9}', audio_rate) or int(audio_rate) > 1_000_000_000):
            raise ValueError('Journal audio requires a dedicated credential and a valid rate')
        if any(key != 'JOURNAL_AUDIO_STORY_API_KEY' and setting == audio_key
               for key, setting in read_environment(filename).items()):
            raise ValueError('Journal audio requires a dedicated credential')
        updates['JOURNAL_AUDIO_STORY_API_KEY'] = audio_key
        updates['JOURNAL_AUDIO_STORY_NANOS_PER_SECOND'] = audio_rate
    target = Path(filename)
    lines = [line for line in target.read_text().splitlines()
             if line.strip().partition('=')[0] not in updates]
    lines.extend(key + '=' + setting for key, setting in updates.items())
    target.write_text('\n'.join(lines) + '\n')


if __name__ == '__main__':
    configure(sys.argv[1], os.environ.get('PLATFORM_OPERATIONS_WRITES_ENABLED', ''),
              os.environ.get('JOURNAL_TTS_MONTHLY_CHARACTERS', ''),
              audio_key=os.environ.get('JOURNAL_AUDIO_STORY_API_KEY', ''),
              audio_rate=os.environ.get('JOURNAL_AUDIO_STORY_NANOS_PER_SECOND', ''))

#!/usr/bin/env python3
"""Compatibility entry point: HTTP controls live in avm-release."""
import os
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
wrapper = str(ROOT / 'script/release/avm-release.sh')
os.execv('/bin/bash', ['/bin/bash', wrapper, 'http-controls'])

#!/usr/bin/env python3
"""Compatibility runner: content controls are Go tests in internal/release."""
import os
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
env = dict(os.environ, GOFLAGS='-mod=vendor', GOTOOLCHAIN=os.environ.get('GOTOOLCHAIN', 'auto'))
raise SystemExit(subprocess.call(
    ['go', 'test', '-count=1', './internal/release', '-run', '^(TestContent|TestParseVersion)'],
    cwd=ROOT, env=env))

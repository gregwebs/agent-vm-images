#!/usr/bin/env python3
"""Compatibility runner: evidence controls are Go tests in internal/release."""
import os
import subprocess
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
env = dict(os.environ, GOFLAGS='-mod=vendor', GOTOOLCHAIN=os.environ.get('GOTOOLCHAIN', 'auto'))
raise SystemExit(subprocess.call(
    ['go', 'test', '-count=1', './internal/release', '-run',
     '^(TestEvidence|TestSPDX|TestCheckVerified|TestRealGH|TestCheckCIBoot)'],
    cwd=ROOT, env=env))

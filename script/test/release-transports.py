#!/usr/bin/env python3
"""Compatibility entry point: transport controls live in avm-release."""
import os
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
wrapper = str(ROOT / 'script/release/avm-release.sh')
os.execv('/bin/bash', ['/bin/bash', wrapper, 'transports', *sys.argv[1:]])

#!/usr/bin/env python3
"""The shared deletion guard: the deleted implementations are absent and unnamed.

Two suites need the same three mechanisms — the Rust toolchain's deleted oracle
(``rust-toolchain-pins.py``) and the gopls closure's (``gopls-closure-parity.py``,
which is where #254's seven deleted files are checked). This module is the one
implementation of them, so a rule cannot be fixed in one table and left wrong in the
other:

* ``tracked(root)`` asks git for the checkout's file list. A failing ``git`` is red,
  never an empty list: an empty listing would make every "nothing names it" row pass
  over a checkout nobody read.
* ``without_region`` cuts a table's own exemption region out of the one file that
  owns the table, because a prohibition list has to spell what it prohibits. Every
  other byte of that file is scanned like any other file.
* ``imported_names`` reads a Python file's syntax tree for every module and every
  bound name an import references, so ``import x``, ``from x import y``,
  ``from y import (x)`` and any ``as`` alias are one rule. ``defined_names`` reads
  every function and class definition at any depth, so a renamed copy that keeps the
  deleted API is caught.
* ``scan`` applies one ``Table`` to one file set and returns findings. The live run
  and every reintroduction control call this same function: a control that took a
  different path would prove something about the control.

What a finding is: a rule sentence and the paths that broke it. The sentences are the
row names the suites print, so a red names the rule that failed.
"""
from __future__ import annotations

import ast
import dataclasses
import hashlib
import subprocess
from pathlib import Path


@dataclasses.dataclass(frozen=True)
class Table:
    """One prohibition table: what must not come back, and where it is looked for.

    ``files`` are paths that must not be listed; ``names`` are text patterns banned in
    every tracked file; ``modules`` and ``definitions`` are read from the syntax tree
    of every tracked Python file; ``digests`` are the sha256 of deleted bytes, banned
    as exact copies; ``machinery`` are text patterns banned only inside
    ``machinery_scope`` (path prefixes), because the machinery may legitimately serve
    another owner elsewhere. ``exemption`` is ``(owner, start, end)``: the one region
    of the one file that may spell the banned names.
    """

    files: tuple[str, ...] = ()
    names: tuple[str, ...] = ()
    modules: tuple[str, ...] = ()
    definitions: tuple[str, ...] = ()
    digests: tuple[str, ...] = ()
    machinery: tuple[str, ...] = ()
    machinery_scope: tuple[str, ...] = ()
    machinery_label: str = 'the fixtures and suites'
    exemption: tuple[str, str, str] | None = None


@dataclasses.dataclass(frozen=True)
class Finding:
    """One rule broken, with the files that broke it."""

    rule: str
    paths: tuple[str, ...]

    def __str__(self) -> str:
        return f'{self.rule} ({list(self.paths[:6])})'


def tracked(root: Path) -> list[str]:
    """Every tracked path, relative to ``root``. A failing git is an exception, not [].

    ``check=True`` is the point: a repository whose ``git ls-files`` failed would
    otherwise look like a checkout with nothing in it, and every absence row over it
    would pass.
    """
    result = subprocess.run(['git', '-C', str(root), 'ls-files', '-z'],
                            capture_output=True, check=True)
    return [name for name in result.stdout.decode('utf-8', 'replace').split('\0') if name]


def without_region(relative: str, body: str, owner: Path, start: str, end: str) -> str:
    """This table's own exemption: the declared region of the one file that owns it.

    A prohibition list has to spell what it prohibits, so the region between ``start``
    and ``end`` is cut out before that file is scanned. A marker that is missing or out
    of order leaves the body untouched, so the file is then scanned whole — an
    exemption that cannot be located cannot widen the check.
    """
    if Path(relative).resolve() != Path(owner).resolve():
        return body
    try:
        first = body.index(start)
        last = body.index(end, first)
    except ValueError:
        return body
    return body[:first] + body[last:]


def imported_names(body: str) -> set[str]:
    """Every module *and* bound name one Python file imports, however spelled.

    ``ImportFrom`` contributes the module it imports from (`from x import y` — `x`)
    and each name it binds (`from x import (y)` — `y`), both with any alias resolved
    to the imported name: an alias changes nothing about where the code comes from.
    """
    names: set[str] = set()
    for node in ast.walk(ast.parse(body)):
        if isinstance(node, ast.Import):
            names.update(alias.name.split('.')[0] for alias in node.names)
        elif isinstance(node, ast.ImportFrom):
            if node.level == 0 and node.module:
                names.add(node.module.split('.')[0])
            names.update(alias.name.split('.')[0] for alias in node.names)
    return names


def defined_names(body: str) -> set[str]:
    """Every function and class name defined anywhere in one Python file."""
    names: set[str] = set()
    for node in ast.walk(ast.parse(body)):
        if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
            names.add(node.name)
    return names


def scan(files: 'list[tuple[str, str]]', table: Table) -> list[Finding]:
    """Apply one table to one file set: ``(relative path, decoded body)`` pairs."""
    listing = {relative for relative, _body in files}
    findings: list[Finding] = []
    for path in table.files:
        if path in listing:
            findings.append(Finding(f'{path} is absent', (path,)))
    bodies = [(relative, _without(relative, body, table))
              for relative, body in files]
    for name in table.names:
        broken = tuple(relative for relative, body in bodies if name in body)
        if broken:
            findings.append(Finding(f"no tracked file names {name!r}", broken))
    unreadable: list[str] = []
    imports: dict[str, list[str]] = {name: [] for name in table.modules}
    definitions: dict[str, list[str]] = {name: [] for name in table.definitions}
    for relative, body in bodies:
        if not relative.endswith('.py'):
            continue
        try:
            modules = imported_names(body)
            defined = defined_names(body)
        except SyntaxError:
            unreadable.append(relative)
            continue
        for name in table.modules:
            if name in modules:
                imports[name].append(relative)
        for name in table.definitions:
            if name in defined:
                definitions[name].append(relative)
    if table.modules or table.definitions:
        findings.append(Finding('every tracked Python file parses, so the import scan '
                                'covers it', tuple(unreadable))) if unreadable else None
    for name in table.modules:
        if imports[name]:
            findings.append(Finding(f"no tracked Python file imports {name!r}",
                                    tuple(imports[name])))
    for name in table.definitions:
        if definitions[name]:
            findings.append(Finding(f"no tracked Python file defines {name!r}",
                                    tuple(definitions[name])))
    if table.digests:
        copied = tuple(relative for relative, body in bodies
                       if hashlib.sha256(body.encode()).hexdigest() in table.digests)
        if copied:
            findings.append(Finding('no tracked file is a byte copy of a deleted file',
                                    copied))
    if table.machinery:
        scoped = [(relative, _without(relative, body, table)) for relative, body in files
                  if relative.startswith(table.machinery_scope)]
        for name in table.machinery:
            broken = tuple(relative for relative, body in scoped if name in body)
            if broken:
                findings.append(Finding(f'{table.machinery_label} do not name {name!r}',
                                        broken))
    return findings


def _without(relative: str, body: str, table: Table) -> str:
    if table.exemption is None:
        return body
    owner, start, end = table.exemption
    return without_region(relative, body, Path(owner), start, end)

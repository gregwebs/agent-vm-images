#!/usr/bin/env python3
"""Black-box dsh-only upgrade workflow, alongside unchanged Pi/bridge tests."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parents[2]


def composed_contract():
    """The composed helper directory: the outer context's, else a native build."""
    exported = os.environ.get('RECIPE_CONTRACT_CONTEXT')
    if exported and (Path(exported) / 'out/recipe-contract').is_file():
        return Path(exported)
    result = subprocess.run(['bash', str(ROOT / 'script/build/recipe-contract.sh'), '--native'],
                            capture_output=True, text=True)
    if result.returncode:
        raise SystemExit('cannot build the native recipe-contract helper: '
                         + (result.stderr.strip() or 'no diagnostic'))
    return Path(result.stdout.strip())
INPUTS = ('package.json', 'pnpm-lock.yaml', 'pnpm-workspace.yaml', 'pnpm-inputs.sha256')
# The inclusive rollback matrix: one forward failure at each of the five destinations,
# and one restore failure at each destination up to and including it. A reviewed count,
# not a minimum found by trial.
MATRIX_CELLS = 20
OVERRIDES = {'@deepseek-ai/dsh>@deepseek-ai/cordis': '4.0.2',
             '@deepseek-ai/dsh>@deepseek-ai/cordis-plugin-loader': '1.0.3',
             '@deepseek-ai/dsh>@deepseek-ai/cordis-plugin-timer': '1.1.4',
             '@deepseek-ai/dsh>@deepseek-ai/cordis-plugin-include': '1.0.7'}


def fixture_writer() -> Path:
    """The `-tags example_fixture` writer, built once for the whole suite.

    The fixture checkout is a copy without cmd/avm-pin, so the upgrade's locator
    takes PATH's avm-pin -- the wrapper Case installs, which logs the publication and
    execs this binary. The seams it honours are compiled into this build alone.
    """
    result = subprocess.run(['bash', str(ROOT / 'script/build/avm-pin.sh'), '--fixture'],
                            capture_output=True, text=True)
    if result.returncode:
        raise SystemExit('cannot build the fixture avm-pin writer: '
                         + (result.stderr.strip() or 'no diagnostic'))
    return Path(result.stdout.strip()).resolve()


AVM_PIN: Path | None = None
# A trivial consumer harness for cases whose subject is not the focused gate. It is
# installed at construction time (`fast_gate=True`) or later, when one case needs both
# the real gate as a witness and a cheap leg for its ordering.
FAST_GATE = ('#!/usr/bin/env bash\n'
             '# Publication-only fixture: see the fast_gate note in script/test/dsh-upgrade.py.\n'
             'set -euo pipefail\n'
             'printf \'fast-gate-consumers: %s docker-config=%s\\n\' "$*" "${DOCKER_CONFIG-<unset>}"\n')


def pins(prefix):
    (prefix / INPUTS[-1]).write_text(''.join(hashlib.sha256((prefix / name).read_bytes()).hexdigest() + '  ' + name + '\n' for name in INPUTS[:3]))


class Case:
    """One disposable copy of the dsh sources plus the fake manager/Docker tools.

    `fast_gate` substitutes a trivial consumer harness for the real focused one.
    It is used only for cases whose subject is derivation/publication ordering
    after the gate: the real harness ordering proof is asserted by the `default`
    success case and the two gate-failure cases, so repeating it in every one of
    the twenty publish/rollback positions would cost ~25 s each for no coverage.
    """

    def __init__(self, root, name, fast_gate=False):
        self.root = root / name
        self.root.mkdir()
        for source in ['images/tools/dsh', 'images/pnpm', 'script/build']:
            shutil.copytree(ROOT / source, self.root / source, ignore=shutil.ignore_patterns('__pycache__'))
        # The dsh sources are adapters over the shared project module: a scratch
        # checkout has to carry both, exactly as the Docker mount topology does.
        for shared in ('pnpm-project.py', 'pnpm-host-manager.py'):
            shutil.copyfile(ROOT / 'images/tools' / shared, self.root / 'images/tools' / shared)
        for source in ['script/test/standard-node-consumers.sh', 'script/test/standard-node-consumers.py',
                       'script/test/standard-node-dsh.py', 'script/test/host-watchdog.py']:
            destination = self.root / source
            destination.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(ROOT / source, destination)
        if fast_gate:
            self.fast_gate()
        (self.root / 'images/standard').mkdir()
        shutil.copyfile(ROOT / 'images/standard/Dockerfile', self.root / 'images/standard/Dockerfile')
        (self.root / 'pnpm').mkdir()
        shutil.copyfile(ROOT / 'images/pnpm/pin.json', self.root / 'pnpm/pin.json')
        self.prefix = self.root / 'images/tools/dsh'
        seed = ROOT / 'script/test/fixtures/pnpm-lock/derivation'
        manifest = json.loads((seed / 'package.json').read_text())
        workspace = json.loads((seed / 'pnpm-workspace.yaml').read_text())
        workspace['overrides'] = OVERRIDES
        graph = json.loads((seed / 'pnpm-lock.yaml').read_text())
        graph['overrides'] = OVERRIDES
        graph['snapshots']['declarations@1.0.0']['dependencies'] = {
            '@deepseek-ai/cordis': '4.0.2', '@deepseek-ai/cordis-plugin-loader': '1.0.3(@deepseek-ai/cordis@4.0.2)',
            '@deepseek-ai/cordis-plugin-timer': '1.1.4', '@deepseek-ai/cordis-plugin-include': '1.0.7'}
        for filename, document in [('package.json', manifest), ('pnpm-workspace.yaml', workspace), ('pnpm-lock.yaml', graph)]:
            (self.prefix / filename).write_text(json.dumps(document, indent=2) + '\n')
        pins(self.prefix)
        self.graph = self.root / 'graph.json'
        self.graph.write_text(json.dumps(graph))
        self.tools = self.root / 'bin'
        self.tools.mkdir()
        script = (ROOT / 'script/test/fixtures/dsh/upgrade-tools.py').read_text()
        native = self.tools / 'tools.py'
        native.write_text('#!' + sys.executable + '\n' + script.split('\n', 1)[1])
        native.chmod(0o755)
        for tool in ['npm', 'pnpm-fixture', 'cp', 'docker', 'python3', 'git', 'go', 'rm']:
            (self.tools / tool).symlink_to('tools.py')
        # The publisher, on the locator's PATH route. The wrapper records the argv so a
        # row can prove the focused gate consumed the staged inputs before the
        # publication ran, then replaces itself with the fixture writer: the upgrade
        # `exec`s avm-pin, and so does this.
        wrapper = self.tools / 'avm-pin'
        wrapper.write_text('#!/bin/sh\n'
                           'printf \'{"kind": "avm-pin", "value": ["%s"]}\\n\' "$*" '
                           '>>"$DSH_TEST_LOG"\n'
                           'exec "$DSH_TEST_AVM_PIN" "$@"\n')
        wrapper.chmod(0o755)
        # The authorized manager seam intentionally refuses symlink executables.
        (self.tools / 'pnpm-fixture').unlink()
        shutil.copyfile(native, self.tools / 'pnpm-fixture')
        (self.tools / 'pnpm-fixture').chmod(0o755)
        # A developer upgrade authorizes its composed helper directory before the
        # first graph check, so this scratch checkout carries a real one. Building it
        # here, before the fake `go` below enters PATH, keeps the helper authentic.
        self.native_contract = self.root / 'native-contract'
        shutil.copytree(composed_contract() / 'out', self.native_contract)
        # The focused consumer harness mounts a composed helper directory and execs
        # `recipe-contract` from it. A fixture stands in for the Linux cross-build,
        # so these cases neither compile Go nor mount the source-only module.
        self.contract = self.root / 'contexts' / 'linux-arm64'
        (self.contract / 'out').mkdir(parents=True)
        (self.contract / 'out/recipe-contract').write_bytes(b'fixture helper')
        (self.contract / 'out/run-install.sh').write_text('fixture run-install\n')
        self.targets = [self.prefix / name for name in INPUTS] + [self.root / 'images/standard/Dockerfile']
        self.before = [target.read_bytes() for target in self.targets]
        self.log = self.root / 'events.jsonl'
        self.state = self.root / 'docker.json'
        # What the publisher was handed, and the order in which it copied: the shell
        # suites used to read that out of a fake `cp`, which the Go publisher never runs.
        self.capture = self.root / 'capture'
        self.env = {key: value for key, value in os.environ.items() if not key.lower().startswith(('npm_config_', 'pnpm_config_', 'corepack_'))
                    and key not in ['NODE_OPTIONS', 'NODE_PATH', 'BUN_OPTIONS', 'NODE_EXTRA_CA_CERTS', 'AGENT_VM_DSH_PNPM_PACKAGE', 'AGENT_VM_FIXTURE_BASE_PNPM', 'DSH_TEST_UPSTREAM']}
        self.env.update(PATH=str(self.tools) + os.pathsep + os.environ['PATH'], TMPDIR=str(self.root),
                        AGENT_VM_FIXTURE_ROOT=str(self.root), AGENT_VM_FIXTURE_PNPM=str(self.tools / 'pnpm-fixture'),
                        AGENT_VM_CONTRACT_DIR=str(self.native_contract),
                        RECIPE_CONTRACT_CONTEXT=str(self.contract),
                        DSH_TEST_REPO=str(ROOT), DSH_TEST_GRAPH=str(self.graph), DSH_TEST_LOG=str(self.log),
                        DSH_TEST_AVM_PIN=str(AVM_PIN), AVM_PIN_FIXTURE_CAPTURE=str(self.capture),
                        DSH_TEST_TARGETS=json.dumps(list(map(str, self.targets))), AVM_FAKE_STATE=str(self.state))

    def fast_gate(self):
        """Substitute the trivial harness for the real focused one."""
        (self.root / 'script/test/standard-node-consumers.sh').write_text(FAST_GATE)

    def record_adapter(self):
        """Make the native adapter invocation an event, then run the real adapter.

        The focused harness's `go version` is not a build, so a floor over `go` alone
        cannot witness that the recipe-contract build is observable. This wrapper logs
        the adapter call a moved refusal would reach and then execs the same script.
        """
        script = self.root / 'script/build/recipe-contract.sh'
        real = self.root / 'script/build/recipe-contract-real.sh'
        script.rename(real)
        script.write_text('#!/usr/bin/env bash\n'
                          'set -euo pipefail\n'
                          'printf \'{"kind": "recipe-build", "value": ["%s"]}\\n\' "$*" >>"$DSH_TEST_LOG"\n'
                          'exec bash "$(dirname "$0")/recipe-contract-real.sh" "$@"\n')
        script.chmod(0o755)

    def clean_checkout(self):
        """Model a source checkout: no AGENT_VM_CONTRACT_DIR, only a composed build.

        The fixture's `go` refuses to build, so the adapter's offline reuse form
        (RECIPE_CONTRACT_CONTEXT in script/build/recipe-contract.sh) stands in for the
        compile a host checkout would run. What the case proves is that upgrade-dsh.sh
        reaches that adapter at all: while the fallback sat below the guard, the guard
        refused this environment before the build written for exactly this case.
        """
        context = self.root / 'host-build'
        context.mkdir()
        self.native_contract = self.native_contract.rename(context / 'out')
        self.env.pop('AGENT_VM_CONTRACT_DIR')
        self.env['RECIPE_CONTRACT_CONTEXT'] = str(context)

    def run(self, args=(), mode='', gate='positive', seams='', upstream='', cwd=None, overrides=None):
        self.log.write_text('')
        self.state.write_text(json.dumps({'commands': [], 'containers': [], 'volume': None, 'network': None}))
        env = dict(self.env, **(overrides or {}), DSH_TEST_MODE=mode, AVM_FAKE_CASE=gate,
                   DSH_TEST_UPSTREAM=upstream, AVM_PIN_FIXTURE_SEAMS=seams)
        with tempfile.TemporaryFile() as output:
            result = subprocess.run(['/bin/bash', str(self.prefix / 'upgrade-dsh.sh'), *args], env=env, cwd=cwd,
                                    stdout=output, stderr=output, timeout=120)
            output.seek(0)
            self.output = output.read().decode()
        self.events = [json.loads(line) for line in self.log.read_text().splitlines()]
        self.status = result.returncode
        return self.status

    def run_paused(self, seams, mode='', args=('next',), gate='positive'):
        """Start the upgrade and deliver SIGTERM at the window named by `seams`.

        The fixture seam blocks at the named phase and is released by the delivered
        signal, never by a timer (#248): the row cannot pass by racing a sleep, and a
        seam that never fired fails the run instead of publishing.
        """
        self.log.write_text('')
        self.state.write_text(json.dumps({'commands': [], 'containers': [], 'volume': None, 'network': None}))
        env = dict(self.env, DSH_TEST_MODE=mode, AVM_FAKE_CASE=gate, DSH_TEST_UPSTREAM='',
                   AVM_PIN_FIXTURE_SEAMS=seams)
        with tempfile.TemporaryFile() as output:
            process = subprocess.Popen(['/bin/bash', str(self.prefix / 'upgrade-dsh.sh'), *args], env=env,
                                       stdout=output, stderr=output)
            deadline = time.time() + 120
            marker = False
            while time.time() < deadline:
                output.flush()
                output.seek(0)
                if 'avm-pin-fixture: paused at ' in output.read().decode(errors='replace'):
                    marker = True
                    break
                if process.poll() is not None:
                    break
                time.sleep(0.05)
            if not marker:
                process.kill()
                process.wait()
                output.seek(0)
                raise AssertionError('the fixture seam never paused: ' + output.read().decode())
            process.terminate()
            self.status = process.wait(timeout=120)
            output.seek(0)
            self.output = output.read().decode()
        self.events = [json.loads(line) for line in self.log.read_text().splitlines()]
        return self.status

    def retained(self):
        """The two directories an undecided or incomplete outcome prints."""
        work = next((Path(line.split('recovery material retained at ', 1)[1])
                     for line in self.output.splitlines()
                     if line.startswith('recovery material retained at ')), None)
        owner = next((Path(line.split('owner scratch retained at ', 1)[1])
                      for line in self.output.splitlines()
                      if line.startswith('owner scratch retained at ')), None)
        return work, owner

    def copies(self, kind):
        """The destination indices the publisher's own copy hook recorded, in order."""
        log = self.capture / 'copies.log'
        assert log.is_file(), 'the publication recorded no copies: ' + self.output[-2000:]
        return [int(line.split()[1]) for line in log.read_text().splitlines()
                if line.startswith(kind + ' ')]

    def read_only_scratch(self):
        """A read-only directory holding a file, inside the invocation scratch.

        #138's observed cause: a directory the publisher cannot empty, so its own
        scratch removal fails after a decided success. A read-only *file* would not
        fail a root-run test; this row is run as a normal user, as #138 was.
        """
        holder = self.root / 'harness'
        holder.write_text('#!/usr/bin/env bash\n'
                          '# Publication-only fixture: see the fast_gate note in script/test/dsh-upgrade.py.\n'
                          'set -euo pipefail\n'
                          f'for scratch in {self.root}/dsh-upgrade.*; do\n'
                          '  mkdir -p "$scratch/locked"\n'
                          '  : >"$scratch/locked/entry"\n'
                          '  chmod 0500 "$scratch/locked"\n'
                          'done\n'
                          'printf \'fast-gate-consumers: %s docker-config=%s\\n\' "$*" "${DOCKER_CONFIG-<unset>}"\n')
        harness = self.root / 'script/test/standard-node-consumers.sh'
        harness.write_text(holder.read_text())
        holder.unlink()

    def unchanged(self):
        assert [target.read_bytes() for target in self.targets] == self.before, self.output

    def dockerfile_with_label(self, version):
        """The original Dockerfile with its dsh label fallback set by the helper itself.

        The subject is the helper the run uses, not a copy of its rule: the suite runs
        `dockerfile-label.sh` on the original bytes, so a hand-written regex here
        cannot agree with a broken helper.
        """
        probe = self.root / 'expected-Dockerfile'
        probe.write_bytes(self.before[-1])
        subprocess.run(['bash', '-c', '. "$1"; set_version_label "$2" dsh AGENT_VERSION_DSH "$3"', '_',
                        str(ROOT / 'script/build/dockerfile-label.sh'), str(probe), version], check=True)
        return probe.read_bytes()

    def clean(self):
        state = json.loads(self.state.read_text())
        assert not state['containers'] and not state['volume'], state


def docker_client_config_cases(root):
    """The caller's Docker client configuration is not manager state."""
    # The redirect to a private HOME must not hide the operator's Docker client
    # configuration: the gate's `context show`/`buildx inspect` resolve
    # $DOCKER_CONFIG first and $HOME/.docker second (`docker --help`, `--config`),
    # so the caller's directory is the only thing that keeps the buildx plugin
    # directory and `currentContext` readable. The operator here relies on that
    # default rather than on an exported variable.
    operator_home = root / 'operator-home'
    (operator_home / '.docker').mkdir(parents=True)
    (operator_home / '.docker/config.json').write_text(json.dumps(
        {'auths': {}, 'currentContext': 'colima',
         'cliPluginsExtraDirs': ['/opt/homebrew/lib/docker/cli-plugins']}))
    case = Case(root, 'docker-config')
    case.env.update(HOME=str(operator_home))
    case.env.pop('DOCKER_CONFIG', None)
    assert case.run() == 0, case.output
    configs = [event['value']['config'] for event in case.events if event['kind'] == 'docker']
    assert configs, case.output  # the real focused gate really ran the client
    # Exactly the operator's directory, so neither the redirect's own HOME nor an
    # invented path was used.
    assert set(configs) == {str(operator_home / '.docker')}, (configs, case.output)
    print('dsh upgrade: caller Docker client configuration survives the HOME redirect PASS')
    # A caller with neither DOCKER_CONFIG nor $HOME/.docker has nothing to
    # preserve: no path is invented and no directory is created.
    bare_home = root / 'bare-home'
    bare_home.mkdir()
    case = Case(root, 'docker-config-absent', fast_gate=True)
    case.env.update(HOME=str(bare_home))
    case.env.pop('DOCKER_CONFIG', None)
    assert case.run() == 0, case.output
    assert 'docker-config=<unset>' in case.output, case.output
    assert not (bare_home / '.docker').exists()
    print('dsh upgrade: absent Docker client configuration is not invented PASS')
    # An explicit caller value is passed through verbatim, existing or not.
    case = Case(root, 'docker-config-explicit', fast_gate=True)
    case.env.update(HOME=str(operator_home), DOCKER_CONFIG='/nonexistent/client-config')
    assert case.run() == 0, case.output
    assert 'docker-config=/nonexistent/client-config' in case.output, case.output
    print('dsh upgrade: caller DOCKER_CONFIG passes through the HOME redirect PASS')

def rule_rows(root):
    """The seven rules that had no row before #263, each with its mutation in mind.

    Every row leaves the five sources untouched and records the same event log, so a
    rule that moves below a child is visible here rather than only in a review.
    """
    # 1. Runtime injection: a Node preload would make every later check untrustworthy,
    #    so it is refused before any child.
    case = Case(root, 'runtime-injection')
    case.env['NODE_OPTIONS'] = '--require=/tmp/evil.js'
    assert case.run() == 1, case.output
    assert 'runtime injection is unsupported' in case.output, case.output
    assert [event for event in case.events if event['kind'] != 'avm-pin'] == [], case.events
    case.unchanged(); case.clean()
    print('dsh upgrade: runtime injection is refused before any child PASS')

    # 2. The CI refusal, and its scope: a real manager is refused in CI, the fixture
    #    manager (which the same code path uses) is not.
    case = Case(root, 'ci-refusal')
    case.env.update(GITHUB_ACTIONS='true')
    case.env.pop('AGENT_VM_FIXTURE_PNPM', None)
    case.env.pop('AGENT_VM_FIXTURE_ROOT', None)
    assert case.run() == 1, case.output
    assert 'developer upgrade cannot run in GitHub Actions' in case.output, case.output
    assert [event for event in case.events if event['kind'] != 'avm-pin'] == [], case.events
    case.unchanged(); case.clean()
    case = Case(root, 'ci-refusal-scoped', fast_gate=True)
    case.env.update(GITHUB_ACTIONS='true')
    assert case.run() == 0, case.output
    case.clean()
    print('dsh upgrade: the CI refusal is scoped to the real manager PASS')

    # 3. The unsupported base: the pin must be the one reviewed manager.
    case = Case(root, 'unsupported-base', fast_gate=True)
    # The base pin and the manifest both say 12.0.0, so no other *refusal* shadows the
    # base rule. Deleting it is still not accepted: the run then fails in pnpm-lock on
    # the committed bytes, so the row reddens on the message rather than on a status.
    (case.root / 'images/pnpm/pin.json').write_text(json.dumps({'version': '12.0.0'}, indent=2) + '\n')
    manifest = json.loads((case.prefix / 'package.json').read_text())
    manifest['packageManager'] = 'pnpm@12.0.0'
    (case.prefix / 'package.json').write_text(json.dumps(manifest, indent=2) + '\n')
    pins(case.prefix)
    before = [target.read_bytes() for target in case.targets]
    assert case.run() == 1, case.output
    assert 'unsupported base manager' in case.output, case.output
    assert [event for event in case.events if event['kind'] != 'avm-pin'] == [], case.events
    assert [target.read_bytes() for target in case.targets] == before
    case.clean()
    print('dsh upgrade: an unreviewed base manager is refused PASS')

    # The documented interface accepts empty-or-base, and the entry point this replaces
    # treated `--pnpm ''` as "not given". Parity, witnessed rather than tightened.
    case = Case(root, 'pnpm-empty', fast_gate=True)
    assert case.run(['--pnpm', '']) == 0, case.output
    assert json.loads(case.targets[0].read_text())['dependencies']['@deepseek-ai/dsh'] == '0.1.5-rc.2'
    assert '==> pinned @deepseek-ai/dsh@0.1.5-rc.2' in case.output, case.output
    case.clean()
    print('dsh upgrade: an empty --pnpm is the base pin, as before PASS')

    # 4. packageManager is an assertion, not another selection.
    case = Case(root, 'package-manager-mismatch', fast_gate=True)
    manifest = json.loads((case.prefix / 'package.json').read_text())
    manifest['packageManager'] = 'pnpm@12.0.0'
    (case.prefix / 'package.json').write_text(json.dumps(manifest, indent=2) + '\n')
    pins(case.prefix)
    before = (case.prefix / 'package.json').read_bytes()
    # The canonical owner is the dsh project reader the composed helper runs; the
    # writer no longer restates the rule.
    #
    # Unchanged map (refresh path): `pnpm-lock check` (pnpmlock.ReadDshProject) refuses
    # first, and `dsh-prepare-lock` is a second authority behind it. Deleting the
    # reader's assertion therefore changes the message, not the status.
    assert case.run() == 1, case.output
    assert 'manifest.packageManager: expected "pnpm@11.11.0"' in case.output, case.output
    assert (case.prefix / 'package.json').read_bytes() == before
    assert not (case.capture / 'copies.log').exists(), case.output
    # Changed map (reviewed overrides): prepare-lock is not on this path, so the reader
    # is the only authority and deleting its assertion is accepted.
    proposal = case.root / 'reviewed.json'
    proposal.write_text(json.dumps(dict(OVERRIDES, **{
        '@deepseek-ai/dsh>@deepseek-ai/cordis-plugin-timer': '1.1.5'})))
    assert case.run(['--cordis-overrides', str(proposal)], 'changed-map') == 1, case.output
    assert 'manifest.packageManager: expected "pnpm@11.11.0"' in case.output, case.output
    assert (case.prefix / 'package.json').read_bytes() == before
    assert not (case.capture / 'copies.log').exists(), case.output
    case.clean()
    print('dsh upgrade: packageManager disagreement is refused on both paths PASS')

    # 5. A lock-generation tree must not reach the gate. The reviewed-map branch is
    #    the one where prepare-lock.sh's own check does not shadow this rule.
    case = Case(root, 'lock-installed-tree')
    proposal = case.root / 'reviewed.json'
    proposal.write_text(json.dumps(dict(OVERRIDES, **{
        '@deepseek-ai/dsh>@deepseek-ai/cordis-plugin-timer': '1.1.5'})))
    assert case.run(['--cordis-overrides', str(proposal)], 'node-modules') == 1, case.output
    assert 'lock generation installed a tree' in case.output, case.output
    # The real focused harness is the gate this refusal must precede: neither its
    # output nor a docker event exists, so the negative is over a gate that can emit.
    assert 'standard-node-consumers' not in case.output, case.output
    assert not any(event['kind'] == 'docker' for event in case.events), case.events
    case.unchanged(); case.clean()
    print('dsh upgrade: node_modules after lock generation is refused PASS')

    # 6. A relative Cordis path is resolved once, against the caller's directory. From
    #    the repository root the spelling names the tracked file and collides; from
    #    another directory the same spelling names a different file and is the
    #    caller's.
    case = Case(root, 'relative-cordis', fast_gate=True)
    assert case.run(['--propose-cordis-overrides', 'reviewed.json'], 'changed-map',
                    cwd=str(case.root)) == 0, case.output
    proposal = case.root / 'reviewed.json'
    timer = '@deepseek-ai/dsh>@deepseek-ai/cordis-plugin-timer'
    assert json.loads(proposal.read_text())[timer] == '1.1.5', case.output
    elsewhere = case.root / 'elsewhere'
    (elsewhere / 'images/tools/dsh').mkdir(parents=True)
    (elsewhere / 'reviewed.json').write_text(proposal.read_text())
    # The same relative spelling from another working directory is another file: the
    # tracked-collision check must see the caller's file, not the repository's.
    assert case.run(['--propose-cordis-overrides', 'images/tools/dsh/package.json'], 'changed-map',
                    cwd=str(elsewhere)) == 0, case.output
    written = json.loads((elsewhere / 'images/tools/dsh/package.json').read_text())
    assert written.get(timer) == '1.1.5', (written, case.output)
    # From the repository root the same spelling *is* the tracked file.
    assert case.run(['--propose-cordis-overrides', 'images/tools/dsh/package.json'], 'changed-map',
                    cwd=str(case.root)) == 1, case.output
    assert 'proposal collides with tracked source' in case.output, case.output
    # And the reviewed map, given relatively from another directory, decides the graph.
    assert case.run(['--cordis-overrides', 'reviewed.json'], 'changed-map', cwd=str(elsewhere)) == 0, case.output
    assert json.loads(case.targets[0].read_text())['dependencies']['@deepseek-ai/dsh'] == '0.1.5-rc.2'
    case.clean()
    print('dsh upgrade: a relative Cordis path is resolved against the caller PASS')

    # 7. A signal while a child is running: the one owner cancels the run, ends the
    #    child's process group, removes the scratch and exits 128+N with the sources
    #    untouched. The manager blocks on a ready marker and is released by the
    #    delivered TERM, never by a timer.
    case = Case(root, 'pre-publication-signal')
    ready = case.root / 'manager-ready.json'
    case.log.write_text('')
    case.state.write_text(json.dumps({'commands': [], 'containers': [], 'volume': None, 'network': None}))
    env = dict(case.env, DSH_TEST_MODE='pause-manager', AVM_FAKE_CASE='positive',
               DSH_TEST_UPSTREAM='', AVM_PIN_FIXTURE_SEAMS='', DSH_TEST_READY=str(ready))
    with tempfile.TemporaryFile() as output:
        process = subprocess.Popen(['/bin/bash', str(case.prefix / 'upgrade-dsh.sh'), 'next'], env=env,
                                   stdout=output, stderr=output)
        deadline = time.time() + 120
        while time.time() < deadline and not ready.exists() and process.poll() is None:
            time.sleep(0.05)
        assert ready.exists(), 'the manager never started'
        pid = json.loads(ready.read_text())['pid']
        process.terminate()
        case.status = process.wait(timeout=120)
        output.seek(0)
        case.output = output.read().decode()
    case.events = [json.loads(line) for line in case.log.read_text().splitlines()]
    assert case.status == 143, (case.status, case.output)
    assert 'interrupted before publication; sources unchanged' in case.output, case.output
    assert '==> pinned ' not in case.output, case.output
    case.unchanged()
    for _ in range(200):
        try:
            os.kill(pid, 0)
        except ProcessLookupError:
            break
        time.sleep(0.05)
    else:
        raise AssertionError('the manager survived the signal: ' + case.output)
    assert not any(path.name.startswith(('dsh-upgrade.', 'pin-publish.')) for path in case.root.iterdir()), case.output
    case.clean()
    print('dsh upgrade: a pre-publication signal ends the child and removes the scratch PASS')

    # 7b. The same signal, but the manager reacts to TERM by failing fast with an auth
    #     error. The writer's child returns 1; that cancellation must not decide the
    #     run's status, so the row asserts 143 and the owner's line, not the child's.
    case = Case(root, 'pre-publication-signal-term-error', fast_gate=True)
    ready = case.root / 'manager-ready.json'
    case.log.write_text('')
    case.state.write_text(json.dumps({'commands': [], 'containers': [], 'volume': None, 'network': None}))
    marker = case.root / 'manager-term-marker'
    env = dict(case.env, DSH_TEST_MODE='manager-term-error', AVM_FAKE_CASE='positive',
               DSH_TEST_UPSTREAM='', AVM_PIN_FIXTURE_SEAMS='', DSH_TEST_READY=str(ready),
               DSH_TEST_TERM_MARKER=str(marker))
    with tempfile.TemporaryFile() as output:
        process = subprocess.Popen(['/bin/bash', str(case.prefix / 'upgrade-dsh.sh'), 'next'], env=env,
                                   stdout=output, stderr=output)
        deadline = time.time() + 120
        while time.time() < deadline and not ready.exists() and process.poll() is None:
            time.sleep(0.05)
        assert ready.exists(), 'the manager never started'
        process.terminate()
        case.status = process.wait(timeout=120)
        output.seek(0)
        case.output = output.read().decode()
    assert case.status == 143, (case.status, case.output)
    assert 'interrupted before publication; sources unchanged' in case.output, case.output
    assert 'manager is not authenticated' not in case.output, case.output
    # The manager's own TERM handler must have run; the guard gives the group the
    # grace rather than killing it out from under the handler.
    assert marker.is_file(), case.output
    case.unchanged()
    assert not any(path.name.startswith(('dsh-upgrade.', 'pin-publish.')) for path in case.root.iterdir()), case.output
    case.clean()
    print('dsh upgrade: a child cancelled by the signal does not decide the status PASS')

    # 7c. The ownership adjudication: the signal arrives while the publication is about
    #     to adopt the process. Exactly one owner wins; the adoption loses, writes
    #     nothing and exits with the guard's status.
    case = Case(root, 'adoption-race', fast_gate=True)
    assert case.run_paused('pause-at=adopt') == 143, (case.status, case.output)
    assert 'interrupted before publication; sources unchanged' in case.output, case.output
    assert '==> pinned ' not in case.output, case.output
    case.unchanged()
    assert not (case.capture / 'copies.log').exists(), case.output
    assert not any(path.name.startswith(('dsh-upgrade.', 'pin-publish.')) for path in case.root.iterdir()), case.output
    case.clean()
    print('dsh upgrade: a pre-adoption signal leaves the publication no outcome PASS')

    # 7e. The signal is the transaction's, but a group whose leader exited leaving a
    #     descendant is still the guard's to end: it kills retained groups before it
    #     forwards. Without that, the descendant outlives the restored publication.
    # The reviewed-map route has no prepare-lock manager (whose composed helper gives
    # its own child a new process group, outside this lifecycle's groups); every manager
    # here is in a group the writer tracked.
    case = Case(root, 'signal-leaves-descendant', fast_gate=True)
    descendants = case.root / 'descendants'
    case.env['DSH_TEST_DESCENDANT'] = str(descendants)
    proposal = case.root / 'reviewed.json'
    proposal.write_text(json.dumps(dict(OVERRIDES, **{
        '@deepseek-ai/dsh>@deepseek-ai/cordis-plugin-timer': '1.1.5'})))
    assert case.run_paused('pause-at=publish:0', mode='changed-map', gate='manager-orphan',
                           args=('--cordis-overrides', str(proposal))) == 143, (case.status, case.output)
    pids = [int(line) for line in descendants.read_text().split()] if descendants.exists() else []
    assert pids, case.output
    for pid in pids:
        deadline = time.time() + 10
        while time.time() < deadline:
            try:
                os.kill(pid, 0)
            except ProcessLookupError:
                break
            time.sleep(0.05)
        else:
            raise AssertionError('a descendant of a reaped child survived the signal: ' + case.output)
    case.unchanged()
    # A mid-copy signal retains the recovery material, as the publication rows hold;
    # the subject here is the descendants, not the retention.
    retained, owner = case.retained()
    assert retained is not None and owner is not None, case.output
    case.clean()
    print('dsh upgrade: a forwarded signal still ends retained child groups PASS')

    # 7f. The nested manager: `recipe-contract dsh-prepare-lock` runs it in a group of
    #     its own, so the outer lifecycle must give the helper time to finish its own
    #     TERM-to-KILL escalation before killing the helper's group.
    case = Case(root, 'nested-manager-escalation', fast_gate=True)
    nested = case.root / 'nested-ready'
    case.log.write_text('')
    case.state.write_text(json.dumps({'commands': [], 'containers': [], 'volume': None, 'network': None}))
    env = dict(case.env, DSH_TEST_MODE='', AVM_FAKE_CASE='nested-ignore-hard',
               DSH_TEST_UPSTREAM='', AVM_PIN_FIXTURE_SEAMS='',
               DSH_TEST_NESTED_READY=str(nested))
    with tempfile.TemporaryFile() as output:
        process = subprocess.Popen(['/bin/bash', str(case.prefix / 'upgrade-dsh.sh'), 'next'], env=env,
                                   stdout=output, stderr=output)
        deadline = time.time() + 120
        while time.time() < deadline and not nested.exists() and process.poll() is None:
            time.sleep(0.05)
        assert nested.exists(), 'the nested manager never started: ' + output.read().decode()[-2000:]
        pid = int(nested.read_text())
        process.terminate()
        case.status = process.wait(timeout=120)
        output.seek(0)
        case.output = output.read().decode()
    assert case.status == 143, (case.status, case.output)
    assert 'interrupted before publication; sources unchanged' in case.output, case.output
    case.unchanged()
    deadline = time.time() + 10
    while time.time() < deadline:
        try:
            os.kill(pid, 0)
        except ProcessLookupError:
            break
        time.sleep(0.05)
    else:
        raise AssertionError('the nested manager survived the outer grace: ' + case.output)
    assert not any(path.name.startswith(('dsh-upgrade.', 'pin-publish.')) for path in case.root.iterdir()), case.output
    case.clean()
    print('dsh upgrade: the outer grace outlasts the nested helper escalation PASS')

    # 7d. A duplicated label is refused through the entry point, on the original
    #     Dockerfile, with every source unchanged.
    case = Case(root, 'duplicate-label', fast_gate=True)
    dockerfile = case.root / 'images/standard/Dockerfile'
    lines = dockerfile.read_text().splitlines()
    index = next(index for index, line in enumerate(lines) if 'org.agent-vm.version.dsh=' in line)
    lines.insert(index, lines[index])
    dockerfile.write_text('\n'.join(lines) + '\n')
    before = [target.read_bytes() for target in case.targets]
    assert case.run() == 1, case.output
    assert 'expected exactly one dsh label' in case.output, case.output
    assert [target.read_bytes() for target in case.targets] == before
    assert not (case.capture / 'copies.log').exists(), case.output
    case.clean()
    print('dsh upgrade: a duplicated Dockerfile label is refused PASS')


def main():
    global AVM_PIN
    AVM_PIN = fixture_writer()
    with tempfile.TemporaryDirectory(prefix='dsh-upgrade-test-') as directory:
        root = Path(directory).resolve()
        for name, args in [('default', []), ('exact', ['0.1.5-rc.1']), ('tag', ['next']), ('base', ['--pnpm','11.11.0'])]:
            # `default` proves the real focused gate runs before publication; the
            # other three are argv/selection vectors that do not spend 25 s each
            # re-running the same harness.
            case = Case(root, name, fast_gate=name != 'default')
            assert case.run(args) == 0, case.output
            selected = '0.1.5-rc.1' if name in ['exact','tag'] else '0.1.5-rc.2'
            assert json.loads(case.targets[0].read_text())['dependencies']['@deepseek-ai/dsh'] == selected
            assert '${AGENT_VERSION_DSH:-' + selected + '}' in case.targets[-1].read_text()
            assert 'org.agent-vm.version.pnpm=' not in case.targets[-1].read_text()
            assert case.targets[-1].read_bytes() == case.dockerfile_with_label(selected)
            assert (case.root / 'images/pnpm/pin.json').read_bytes() == (ROOT / 'images/pnpm/pin.json').read_bytes()
            events = case.events
            managers = [event['value'] for event in events if event['kind'] == 'pnpm']
            assert len(managers) == 4, managers  # two version checks, tentative, final ordinary prepare
            queries = [event['value'] for event in events if event['kind'] == 'npm']
            # The shared resolver is asked for this package by name, and the metadata
            # query names the exact selection: a mutant that asks for another package is
            # invisible to an "all view" check but not to these two.
            resolver = next(q for q in queries if 'dist-tags' in q)
            assert resolver == ['view', '@deepseek-ai/dsh', 'dist-tags', 'versions', '--json'], resolver
            metadata = next(q for q in queries if 'dist-tags' not in q)
            assert metadata == ['view', '@deepseek-ai/dsh@' + selected, 'version', 'dist',
                                'peerDependencies', '--json'], metadata
            if name == 'default':
                # The real focused harness consumed the staged inputs first: its own
                # success line is on the same unbuffered stream and must precede the
                # publication's report. With the publication in-process there is no
                # second avm-pin invocation to order against, so the stream is the
                # witness; the capture proves the publication then ran.
                assert 'standard-node-consumers: dsh PASS' in case.output, case.output
                assert case.output.index('standard-node-consumers: dsh PASS') < \
                    case.output.index('==> pinned @deepseek-ai/dsh@'), case.output
                assert (case.capture / 'copies.log').is_file(), case.output
            state = json.loads(case.state.read_text())
            if name == 'default':
                # The real focused harness is the only row that uploads anything; the
                # others substitute a trivial harness, so the claim is made where its
                # subject exists instead of over an empty list.
                uploads = state.get('uploads') or {}
                assert len(uploads) == 4, state
                sources = list(uploads.values())
                assert all('/final/' in source and '/tentative/' not in source for source in sources), sources
            case.clean()
            # The publication's destinations are the subject of the isolation claim:
            # the five are this project's files, and no other project's file is
            # published at all. With the publication in-process there is no publisher
            # argv, so the fixture records the request's own destinations.
            destinations = json.loads((case.capture / 'destinations.json').read_text())
            assert destinations == [str(target) for target in case.targets], (destinations, case.output)
            for source in ['images/tools/pi/package.json', 'images/tools/pi/bridge/package.json',
                           'images/tools/pi/antigravity/package.json']:
                assert str(case.root / source) not in destinations, destinations
            print('dsh upgrade: ' + name + ' PASS')
        docker_client_config_cases(root)
        # A source checkout carries no composed helper, so the native build has to
        # happen before the first guard — and the refusal stays ahead of that build,
        # so an unreviewed --pnpm never spends a compile or any other child.
        #
        # Witness: the refusal leg records no event at all, which covers go (the
        # build's compiler), the recipe-contract adapter (it is reached only through
        # go or the composed reuse), the manager, npm, docker, git and python3. Floor:
        # the positive leg, at the real focused gate, records at least one of each.
        #
        # Declared: on a checkout, avm-pin's own incremental build (the locator) runs
        # before argv parsing. The suite supplies avm-pin on PATH, so that build is not
        # counted here, and "never pay for a compile" now excludes avm-pin's
        # self-build (ADR 0017).
        case = Case(root, 'host-checkout')
        # The positive leg at the real focused gate: at least one of each child the
        # refusal must precede.
        assert case.run([]) == 0, case.output
        children = [event for event in case.events if event['kind'] != 'avm-pin']
        # The propose route runs the one git child this policy starts, and it stops
        # before the gate: the floor covers both halves of the same row.
        assert case.run(['--propose-cordis-overrides', str(case.root / 'proposal.json')],
                        'changed-map') == 0, case.output
        children += [event for event in case.events if event['kind'] != 'avm-pin']
        case.clean_checkout()
        case.record_adapter()
        # The reuse context stands in for a compile; removing it makes the adapter call
        # itself the observable. A refusal that moved below the adapter would log
        # `recipe-build` and then fail, so the row reddens on the reorder.
        case.env.pop('RECIPE_CONTRACT_CONTEXT', None)
        assert case.run(['--pnpm', '12.0.0']) == 1, case.output
        assert '--pnpm must equal the reviewed base pin' in case.output, case.output
        refused = [event for event in case.events if event['kind'] != 'avm-pin']
        assert refused == [], refused
        assert not any(path.name.startswith(('dsh-upgrade.', 'pin-publish.')) for path in case.root.iterdir()), case.output
        # The same checkout, allowed to run, reaches the native adapter and publishes.
        # The adapter's reuse stands in for the compile a host would run, so the gate is
        # the trivial one here: the real gate needs a Linux helper this copy cannot build.
        case.env['RECIPE_CONTRACT_CONTEXT'] = str(case.native_contract.parent)
        case.fast_gate()
        assert case.run([]) == 0, case.output
        assert 'no executable recipe-contract' not in case.output, case.output
        children += [event for event in case.events if event['kind'] != 'avm-pin']
        # The floor is the adapter invocation, not a compile: this fixture's `go`
        # refuses to build, so the compile phase is not observable here. The weaker
        # claim is stated rather than implied, and the fake's `go` events are checked to
        # be `version` calls only.
        for kind in ['go', 'pnpm', 'npm', 'docker', 'git', 'python3', 'recipe-build']:
            assert any(event['kind'] == kind for event in children), (kind, children)
        assert all(event['value'][:1] == ['version'] for event in children
                   if event['kind'] == 'go'), [event for event in children if event['kind'] == 'go']
        assert json.loads(case.targets[0].read_text())['dependencies']['@deepseek-ai/dsh'] == '0.1.5-rc.2'
        assert '${AGENT_VERSION_DSH:-0.1.5-rc.2}' in case.targets[-1].read_text(), case.output
        case.clean()
        print('dsh upgrade: a clean checkout builds the native contract before the guard PASS')
        rule_rows(root)
        for name, args, expected, mode in [
            ('pnpm12', ['--pnpm','12.0.0'], 1, ''), ('pnpm-tag', ['--pnpm','latest'], 1, ''),
            ('duplicate', ['--pnpm','11.11.0','--pnpm','11.11.0'], 2, ''),
            ('missing', ['--cordis-overrides'], 2, ''), ('unknown', ['--bad'], 2, ''),
            ('unpublished', ['9.9.9'], 1, ''), ('query-failure', [], 1, 'metadata-failure'),
            ('manager12', [], 1, 'manager12'), ('peer-conflict', [], 1, 'conflict'),
            ('ambiguous', [], 1, 'ambiguous'), ('integrity', [], 1, 'integrity'),
            ('sandbox', [], 1, 'sandbox'), ('effective-peer', [], 1, 'effective-peer'),
            ('map-change', [], 1, 'changed-map')]:
            case = Case(root, name)
            assert case.run(args, mode) == expected, (name, case.status, case.output)
            case.unchanged()
            if name in ['pnpm12','pnpm-tag','duplicate','missing','unknown']:
                assert not any(e['kind'] in ['npm','pnpm','docker'] for e in case.events)
            if name == 'ambiguous': assert 'ambiguous family selection' in case.output and 'pass --cordis-overrides after review' in case.output
            if name == 'unpublished': assert 'not a published version' in case.output
            if name == 'query-failure': assert 'could not query' in case.output and 'not a published' not in case.output
            case.clean()
            print('dsh upgrade: ' + name + ' PASS')
        # A no-op re-pin: a root range selects a newer timer beside the reviewed
        # 1.1.4, both satisfy every declaration, and the reviewed value is one of
        # the survivors, so the unchanged map keeps it and publishes normally.
        case = Case(root, 'repin', fast_gate=True)
        assert case.run([], 'repin') == 0, case.output
        assert 'ambiguous family selection' not in case.output
        timer = '@deepseek-ai/dsh>@deepseek-ai/cordis-plugin-timer'
        assert json.loads(case.targets[2].read_text())['overrides'][timer] == '1.1.4', case.output
        print('dsh upgrade: reviewed no-op re-pin PASS')
        # The ambiguity stop advertises `--cordis-overrides`; that route must really
        # decide the graph instead of re-entering the stop. Two timer selections
        # survive (1.1.5 and 1.1.6) and the reviewed map names 1.1.6: the upgrade
        # publishes that value. A reviewed value that is not a candidate fails and
        # names the candidates instead of picking one.
        for name, reviewed, expected in [('reviewed-ambiguity', '1.1.6', 0),
                                         ('reviewed-not-a-candidate', '1.1.7', 1)]:
            case = Case(root, name, fast_gate=True)
            proposal = case.root / 'reviewed.json'
            proposal.write_text(json.dumps(dict(OVERRIDES, **{timer: reviewed})))
            assert case.run(['--cordis-overrides', str(proposal)], 'ambiguous') == expected, (name, case.status, case.output)
            if expected:
                assert 'candidates: 1.1.5, 1.1.6' in case.output, case.output
                assert 'reviewed value 1.1.7 is not one of the candidates' in case.output, case.output
                assert not any(e['kind'] == 'docker' for e in case.events)
                case.unchanged()
            else:
                assert 'ambiguous family selection' not in case.output, case.output
                # The reviewed value reached the committed workspace map. The changed
                # map is re-serialized by the Go encoder (D17: v3 style, not the
                # retired npm formatter), so the value is read through the bounded
                # parser rather than by matching a line.
                published = json.loads(subprocess.check_output(
                    [str(case.native_contract / 'recipe-contract'), 'pnpm-yaml', str(case.targets[2])], text=True))
                assert published['overrides'][timer] == '1.1.6', published['overrides']
                assert '==> pinned @deepseek-ai/dsh@0.1.5-rc.2' in case.output, case.output
            case.clean()
        print('dsh upgrade: reviewed map decides an ambiguous family PASS')
        for name, gate in [('runtime-failure','web'), ('oracle-failure','layout')]:
            case = Case(root, name)
            assert case.run(gate=gate) != 0, case.output
            case.unchanged(); case.clean()
            # The publication never started: the fixture capture is created by the
            # transaction, and a refused gate precedes it.
            assert not (case.capture / 'copies.log').exists(), case.output
        case = Case(root, 'proposal', fast_gate=True)
        proposal = case.root / 'proposal.json'
        assert case.run(['--propose-cordis-overrides', str(proposal)], 'changed-map') == 0, case.output
        expected = dict(OVERRIDES, **{'@deepseek-ai/dsh>@deepseek-ai/cordis-plugin-timer': '1.1.5'})
        assert json.loads(proposal.read_text()) == expected
        case.unchanged()
        assert not any(e['kind'] == 'docker' for e in case.events)
        assert case.run(['--cordis-overrides', str(proposal)], 'changed-map') == 0, case.output
        for name, document in [('stale', OVERRIDES), ('extra', dict(expected, unexpected='1.0.0')),
                               ('missing-map', {}), ('duplicate-map', '{"x":"1.0.0","x":"1.0.0"}'), ('range', dict(expected, **{'@deepseek-ai/dsh>@deepseek-ai/cordis-plugin-timer': '^1.1.5'}))]:
            case = Case(root, name, fast_gate=True)
            proposal = case.root / 'reviewed.json'
            proposal.write_text(document if isinstance(document, str) else json.dumps(document))
            assert case.run(['--cordis-overrides', str(proposal)], 'changed-map') == 1, case.output
            case.unchanged()
        # A signal during the five-file publication restores every destination and
        # keeps the complete backup set: no half-published sources, no deleted
        # recovery. The signal lands after copies 0 and 1 and mid-copy 2.
        case = Case(root, 'publish-signal', fast_gate=True)
        assert case.run_paused('pause-at=publish:2') == 143, (case.status, case.output)
        case.unchanged()
        assert 'publication interrupted; sources restored' in case.output, case.output
        assert '==> pinned ' not in case.output
        retained, owner = case.retained()
        assert retained is not None and retained.is_absolute() and retained.is_dir(), case.output
        assert owner is not None and owner.is_dir(), case.output
        for index, original in enumerate(case.before):
            assert (retained / f'backup/{index}').read_bytes() == original
        assert (retained / 'backup/.complete').is_file()
        assert (owner / 'final/pnpm-workspace.yaml').is_file()
        case.clean()
        print('dsh upgrade: mid-publication signal restores sources and keeps backups PASS')
        # A signal while the backups are being taken lands before `.complete`, when no
        # destination has been written: the seam pauses after the first numbered backup
        # and the delivered TERM releases it. There is nothing to restore and a partial
        # backup set is not recovery material, so R1 applies — 128+N, the sources
        # unchanged, and both directories removed rather than retained.
        case = Case(root, 'backup-signal', fast_gate=True)
        assert case.run_paused('pause-at=backup:0') == 143, (case.status, case.output)
        assert 'interrupted before publication; sources unchanged' in case.output, case.output
        case.unchanged()
        assert '==> pinned ' not in case.output
        # R1 (ruled on #213): a backup-phase signal exits 128+N with the sources
        # unchanged and retains nothing. The shell engine reported 3 here and kept the
        # partial backup set; that branch was its bug, not its contract.
        assert case.retained() == (None, None), case.output
        assert not any(path.name.startswith('dsh-upgrade.') for path in case.root.iterdir()), case.output
        assert not any(path.name.startswith('pin-publish.') for path in case.root.iterdir()), case.output
        case.clean()
        print('dsh upgrade: signal during the backup phase leaves sources unchanged PASS')
        # A signal in the status-3 window - every copy attempted, recovery decision
        # pending - must keep the complete backups at status 3, not delete them.
        case = Case(root, 'publish-window-3', fast_gate=True)
        assert case.run_paused('pause-at=returned,fail-write=2,fail-restore=1') == 3, (case.status, case.output)
        assert 'interrupted and restore incomplete' in case.output, case.output
        assert '==> pinned ' not in case.output
        retained, owner = case.retained()
        assert retained is not None and retained.is_dir(), case.output
        assert owner is not None and (owner / 'final/pnpm-workspace.yaml').is_file(), case.output
        for index, original in enumerate(case.before):
            assert (retained / f'backup/{index}').read_bytes() == original
        # The sources really were restored: only the destination whose restore was
        # injected to fail keeps the published bytes.
        assert case.targets[0].read_bytes() == case.before[0], 'restored source 0 kept published bytes'
        assert case.targets[2].read_bytes() == case.before[2], 'restored source 2 kept published bytes'
        assert case.targets[3].read_bytes() == case.before[3] and case.targets[4].read_bytes() == case.before[4]
        assert case.targets[1].read_bytes() != case.before[1], 'the injected restore failure was ignored'
        case.clean()
        print('dsh upgrade: signal in the status-3 recovery window retains backups PASS')
        # A signal in the status-0 window leaves the completed publication in
        # place but still refuses to claim it: status 3 plus the retained recovery.
        case = Case(root, 'publish-window-0', fast_gate=True)
        assert case.run_paused('pause-at=returned') == 3, (case.status, case.output)
        assert 'publication result undecided when the signal arrived' in case.output, case.output
        assert '==> pinned ' not in case.output
        retained, owner = case.retained()
        assert retained is not None and retained.is_dir(), case.output
        assert owner is not None and owner.is_dir(), case.output
        assert json.loads(case.targets[0].read_text())['dependencies']['@deepseek-ai/dsh'] == '0.1.5-rc.1'
        assert '${AGENT_VERSION_DSH:-0.1.5-rc.1}' in case.targets[-1].read_text()
        case.clean()
        print('dsh upgrade: signal in the status-0 recovery window reports status 3 PASS')
        # A signal after the decision but before the exit must not report the signal
        # status nor delete $work: the outcome is undecided for the caller, so the
        # script exits 3 with the recovery material retained.
        case = Case(root, 'decided-signal', fast_gate=True)
        assert case.run_paused('pause-at=decided') == 3, (case.status, case.output)
        assert 'publication result undecided when the signal arrived' in case.output, case.output
        assert '==> pinned ' not in case.output
        retained, owner = case.retained()
        assert retained is not None and retained.is_dir(), case.output
        assert owner is not None and (owner / 'final/pnpm-workspace.yaml').is_file(), case.output
        for index, original in enumerate(case.before):
            assert (retained / f'backup/{index}').read_bytes() == original, index
        assert json.loads(case.targets[0].read_text())['dependencies']['@deepseek-ai/dsh'] == '0.1.5-rc.1'
        case.clean()
        print('dsh upgrade: signal after the recovery decision exits 3 and keeps recovery PASS')
        # #138: a scratch removal that fails keeps the decided status and names the
        # leftover once. The fault is the observed cause rather than a shim: a
        # read-only directory holding a file, inside the invocation scratch, which the
        # publisher cannot empty. Nothing is retained as recovery material, because
        # the publication is decided and there is nothing to recover.
        case = Case(root, 'cleanup-failure', fast_gate=True)
        case.read_only_scratch()
        assert case.run() == 0, (case.status, case.output)
        failures = [line for line in case.output.splitlines()
                    if line.startswith('owner scratch cleanup failed (')]
        assert len(failures) == 1, case.output
        leftover = Path(failures[0].split('; ', 1)[1].rsplit(' left behind', 1)[0])
        assert leftover.is_absolute() and leftover.parent == case.root.resolve(), failures[0]
        assert leftover.name.startswith('dsh-upgrade.'), failures[0]
        assert leftover.is_dir(), failures[0]
        assert '==> pinned @deepseek-ai/dsh@0.1.5-rc.2' in case.output, case.output
        assert 'recovery material retained' not in case.output, case.output
        assert json.loads(case.targets[0].read_text())['dependencies']['@deepseek-ai/dsh'] == '0.1.5-rc.2', case.output
        assert case.targets[-1].read_bytes() == case.dockerfile_with_label('0.1.5-rc.2'), case.output
        # Restore the permissions the row removed, then remove what it left behind:
        # the scratch is real, so the suite stays re-runnable.
        for locked in leftover.rglob('locked'):
            locked.chmod(0o700)
        shutil.rmtree(leftover)
        assert not leftover.exists()
        case.clean()
        print('dsh upgrade: a failed scratch cleanup keeps the decided success PASS')
        case = Case(root, 'final-drift', fast_gate=True)
        proposal = case.root / 'reviewed.json'
        proposal.write_text(json.dumps(expected))
        assert case.run(['--cordis-overrides', str(proposal)], 'final-drift') == 1, case.output
        assert 'requirement drift' in case.output
        case.unchanged()
        # A published graph that resolves a family the unchanged reviewed map pins
        # to another version is refused as well: the overrides must be honoured, not
        # merely recorded.
        case = Case(root, 'family-drift', fast_gate=True)
        proposal = case.root / 'reviewed.json'
        proposal.write_text(json.dumps(OVERRIDES))
        assert case.run(['--cordis-overrides', str(proposal)], 'family-drift') == 1, case.output
        assert 'override 1.1.4, got @deepseek-ai/cordis-plugin-timer@1.1.5' in case.output, case.output
        case.unchanged()
        # A refresh re-resolves from the manifest and the reviewed workspace, so an
        # upstream fix replaces a deprecated record instead of restating it.
        case = Case(root, 'refresh-drops-changed-metadata', fast_gate=True)
        assert case.run([], upstream='deprecated-dropped') == 0, case.output
        published = json.loads(case.targets[1].read_text())
        assert 'leaf@1.0.1' in published['packages'], case.output
        assert 'leaf@1.0.0' not in published['packages'], case.output
        assert not any(record.get('deprecated') for record in published['packages'].values()), case.output
        case.clean()
        # Retaining the record is refused: rule 4 does not absorb new metadata.
        case = Case(root, 'refresh-retains-changed-metadata', fast_gate=True)
        assert case.run([], upstream='deprecated-retained') == 1, case.output
        assert 'retained archive changed: leaf@1.0.0' in case.output, case.output
        case.unchanged(); case.clean()
        # The reviewed-map path runs the same comparison: before #134 it published
        # this graph with no freeze at all.
        case = Case(root, 'reviewed-map-retains-changed-metadata', fast_gate=True)
        proposal = case.root / 'reviewed.json'
        proposal.write_text(json.dumps(expected))
        assert case.run(['--cordis-overrides', str(proposal)], 'changed-map',
                        upstream='deprecated-retained') == 1, case.output
        assert 'retained archive changed: leaf@1.0.0' in case.output, case.output
        assert not any(e['kind'] == 'docker' for e in case.events)
        case.unchanged(); case.clean()
        # A changed selection with a changed map completes with no resolver seed:
        # the unchanged-map half is the `exact` case above, through prepare-lock.sh.
        case = Case(root, 'changed-selection-reviewed-map', fast_gate=True)
        proposal = case.root / 'reviewed.json'
        proposal.write_text(json.dumps(expected))
        assert case.run(['0.1.5-rc.1', '--cordis-overrides', str(proposal)], 'changed-map',
                        upstream='deprecated-dropped') == 0, case.output
        assert json.loads(case.targets[0].read_text())['dependencies']['@deepseek-ai/dsh'] == '0.1.5-rc.1', case.output
        workspace = json.loads(subprocess.check_output(
            [str(case.native_contract / 'recipe-contract'), 'pnpm-yaml', str(case.targets[2])], text=True))
        assert workspace['overrides'][timer] == '1.1.5', workspace['overrides']
        published = json.loads(case.targets[1].read_text())
        assert 'leaf@1.0.1' in published['packages'] and 'leaf@1.0.0' not in published['packages'], case.output
        assert '${AGENT_VERSION_DSH:-0.1.5-rc.1}' in case.targets[-1].read_text(), case.output
        case.clean()
        # An unreachable addition fails on the refresh path too. The assertion
        # names the rule ('orphan archive'), not the fixture key it mentions.
        case = Case(root, 'refresh-orphan', fast_gate=True)
        assert case.run([], 'orphan') == 1, case.output
        assert 'orphan archive' in case.output, case.output
        case.unchanged(); case.clean()
        print('dsh upgrade: unseeded refresh drops, retains and re-selects PASS')
        # Each forward failure includes the partially written destination. Every
        # restore position is then independently made to fail; later restores continue.
        # The cells are counted: five forward positions and one restore position for each
        # destination up to and including it is twenty, and a matrix that quietly stopped
        # iterating would otherwise pass on the cells it still ran.
        cells = 0
        for index in range(5):
            for rollback in [''] + list(range(index + 1)):
                case = Case(root, f'publish-{index}-restore-{rollback}', fast_gate=True)
                expected_status = 1 if rollback == '' else 3
                seams = f'fail-write={index}' + ('' if rollback == '' else f',fail-restore={rollback}')
                assert case.run(['next'], seams=seams) == expected_status, case.output
                cells += 1
                # The publisher's own record: the forward walk stopped at `index`, and
                # every touched destination was restored in reverse — the walk does not
                # stop at a refused restore.
                assert case.copies('publish') == list(range(index + 1)), case.output
                assert case.copies('restore') == list(range(index, -1, -1)), case.output
                if expected_status == 1:
                    case.unchanged()
                    assert case.retained() == (None, None), case.output
                else:
                    assert '==> pinned ' not in case.output
                    retained, owner = case.retained()
                    assert retained is not None and retained.is_absolute() and retained.is_dir(), case.output
                    assert owner is not None and (owner / 'final/pnpm-workspace.yaml').is_file(), case.output
                    for i, original in enumerate(case.before):
                        assert (retained / f'backup/{i}').read_bytes() == original, i
                    # Every destination the forward walk touched before the failure is
                    # back to the committed bytes, except the one whose restore was
                    # refused; every destination it never reached is untouched.
                    for i in range(index):
                        if i == rollback:
                            continue
                        assert case.targets[i].read_bytes() == case.before[i], i
                    for i in range(index, 5):
                        assert case.targets[i].read_bytes() == case.before[i] or i in (index, rollback), i
                    # The refused restore is named by the owner, which is the only
                    # evidence left when the staged bytes equal the committed ones (a
                    # fixture re-pin does not change every file).
                    assert f'restore incomplete ({case.targets[int(rollback)]}: ' in case.output, case.output
                case.clean()
            print(f'dsh upgrade: publication index {index}, inclusive rollback matrix PASS')
        assert cells == MATRIX_CELLS, f'the matrix ran {cells} cells, want {MATRIX_CELLS}'
    print('dsh upgrade-script black-box tests passed (fake managers/Docker, not runtime acceptance)')


if __name__ == '__main__':
    main()

#!/usr/bin/env python3
"""Hermetic metadata/manager/Docker/publication fakes for dsh maintenance."""
import importlib.util
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import time


def log(kind, value):
    with open(os.environ['DSH_TEST_LOG'], 'a') as handle:
        handle.write(json.dumps({'kind': kind, 'value': value}) + '\n')


def family_key(key):
    """(family, version) of an archive or snapshot key, ignoring its peer context."""
    return key.split('(', 1)[0].rsplit('@', 1)


def honour_overrides(graph, overrides):
    """The manager applies the staged overrides: one instance per pinned family.

    A `parent>child` override fixes the parent's own edge, and because the reviewed
    value is the family's unique selection every other consumer of it resolves to
    the same instance. A graph that still carries a second instance of a pinned
    family has not honoured the map, and stage validation refuses it.
    """
    for selector, pinned in overrides.items():
        family = selector.rsplit('>', 1)[-1]
        instances = [key for key in graph['packages'] if family_key(key)[0] == family]
        if not instances:
            continue
        if not any(family_key(key)[1] == pinned for key in instances):
            for field in ['packages', 'snapshots']:
                key = next(k for k in graph[field] if family_key(k)[0] == family)
                graph[field][family + '@' + pinned] = graph[field].pop(key)
        for field in ['packages', 'snapshots']:
            for key in list(graph[field]):
                name, version = family_key(key)
                if name == family and version != pinned:
                    del graph[field][key]
        for snapshot in graph['snapshots'].values():
            for section in ['dependencies', 'optionalDependencies']:
                edges = snapshot.get(section) or {}
                if family in edges and not edges[family].startswith(pinned + '('):
                    edges[family] = pinned


def nested_manager():
    """True when this manager was started by the composed helper, not by the writer.

    `recipe-contract dsh-prepare-lock` runs its manager in a group of its own, so a
    signal has to reach it through that helper's escalation rather than the writer's
    direct-child group.
    """
    try:
        comm = subprocess.check_output(
            ['ps', '-p', str(os.getppid()), '-o', 'comm='], text=True).strip()
    except Exception:
        return False
    return 'recipe-contract' in comm


def manager(args):
    log('pnpm', {'args': args, 'cwd': os.getcwd(), 'env': {key: value for key, value in os.environ.items() if key.startswith(('PNPM_CONFIG_', 'XDG_')) or key in ('HOME', 'TMPDIR')}})
    mode = os.environ.get('DSH_TEST_MODE')
    if mode == 'pause-manager':
        # A pre-publication signal is delivered while this child runs (#263): the row
        # waits for this marker, then TERMs the upgrade. The marker is written before
        # the sleep so the suite never races the manager's start.
        Path(os.environ['DSH_TEST_READY']).write_text(json.dumps({'pid': os.getpid()}))
        time.sleep(120)
        return 0
    if os.environ.get('AVM_FAKE_CASE') == 'manager-orphan' and '--version' in args:
        # A manager that exits normally leaving a descendant in its group. The writer
        # keeps the group (its leader is reaped but the group is not empty), so a
        # transaction-owned signal must still end it.
        descendant = subprocess.Popen(['sleep', '300'], stdin=subprocess.DEVNULL,
                                      stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        with open(os.environ['DSH_TEST_DESCENDANT'], 'a') as handle:
            handle.write(str(descendant.pid) + '\n')
        print('11.11.0')
        return 0
    if os.environ.get('AVM_FAKE_CASE') == 'nested-ignore-hard' and '--version' in args and nested_manager():
        # The nested manager ignores TERM and blocks: the composed helper must finish
        # its own TERM-to-KILL escalation before the outer lifecycle gives up.
        signal.signal(signal.SIGTERM, signal.SIG_IGN)
        Path(os.environ['DSH_TEST_NESTED_READY']).write_text(str(os.getpid()))
        time.sleep(120)
        return 0
    if mode == 'manager-term-error':
        # A manager that fails immediately when its group is signalled: the writer's
        # child returns an auth error while the owner is deciding, and that error must
        # not become the run's status.
        def fail(*_):
            # The marker is the row's witness that this handler ran before the group
            # was killed; the delay is the handler's own work, not the suite's timer.
            time.sleep(0.1)
            with open(os.environ['DSH_TEST_TERM_MARKER'], 'w') as handle:
                handle.write(str(os.getpid()) + '\n')
            print('auth failure', file=sys.stderr)
            os._exit(1)
        signal.signal(signal.SIGTERM, fail)
        Path(os.environ['DSH_TEST_READY']).write_text(json.dumps({'pid': os.getpid()}))
        time.sleep(120)
        return 0
    if '--version' in args:
        print('12.0.0' if os.environ.get('DSH_TEST_MODE') == 'manager12' else '11.11.0')
        return 0
    assert args[:3] == ['install', '--lockfile-only', '--no-frozen-lockfile'], args
    required = ['--config.minimum-release-age=1440', '--config.minimum-release-age-strict=true',
                '--config.minimum-release-age-ignore-missing-time=false', '--config.trust-policy=no-downgrade',
                '--ignore-scripts', '--ignore-pnpmfile', '--pm-on-fail=error', '--config.update-notifier=false',
                '--registry=https://registry.npmjs.org/', '--package-import-method=copy', '--store-dir']
    assert all(flag in args for flag in required), args
    assert os.environ['PNPM_CONFIG_MINIMUM_RELEASE_AGE'] == '1440'
    assert os.environ['PNPM_CONFIG_TRUST_POLICY'] == 'no-downgrade'
    graph = json.loads(Path(os.environ['DSH_TEST_GRAPH']).read_text())
    version = json.loads(Path('package.json').read_text())['dependencies']['@deepseek-ai/dsh']
    old = graph['importers']['.']['dependencies']['@deepseek-ai/dsh']['specifier']
    graph['importers']['.']['dependencies']['@deepseek-ai/dsh'] = {'specifier': version, 'version': version}
    for field in ['packages', 'snapshots']:
        graph[field]['@deepseek-ai/dsh@' + version] = graph[field].pop('@deepseek-ai/dsh@' + old)
    workspace = json.loads(subprocess.check_output(
        [os.environ['AGENT_VM_CONTRACT_DIR'] + '/recipe-contract', 'pnpm-yaml', 'pnpm-workspace.yaml'], text=True))
    # No resolution is seeded with the committed lock: the manifest and the
    # reviewed workspace are its only inputs (ADR 0003 § Amended by #134).
    assert not Path('pnpm-lock.yaml').exists(), 'resolution seeded with the committed lock'
    tentative = 'overrides' not in workspace
    if tentative:
        graph.pop('overrides', None)
    else:
        graph['overrides'] = workspace['overrides']
    if not tentative:
        honour_overrides(graph, workspace.get('overrides') or {})
    mode = os.environ.get('DSH_TEST_MODE')
    family = '@deepseek-ai/cordis-plugin-timer'
    if mode in ['changed-map', 'final-drift', 'node-modules'] and tentative:
        # The tentative resolution selects the newer timer; the reviewed map decides
        # it, and the staged resolution below is the one that honours that map.
        for field in ['packages', 'snapshots']:
            graph[field][family + '@1.1.5'] = graph[field].pop(family + '@1.1.4')
        graph['snapshots']['@deepseek-ai/dsh@' + version]['dependencies'][family] = '1.1.5'
        graph['snapshots']['declarations@1.0.0']['dependencies'][family] = '1.1.5'
    if mode == 'final-drift' and not tentative:
        # The published graph's declared requirement drifts from the independent
        # requirements even though it still resolves to the reviewed instance.
        graph['packages']['declarations@1.0.0']['peerDependencies'][family] = '^1.1.5'
    if mode == 'family-drift' and not tentative:
        # The published graph resolves a family the unchanged reviewed map pins to
        # another version: the pin is not honoured, so the graph is not publishable.
        for field in ['packages', 'snapshots']:
            graph[field][family + '@1.1.5'] = graph[field].pop(family + '@1.1.4')
        graph['snapshots']['@deepseek-ai/dsh@' + version]['dependencies'][family] = '1.1.5'
        graph['snapshots']['declarations@1.0.0']['dependencies'][family] = '1.1.5'
    if mode == 'conflict':
        graph['packages']['declarations@1.0.0']['peerDependencies']['@deepseek-ai/cordis'] = '4.0.3'
    if mode == 'repin' and tentative:
        # The tentative resolution selects a newer timer beside the 1.1.4 the
        # reviewed map pins. Both satisfy every declaration, so only the reviewed
        # value can decide: this is the legitimate no-op re-pin of an unchanged
        # map. The staged resolution below re-runs with that map, which is what
        # collapses the family back to the single pinned instance.
        graph['packages'][family + '@1.1.5'] = graph['packages'][family + '@1.1.4']
        graph['snapshots'][family + '@1.1.5'] = {}
        graph['snapshots']['@deepseek-ai/dsh@' + version]['dependencies'][family] = '1.1.5'
    if mode == 'ambiguous' and tentative:
        # Two selections that satisfy every declaration while the reviewed 1.1.4 is
        # not one of them: no graph fact and no reviewed value can decide, so
        # derivation must stop instead of choosing a version. The staged resolution
        # then honours whichever map the review selected (honour_overrides above).
        for field in ['packages', 'snapshots']:
            graph[field][family + '@1.1.5'] = graph[field].pop(family + '@1.1.4')
        graph['packages'][family + '@1.1.6'] = graph['packages'][family + '@1.1.5']
        graph['snapshots'][family + '@1.1.6'] = {}
        for snapshot in graph['snapshots'].values():
            if snapshot.get('dependencies', {}).get(family) == '1.1.4':
                snapshot['dependencies'][family] = '1.1.5'
        graph['snapshots']['@deepseek-ai/dsh@' + version]['dependencies'][family] = '1.1.6'
    # What the registry did since review; applies to every resolution, because
    # both resolve from the manifest and neither is seeded with the old lock.
    upstream = os.environ.get('DSH_TEST_UPSTREAM', '')
    if upstream == 'deprecated-retained':
        graph['packages']['leaf@1.0.0']['deprecated'] = 'fixture upstream notice'
    if upstream == 'deprecated-dropped':
        for field in ['packages', 'snapshots']:
            graph[field]['leaf@1.0.1'] = graph[field].pop('leaf@1.0.0')
        graph['snapshots']['@deepseek-ai/dsh@' + version]['dependencies']['leaf'] = '1.0.1'
    if not tentative:
        if mode == 'integrity': del graph['packages']['leaf@1.0.0']['resolution']['integrity']
        if mode == 'sandbox':
            del graph['packages']['@deepseek-ai/dsh-sandbox-local@1.0.0']
            del graph['snapshots']['@deepseek-ai/dsh-sandbox-local@1.0.0']
            del graph['snapshots']['@deepseek-ai/dsh@' + version]['dependencies']['@deepseek-ai/dsh-sandbox-local']
        if mode == 'effective-peer':
            graph['snapshots']['declarations@1.0.0']['dependencies']['@deepseek-ai/cordis'] = '4.0.3'
        if mode == 'orphan':
            graph['packages']['orphan@1.0.0'] = {'resolution': {'integrity': 'sha512-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=='}}
    Path('pnpm-lock.yaml').write_text(json.dumps(graph, indent=2) + '\n')
    if mode == 'node-modules':
        # A resolution that installs a tree must be refused before the gate sees it.
        Path('node_modules').mkdir()
    return 0


def main():
    name = Path(sys.argv[0]).name
    args = sys.argv[1:]
    if name == 'pnpm-fixture': return manager(args)
    if name == 'npm':
        log('npm', args)
        assert args[0] == 'view', 'dsh npm must be view-only'
        assert os.environ['npm_config_registry'] == 'https://registry.npmjs.org/'
        assert json.loads(Path('package.json').read_text()) == {'private': True}
        assert Path(os.environ['npm_config_userconfig']).read_bytes() == b''
        assert Path(os.environ['npm_config_globalconfig']).read_bytes() == b''
        if os.environ.get('DSH_TEST_MODE') == 'metadata-failure':
            print('fixture registry unavailable', file=sys.stderr)
            return 1
        if args[2:5] == ['dist-tags', 'versions', '--json']:
            print(json.dumps({'dist-tags': {'latest': '0.1.5-rc.2', 'next': '0.1.5-rc.1'}, 'versions': ['0.1.5-rc.1', '0.1.5-rc.2']}))
        else:
            assert args[2:] == ['version', 'dist', 'peerDependencies', '--json'], args
            print(json.dumps({'version': args[1].rsplit('@', 1)[1], 'dist': {'integrity': 'sha512-fixture'}, 'peerDependencies': {}}))
        return 0
    if name == 'cp':
        # Staging copies only: the publication is Go (#262), so no copy of a
        # destination or a backup passes through this shim. The circuit breaker that
        # used to live here (DSH_TEST_PUBLISH/ROLLBACK/SLEEP_*) is a fixture seam in
        # the writer, delivered instead of simulated.
        log('cp', args[-2:])
        return subprocess.call(['/bin/cp', *args])
    if name == 'rm':
        # The scratch removal is the writer's now (os.RemoveAll, not PATH rm); #138's
        # read-only entry is injected into the invocation scratch by the case itself.
        return subprocess.call(['/bin/rm', *args])
    if name == 'go':
        # The consumer harness records the mounted helper's compiler; the fixture
        # context is not a real Go binary, so `go version BINARY` is fixture data.
        log('go', args)
        if args[:1] != ['version'] or len(args) != 2:
            raise ValueError('the fixture harness must not build: ' + repr(args))
        print(args[-1] + ': go1.27.3')
        return 0
    if name == 'git':
        log('git', args)
        if 'ls-files' in args:
            # The suite's only tracked path is the dsh project prefix. A relative
            # spelling resolved from another directory is outside it, which is exactly
            # the difference the rule under test has to see.
            root = args[args.index('-C') + 1] if '-C' in args else os.getcwd()
            tracked = os.path.join(root, 'images', 'tools', 'dsh')
            # git resolves a relative pathspec against -C, not against the caller's
            # working directory. That difference is the rule under test.
            path = args[-1]
            if not os.path.isabs(path):
                path = os.path.join(root, path)
            path = os.path.abspath(path)
            return 0 if path == tracked or path.startswith(tracked + os.sep) else 1
        if 'status' in args: return 0
        if 'rev-parse' in args:
            print('f' * 40)
            return 0
        return 1
    spec = importlib.util.spec_from_file_location('consumer_fake', Path(os.environ['DSH_TEST_REPO']) / 'script/test/standard-node-consumers-self-test.py')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    if name == 'docker':
        # The client configuration directory is #139's subject: the gate must see the
        # caller's, not one derived from the redirected HOME.
        log('docker', {'args': args, 'config': os.environ.get('DOCKER_CONFIG')})
        return module.fake_docker(args)
    if name == 'python3':
        # Every python3 child is an event: the ordering row counts them, so a refusal
        # that moved below the guard would be visible even when the child is only a
        # contract query.
        log('python3', args)
        return module.fake_python(args)
    raise ValueError('unexpected fake tool ' + name)


if __name__ == '__main__':
    sys.exit(main())

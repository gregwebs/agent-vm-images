#!/usr/bin/env python3
"""Scripted Docker/watchdog plumbing tests; never substitutes for native probes.

Two scopes live here on purpose. The dsh and primitives blocks, and the Pi
*comparator* vectors, the Pi argument grammar, the committed-input read and a
bounded five-case subset of the Pi fake-Docker plumbing, run on every invocation.
The other seventeen Pi fake-Docker cases are gated behind
`AGENT_VM_PI_PLUMBING_SELF_TEST=1`: every case re-runs the whole Pi leg through the
fake (tens of seconds each). Both lists are declared in `pi_tests` with what each
case adds, and the ones the fake does not model -- it returns a chosen exit status
for a Pi action instead of the document that would cause it -- are marked
`scripted` there. Real Pi coverage is the focused container legs, which run the
real manager and payload.
"""
import contextlib
import errno
import functools
import importlib.util
import io
import json
import os
from pathlib import Path
import signal
import shutil
import subprocess
import sys
import tempfile
import time
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[2]
ENTRY = ROOT / 'script/test/standard-node-consumers.sh'
BODY = '/source/script/test/fixtures/standard-node-consumers.sh'
DSH_BODY = '/source/script/test/fixtures/standard-node-dsh.py'
PI_BODY = '/source/script/test/fixtures/standard-node-pi.py'
PI_ROOT = '@earendil-works/pi-coding-agent'
PI_ROOT_SRI = 'sha512-ROOTARCHIVE'
# The dsh cases without `--version` model the committed manifest, so the layout
# oracle's expectation is that manifest's own selection. A literal here would
# assert a stale adoption instead of the harness's selection derivation.
DSH_SELECTION = json.loads((ROOT / 'images/tools/dsh/package.json').read_text())['dependencies']['@deepseek-ai/dsh']
# Likewise for the Pi cases without `--version`: they model the committed
# selection, so the expected diagnostics move with a reviewed bump.
PI_SELECTION = json.loads((ROOT / 'images/tools/pi/package.json').read_text())[
    'dependencies']['@earendil-works/pi-coding-agent']
BRIDGE_SELECTION = json.loads((ROOT / 'images/tools/pi/bridge/package.json').read_text())[
    'dependencies']['pi-claude-bridge']
# The self-test's own family/dispatch tables: plumbing only. The real
# vectors are authored in standard-node-pi.py from the authenticated archives.
PI_SHAPES = {'1.7.0': {'members': ['pi-agent-core', 'pi-ai', 'pi-codemode', 'pi-mcp',
                                   'pi-schema', 'pi-telemetry', 'pi-tui'],
                       'direct': ['pi-agent-core', 'pi-ai', 'pi-codemode', 'pi-mcp', 'pi-tui'],
                       'providers': ['marked@18.0.11', '@anthropic-ai/sdk@0.129.0'],
                       'dispatch': ['auth', 'config', 'install', 'list', 'mcp', 'remove',
                                    'uninstall', 'update']},
             '1.5.0': {'members': ['pi-agent-core', 'pi-ai', 'pi-codemode', 'pi-mcp',
                                   'pi-schema', 'pi-telemetry', 'pi-tui'],
                       'direct': ['pi-agent-core', 'pi-ai', 'pi-codemode', 'pi-mcp', 'pi-tui'],
                       'providers': ['marked@18.0.11', '@anthropic-ai/sdk@0.129.0'],
                       'dispatch': ['auth', 'config', 'install', 'list', 'mcp', 'remove',
                                    'uninstall', 'update']},
             '1.4.0': {'members': ['pi-agent-core', 'pi-ai', 'pi-codemode', 'pi-mcp',
                                   'pi-telemetry', 'pi-tui'],
                       'direct': ['pi-agent-core', 'pi-ai', 'pi-codemode', 'pi-mcp', 'pi-tui'],
                       'providers': ['marked@18.0.11', '@anthropic-ai/sdk@0.129.0'],
                       'dispatch': ['auth', 'config', 'install', 'list', 'mcp', 'remove',
                                    'uninstall', 'update']},
             '0.87.0': {'members': ['chord', 'pi-agent-core', 'pi-ai', 'pi-telemetry', 'pi-tui'],
                        'direct': ['chord', 'pi-agent-core', 'pi-ai', 'pi-tui'],
                        'providers': ['marked@18.0.11', '@anthropic-ai/sdk@0.124.0',
                                      'esbuild@0.25.10', 'yaml@2.8.1'],
                        'dispatch': ['auth', 'config', 'install', 'list', 'remove',
                                     'uninstall', 'update']}}
PI_SEED = [
    {'case': 'absent-binary', 'wrote': False},
    {'case': 'fresh', 'pathToClaudeCodeExecutable': '/opt/agent/.local/bin/claude', 'wrote': True},
    {'case': 'idempotent', 'identical': True}, {'case': 'preserved', 'identical': True},
    {'case': 'invalid-json', 'identical': True}, {'case': 'scalar', 'identical': True},
    {'case': 'array', 'identical': True}, {'case': 'provider-shape', 'identical': True},
    {'case': 'mode', 'mode': '0o640',
     'pathToClaudeCodeExecutable': '/opt/agent/.local/bin/claude'},
    {'case': 'bridge-opt-out', 'wrote': False}, {'case': 'subcommand', 'wrote': False},
    {'case': 'absent-state', 'wrote': False}]
PI_MUTANTS = ['installed-byte-edit', 'installed-missing-file', 'installed-extra-file',
              'installed-shadow-node-modules', 'extraction-byte-edit',
              'extraction-missing-file', 'archive-owns-generated-path', 'bin-link-retarget',
              'bin-link-missing', 'bin-target-mode-0644', 'bin-target-bytes',
              'dependency-link-escape', 'dependency-link-noncanonical']
PI_MUTANT_CODES = {'installed-byte-edit': 'byte-mismatch',
                   'installed-missing-file': 'missing-path',
                   'installed-extra-file': 'unexpected-path',
                   'installed-shadow-node-modules': 'unexpected-path',
                   'extraction-byte-edit': 'byte-mismatch',
                   'extraction-missing-file': 'unexpected-path',
                   'archive-owns-generated-path': 'archive-owns-generated-path',
                   'bin-link-retarget': 'link-mismatch',
                   'bin-link-missing': 'missing-generated',
                   'bin-target-mode-0644': 'mode-mismatch',
                   'bin-target-bytes': 'byte-mismatch',
                   'dependency-link-escape': 'link-escape',
                   'dependency-link-noncanonical': 'dependency-link'}
# The `wrong-registration` mutant's count: a deliberate short count, NOT a
# measurement. It is never a table entry, so it must not be folded into the
# driver's BRIDGE_MODELS (a fake that invents an unmeasured count is the defect
# #340 is about). Named once because both the fake bridge and the case that
# demands the diagnostic quote it.
WRONG_REGISTRATION_MODELS = '13'


def pi_lock(version):
    shape = PI_SHAPES[version]
    packages = {f'{PI_ROOT}@{version}': {'resolution': {'integrity': PI_ROOT_SRI}}}
    snapshots = {}
    providers = {}
    for item in shape['providers']:
        providers[item] = {'resolution': {'integrity': 'sha512-' + item}}
    for member in shape['members']:
        identity = f'@earendil-works/{member}@{version}'
        packages[identity] = {'resolution': {'integrity': 'sha512-' + member}}
        edges = {}
        for provider in shape['providers']:
            name, _, provider_version = provider.rpartition('@')
            if (member == 'chord' and name == 'esbuild') or \
               (member == 'pi-agent-core' and name in ('@anthropic-ai/sdk', 'yaml')) or \
               (member == 'pi-ai' and name == '@anthropic-ai/sdk') or \
               (member == 'pi-tui' and name == 'marked'):
                edges[name] = provider_version
        snapshots[identity] = {'dependencies': edges} if edges else {}
    packages.update(providers)
    for item in shape['providers']:
        snapshots[item] = {}
    root_edges = {f'@earendil-works/{member}': version for member in shape['direct']}
    snapshots[f'{PI_ROOT}@{version}'] = {'dependencies': root_edges}
    return {'lockfileVersion': '9.0',
            'importers': {'.': {'dependencies': {PI_ROOT: {'specifier': version,
                                                          'version': version}}}},
            'packages': packages, 'snapshots': snapshots}


def pi_shrinkwrap(version):
    shape = PI_SHAPES[version]
    packages = {'': {'name': PI_ROOT, 'version': version,
                     'dependencies': {f'@earendil-works/{member}': '^' + version
                                      for member in shape['direct']}}}
    for member in shape['members']:
        record = {'name': f'@earendil-works/{member}', 'version': version}
        # The five historical sibling records carry no integrity.
        if version == '1.4.0':
            record['integrity'] = 'sha512-' + member
        edges = {}
        for provider in shape['providers']:
            name, _, provider_version = provider.rpartition('@')
            if (member == 'chord' and name == 'esbuild') or \
               (member == 'pi-agent-core' and name in ('@anthropic-ai/sdk', 'yaml')) or \
               (member == 'pi-ai' and name == '@anthropic-ai/sdk') or \
               (member == 'pi-tui' and name == 'marked'):
                edges[name] = '^' + provider_version
        if edges:
            record['dependencies'] = edges
        packages['node_modules/@earendil-works/' + member] = record
    for item in shape['providers']:
        name, _, provider_version = item.rpartition('@')
        packages['node_modules/' + name] = {'name': name, 'version': provider_version,
                                            'integrity': 'sha512-' + item}
    return {'name': PI_ROOT, 'version': version, 'lockfileVersion': 3, 'packages': packages}


def pi_archive_plan(version):
    shape = PI_SHAPES[version]
    entries = [{'name': f'@earendil-works/{member}', 'version': version,
                'integrity': 'sha512-' + member, 'tarball': 'https://registry.example/' + member,
                'kind': 'member'} for member in shape['members']]
    entries += [{'name': item.rpartition('@')[0], 'version': item.rpartition('@')[2],
                 'integrity': 'sha512-' + item, 'tarball': 'https://registry.example/' + item,
                 'kind': 'provider'} for item in shape['providers']]
    return entries
HASH = 'a' * 64


def pi_fixture():
    """The container-side Pi actions, imported so the fake answers with *its* model.

    The fake used to hand back `entry: .../src/index.ts` for a manifest that has no
    entry field, so the loader model could require a `main` the reviewed bridge does
    not have and this self-test still passed while the real leg refused the payload.
    """
    spec = importlib.util.spec_from_file_location(
        'pi_actions', ROOT / 'script/test/fixtures/standard-node-pi.py')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


@functools.cache
def pi_driver():
    """The driver module itself, so `BRIDGE_MODELS` has exactly one copy.

    The measured model count is authored once, in `standard-node-pi.py`, and this
    self-test used to carry a second table of it (plus a stale literal): the fake
    bridge now reports the driver's own number and the `wrong-registration` case
    reads the same number, so a reviewed bump moves both.

    Loaded on demand and once per process, not at module scope: this file
    re-executes per fake `docker` invocation (~1800 in a run) and importing the
    driver costs ~0.2 s, which no `registration`-free invocation needs.
    """
    spec = importlib.util.spec_from_file_location('pi_host',
                                                  ROOT / 'script/test/standard-node-pi.py')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def fake_docker(args):
    state_path = Path(os.environ['AVM_FAKE_STATE'])
    state = json.loads(state_path.read_text())
    state['commands'].append(args)
    case = os.environ.get('AVM_FAKE_CASE', 'positive')
    output = ''
    failure = False
    status = 19
    label = case
    signal_parent = False
    key = args[0]
    if key == 'context':
        output = 'native-linux-daemon\n'
    elif key == 'buildx':
        output = 'Driver: docker-container\n' if case == 'driver' else 'Driver: docker\n'
    elif key == 'info':
        output = json.dumps({'OSType': 'linux', 'Architecture': 'x86_64' if case == 'daemon-platform' else 'aarch64'})
    elif args[:2] == ['image', 'inspect']:
        output = json.dumps([{'Os': 'linux', 'Architecture': 'amd64' if case == 'image-platform' else 'arm64', 'Id': 'sha256:fake', 'Created': 'fixture', 'Config': {'Labels': {}}}])
    elif key == 'history':
        output = 'fixture history\n'
    elif args[:2] == ['volume', 'create']:
        state['volume'] = args[-1]
        output = args[-1]
    elif key == 'create':
        name = args[args.index('--name') + 1]
        state['containers'].append(name)
        state['token'] = name.removesuffix('-setup').removesuffix('-probe').removesuffix('-capacity')
        failure = case == 'create'
        output = name + '\n'
    elif key == 'start':
        if args[-1].endswith('-capacity'):
            # The Pi/bridge leg declares a larger install budget than the
            # primitive probe, so the fake capacity has to clear it too -- and it
            # must report exactly the mounts the created container asks for: the
            # primitive probe measures `/` and `/fixtures`, the Pi/bridge legs
            # measure `/` alone, and each harness requires its own row count.
            reserve = 100 if case == 'capacity' else 8000000
            created = next(command for command in reversed(state['commands'])
                           if command[0] == 'create' and command[-2:] != []
                           and command[command.index('--name') + 1] == args[-1])
            mounts = [argument for argument in created if argument.startswith('/')]
            rows = ''.join(f'{"overlay" if mount == "/" else "volume"} 4000000 1000 '
                           f'{reserve} 1% {mount}\n' for mount in mounts)
            output = 'Filesystem 1024-blocks Used Available Capacity Mounted on\n' + rows
            failure = case == 'capacity-start'
        elif '-a' in args:
            output = json.dumps({'device': 'wrong' if case == 'device-type' else 'character:1:3', 'verified': True})
            failure = case == 'device-setup'
        else:
            failure = case == 'start'
    elif key == 'wait':
        output = '1\n' if case == 'wait' else '0\n'
    elif key == 'inspect' and '--size' in args:
        output = json.dumps([{'SizeRw': 4096}])
    elif key == 'inspect':
        output = json.dumps({'remaining': {}} if case == 'attachments' else {})
    elif key == 'cp':
        # `docker cp` runs in both directions: a fetch names a container *source*
        # and a host destination, an upload the other way round. The fake has no
        # container, so a fetch materializes fixture content at the destination and
        # an upload remembers which host file the driver wrote.
        failure = case == 'copy'
        if ':' in args[1] and ':' not in args[2]:
            container_path = args[1].split(':', 1)[1]
            if not failure and container_path == '/opt/pi-harness/lock.json':
                Path(args[2]).write_text(json.dumps(pi_lock(state.get('pi_version', '1.4.0'))))
            elif not failure and container_path.endswith('/npm-shrinkwrap.json'):
                body = pi_shrinkwrap(state.get('pi_version', '1.4.0'))
                if case in ('shrinkwrap-sri', 'shrinkwrap-edge'):
                    first = 'node_modules/@earendil-works/pi-agent-core'
                if case == 'shrinkwrap-sri':
                    body['packages'][first]['integrity'] = 'sha512-NOTTHEAUTHENTICATEDONE'
                if case == 'shrinkwrap-edge':
                    body['packages'][first]['dependencies']['unreviewed-new-edge'] = '^1.0.0'
                Path(args[2]).write_text(json.dumps(body))
        elif not failure and ':' in args[2]:
            state.setdefault('uploads', {})[args[2].split(':', 1)[1]] = args[1]
    elif args[:2] == ['network', 'create']:
        state['network'] = args[-1]
        output = args[-1]
    elif args[:2] == ['network', 'disconnect']:
        failure = case == 'disconnect'
    elif key == 'exec':
        if 'df' in args:
            used = 999999 if case == 'home-budget' else 4
            output = f'Filesystem 1024-blocks Used Available Capacity Mounted on\ntmpfs 2000000 {used} 1000000 1% /root\ntmpfs 2000000 4 1000000 1% /runtime-homes\n'
        elif 'du' in args:
            assert '/root' not in args and '/runtime-homes' not in args, 'private HOMEs cannot be inventoried by restricted root'
            output = ('999999' if case == 'budget' else '24') + '\t/fixtures\n4\t/invocation\n'
        elif PI_BODY in args:
            command = args[args.index(PI_BODY) + 1:]
            action = command[0]
            version = state.get('pi_version', '1.4.0')
            shape = PI_SHAPES[version]
            if action == 'initialize':
                state['pi_version'] = command[3]
                state['bridge_version'] = command[4]
                state['pi_binding'] = command[1:]
                version = command[3]
                shape = PI_SHAPES[version]
                if case == 'missing-fixture':
                    output = ''
                else:
                    output = json.dumps({'initialize': command[1], 'base': HASH, 'pin': HASH,
                                         'launcher': HASH})
                failure = case == 'initialize'
            elif action == 'root-sri':
                output = json.dumps({'rootSri': {'version': version, 'integrity': PI_ROOT_SRI,
                                                 'tarball': 'https://registry.example/pi'}})
                failure = case == 'root-sri'
            elif action == 'selected-archive':
                shrinkwrap = version != '1.4.0'
                if case == 'no-shrinkwrap':
                    shrinkwrap = False
                output = json.dumps({'selectedArchive': {'version': version, 'integrity': PI_ROOT_SRI,
                                                         'shrinkwrap': shrinkwrap, 'manifest': True,
                                                         'root': '/opt/pi-harness/selected'}})
            elif action == 'install-pi':
                assert command[1] == version, (command[1], version)
                output = (f'install-pi.sh: installed pi {version} from the reviewed inputs\n'
                          f'{len(shape["members"])}/{len(shape["members"])} Pi sibling archives and '
                          'installed bytes verified\n')
                failure = case == 'install-pi'
            elif action == 'graph':
                output = json.dumps({'graph': {'lockfileVersion': '9.0',
                                               'packages': len(pi_lock(version)['packages']),
                                               'snapshots': len(pi_lock(version)['snapshots']),
                                               'path': '/opt/pi-harness/lock.json'}})
            elif action == 'archives':
                # The action names a *container* path; the fake has no container,
                # so it reads the host file the driver last `cp`-ed there.
                uploaded = state.get('uploads', {}).get(command[1])
                assert uploaded is not None, ('archives plan was never uploaded', command[1])
                entries = json.loads(Path(uploaded).read_text())['archives']
                output = '\n'.join(json.dumps({'archive': f'{entry["name"]}@{entry["version"]}',
                                                'kind': entry['kind'],
                                                'integrity': entry['integrity']})
                                    for entry in entries)
                failure = case == 'archives'
            elif action == 'bytes':
                count = len(shape['members'])
                if case == 'fake-success':
                    count -= 1
                output = f'{count}/{len(shape["members"])} Pi sibling archives and installed bytes verified\n'
                failure = case == 'bytes'
            elif action == 'install-bridge':
                output = ('install-pi-packages.sh: installed pi-claude-bridge '
                          f'{state.get("bridge_version", "0.8.0")} from the reviewed inputs\n')
                failure = case == 'install-bridge'
            elif action == 'runtime':
                runtime = {'shape': shape['members'], 'genai': '2.21.0', 'protobuf': '7.6.6',
                           'platform': 'linux/arm64', 'command': 'dist/bundle/cli.js'}
                if 'chord' in shape['members']:
                    runtime['transform'] = 'let x = 1;'
                    runtime['native'] = '0.25.10'
                    runtime['nativePackage'] = '@esbuild/linux-arm64'
                else:
                    runtime['dependencies'] = ['quickjs-wasi@3.6.2', 'cross-spawn@7.0.6']
                    runtime['esbuildOptionals'] = []
                    if case == 'modern-legacy':
                        runtime['transform'] = 'let x = 1;'
                output = json.dumps({'runtime': runtime})
                failure = case == 'runtime'
            elif action == 'verify':
                state['verify_calls'] = state.get('verify_calls', 0) + 1
                record = {'status': 0, 'pi': 'installed', 'bridge': 'installed'}
                broken = state.get('broken')
                if case == 'verify-fails':
                    record = {'status': 1, 'pi': 'installed', 'bridge': 'pending'}
                elif broken:
                    # The broken extension withholds its own record only: the Pi
                    # record stays independently installed.
                    record = {'status': 1, 'pi': 'installed', 'bridge': 'pending'}
                output = json.dumps({'verify': record})
            elif action == 'resolution':
                # The payload shapes, not the report the driver wants. The reviewed
                # bridge is TypeScript source: no `main`/`module`/`exports`, and its
                # entry named only by `pi.extensions`; the SDK is the opposite, and
                # Node's resolver reads its `exports`/`main`. The entry paths come
                # from the fixture's own model, so a model that starts requiring a
                # manifest `main` fails the mandatory positive case instead of being
                # papered over here. File *presence* is what the real leg proves; the
                # fake has no container, so it reports the modelled entry as regular.
                fixture = pi_fixture()
                bridge_directory = '/opt/agent-vm/pi-packages/node_modules/pi-claude-bridge'
                sdk_directory = ('/opt/agent-vm/pi-packages/node_modules/'
                                 '@anthropic-ai/claude-agent-sdk')
                bridge_manifest = {'name': 'pi-claude-bridge',
                                   'version': state.get('bridge_version', '0.8.0'),
                                   'pi': {'extensions': ['./src/index.ts']}}
                sdk_manifest = {'name': '@anthropic-ai/claude-agent-sdk', 'version': '0.3.281',
                                'main': 'sdk.mjs', 'exports': {'.': {'default': './sdk.mjs'}}}
                if case == 'bridge-entry-mismatch':
                    bridge_manifest['pi'] = {'extensions': ['./dist/index.js']}
                entries = {}
                for name_, directory, manifest in (('bridge', bridge_directory, bridge_manifest),
                                                   ('sdk', sdk_directory, sdk_manifest)):
                    entry, inside = fixture.loaded_entry(Path(directory),
                                                         fixture.entry_for(name_, manifest))
                    entries[name_] = {'entry': str(entry), 'entryInside': inside}
                competing = []
                if case == 'competing-resolution':
                    competing = [bridge_directory + '/node_modules/pi-claude-bridge']
                output = json.dumps({'resolution': {
                    'bridge': {'path': bridge_directory,
                               'expected': bridge_directory,
                               'resolvedFrom': '/opt/agent-vm/pi-packages',
                               'version': bridge_manifest['version'],
                               'entry': entries['bridge']['entry'],
                               'entryRegular': True,
                               'entryInside': entries['bridge']['entryInside'],
                               'competing': competing},
                    'sdk': {'path': sdk_directory, 'expected': sdk_directory,
                            'resolvedFrom': bridge_directory, 'version': '0.3.281',
                            'entry': entries['sdk']['entry'], 'entryRegular': True,
                            'entryInside': entries['sdk']['entryInside'], 'competing': []}}})
                failure = case == 'resolution'
            elif action == 'registration':
                # The catalog is measured per (Pi, bridge) pair and the driver's own
                # table is the only copy of it: the fake reports that number rather
                # than a second table that can go stale. Strict on purpose -- there
                # is no default, so a pair nobody measured raises instead of being
                # modelled by an invented count.
                models = str(pi_driver().BRIDGE_MODELS[(version,
                                                       state.get('bridge_version'))])
                if case == 'wrong-registration':
                    # The mutant, not a measurement: a deliberately short count.
                    models = WRONG_REGISTRATION_MODELS
                record = {'provider': 'bridge', 'status': 0, 'registered': [models],
                          'missing': 0, 'malformed': 0}
                if case == 'ambiguous-registration':
                    record = {'status': 0, 'registered': [models, models], 'missing': 0,
                              'malformed': 0}
                output = json.dumps({'registration': record})
            elif action == 'read':
                words = shape['dispatch']
                text_body = '\n'.join(words) + '\n'
                if case == 'wrong-dispatch' and command[1].endswith('agent-vm-subcommands'):
                    text_body = '\n'.join(words[:-1]) + '\n'
                output = json.dumps({'read': {'path': command[1], 'sha256': HASH,
                                              'mode': '0o644', 'text': text_body}})
            elif action == 'seed':
                records = [dict(item) for item in PI_SEED]
                if case == 'wrong-seed':
                    records[2]['identical'] = False
                output = '\n'.join(json.dumps({'seed': item}) for item in records)
                output += '\n' + json.dumps({'seedRecords': records})
            elif action == 'mutants':
                lines = []
                for name in PI_MUTANTS:
                    code = PI_MUTANT_CODES[name]
                    if case == 'wrong-mutant' and name == 'bin-link-retarget':
                        code = 'byte-mismatch'
                    lines.append(json.dumps({'mutant': {'mutant': name, 'status': 1, 'code': code,
                                                        'diagnostic': f'check-installed-bytes.mjs: {code}: fixture',
                                                        'expect': PI_MUTANT_CODES[name],
                                                        'repairedStatus': 0}}))
                lines.append(json.dumps({'mutants': PI_MUTANTS, 'count': len(PI_MUTANTS)}))
                output = '\n'.join(lines)
            elif action in ('break-bridge', 'repair-bridge'):
                slot = 'bridge'
                if action.startswith('break'):
                    state['broken'] = slot
                else:
                    state.pop('broken', None)
                output = json.dumps({action: 'ok'})
                failure = case == action
            elif action == 'probe':
                if case == 'missing-fixture':
                    output = ''
                else:
                    output = json.dumps({'piProbe': command[1], 'source': command[2],
                                         'pi': command[3], 'bridge': command[4],
                                         'pair': command[5] + ':' + command[6], 'caps': 'zero',
                                         'offline': True, 'wrapper': 'regular-file',
                                         'version': command[3]})
            elif action == 'clean':
                output = json.dumps({'clean': {'work': 'empty', 'records': 2}})
                failure = case == 'clean'
            else:
                raise AssertionError('unhandled pi action: ' + repr(action))
            failure = failure or case == action
        elif DSH_BODY in args:
            command = args[args.index(DSH_BODY) + 1:]
            action = command[0]
            if action == 'initialize':
                state['binding'] = command[1:]
            if action == 'cordis-negative':
                # Plumbing only: the real negative needs a native container.
                assert command[1] == '/invocation/cordis-negative', command
                output = json.dumps({'cordisNegative': 'exact-peer rejection',
                                     'diagnostic': 'peer @deepseek-ai/cordis wanted 4.0.2, got 4.0.5'})
                failure = case == 'cordis-negative'
            if action == 'probe':
                _, token, source, selection, uid, gid = command
                assert state['binding'] == [token, source, selection]
                report = {'dshProbe': token, 'source': source, 'selection': selection,
                          'pair': uid + ':' + gid, 'caps': 'zero', 'offline': True}
                if case == 'stale': report['dshProbe'] = 'stale'
                if case == 'wrong-selection': report['selection'] = '9.9.9'
                if case == 'wrong-source': report['source'] = 'stale'
                if case == 'duplicate': report['pair'] = '12345:23456'
                details = {'dshRuntime': token, 'source': source, 'selection': selection, 'pair': uid + ':' + gid,
                           'runtime': {'fixtureOnly': True}, 'web': {'http': {'status': 200}, 'cleanup': {'execTmpRemoved': True, 'survivors': 0}},
                           'independent': {'subprocess': {'stdout': 'independent-dsh\n', 'exitCode': 7, 'disposed': True}}}
                if case == 'stale-details': details['source'] = 'stale'
                if case == 'dirty-temp': details['web']['cleanup']['execTmpRemoved'] = False
                output = '' if case == 'missing' else json.dumps(details) + '\n' + json.dumps(report)
            failure = case == action or (case == 'web' and action == 'probe')
            if case == 'signal' and action == 'prepare': signal_parent = True
        elif BODY in args:
            command = args[args.index(BODY) + 1:]
            action = command[0]
            if action == 'ready':
                output = json.dumps({'ready': state['token'], 'arch': 'x86_64' if case == 'container-platform' else 'aarch64', 'launcher': HASH})
                failure = case == 'readiness'
                if case == 'signal':
                    signal_parent = True
            elif action == 'mutate':
                stage = command[1]
                output = json.dumps({'mutation': stage, 'verified': True})
                if case in ['acl-create', 'acl-readback'] and stage == 'acl-negative':
                    failure = True
                if case == 'acl-remove' and stage == 'acl-repaired':
                    failure = True
                if case == 'device-remove' and stage == 'device-repaired':
                    failure = True
            elif action == 'probe':
                _, token, stage, uid, gid, launcher = command
                output = json.dumps({'probe': 'old-token' if case == 'stale' else token, 'stage': stage,
                                     'pair': uid + ':' + gid, 'caps': 'zero', 'offline': True, 'launcher': launcher})
                if case == 'missing':
                    output = 'standard-node-consumers: primitives PASS\n'
                filler = {'late-output': 131072, 'cumulative-log': 49152}.get(case, 0)
                if filler:
                    output = 'filler ' + 'X' * filler + '\n' + output
                failure = case in ['exec', 'exec-and-cleanup']
    elif key == 'ps':
        name = args[-1].removeprefix('name=^/').removesuffix('$')
        output = name if name in state['containers'] else ''
    elif key == 'rm':
        name = args[-1]
        failure = (case == 'remove' and not name.endswith('-capacity')) or (
            case == 'exec-and-cleanup' and name.endswith('-probe'))
        if case == 'exec-and-cleanup' and name.endswith('-probe'):
            # A distinct cleanup status exposes implementations that replace the
            # primary child status with the cleanup status.
            status = 23
            label = 'cleanup'
        if not failure:
            assert name in state['containers'], 'attempted unrelated container cleanup'
            state['containers'].remove(name)
    elif args[:2] == ['volume', 'rm']:
        assert args[-1] == state['volume'], 'attempted unrelated volume cleanup'
        failure = case == 'volume-remove'
        if not failure:
            state['volume'] = None
    elif args[:2] == ['network', 'rm']:
        assert args[-1] == state['network'], 'attempted unrelated network cleanup'
        failure = case == 'network-remove'
        if not failure:
            state['network'] = None
    else:
        raise AssertionError('unhandled fake docker command: ' + repr(args))
    state_path.write_text(json.dumps(state))
    if signal_parent:
        os.kill(os.getppid(), signal.SIGTERM)
    if failure:
        print('scripted failure: ' + label, file=sys.stderr)
        return status
    print(output)
    return 0


def fake_go(args):
    """`go version BINARY` is the harness's compiler evidence, not a build."""
    if args[:1] == ['version'] and len(args) == 2:
        state_path = Path(os.environ['AVM_FAKE_STATE'])
        state = json.loads(state_path.read_text())
        state['commands'].append(['go', *args])
        state_path.write_text(json.dumps(state))
        print(args[-1] + ': go1.27.3')
        return 0
    raise AssertionError('the harness must not build; RECIPE_CONTRACT_CONTEXT is set: ' + repr(args))


def fake_python(args):
    if args and args[0].endswith('/standard-node-layout.py'):
        state_path = Path(os.environ['AVM_FAKE_STATE'])
        state = json.loads(state_path.read_text())
        state['commands'].append(['layout', *args[1:]])
        state_path.write_text(json.dumps(state))
        assert '--platform' in args and '--expect-version' in args
        return 1 if os.environ.get('AVM_FAKE_CASE') == 'layout' else 0
    if args and args[0].endswith('/host-watchdog.py'):
        assert args[1] == '1800', 'missing overall 1800s watchdog'
        if os.environ.get('AVM_FAKE_CASE') == 'watchdog-timeout':
            return 124
    os.execv(sys.executable, [sys.executable, *args])


class FullEvidence:
    """Evidence path whose writes fail like an exhausted filesystem."""

    def __init__(self):
        self.writes = 0

    def __truediv__(self, name):
        return self

    def write_bytes(self, body):
        self.writes += 1
        raise OSError(errno.ENOSPC, 'No space left on device')

    def rglob(self, pattern):
        return []


def dsh_action_tests(work):
    spec = importlib.util.spec_from_file_location('dsh_actions', ROOT / 'script/test/fixtures/standard-node-dsh.py')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    prefix = work / 'owning-actions/prefix'
    prefix.mkdir(parents=True)
    command = work / 'owning-actions/bin/dsh'
    command.parent.mkdir()
    inputs = ['package.json', 'pnpm-lock.yaml', 'pnpm-workspace.yaml', 'pnpm-inputs.sha256']
    for name in inputs: (prefix / name).write_text(name)
    calls = []
    with patch.object(module, 'PREFIX', prefix), patch.object(module, 'BIN', command), \
            patch.object(module, 'run', lambda argv, **options: calls.append((argv, options))):
        for action in [['prepare', '0.1.5-rc.1'], ['install'], ['verify']]:
            with patch.object(sys, 'argv', ['fixture', *action]): module.main()
    assert [Path(argv[1]).name for argv, _ in calls] == ['prepare-lock.sh', 'run-install.sh', 'verify-dsh.sh']
    assert calls[0] == (['sh', str(module.SOURCE / 'prepare-lock.sh'), str(prefix), '0.1.5-rc.1', ''], {'seconds': 625})
    assert calls[1] == (['sh', '/fixtures/contract/run-install.sh', 'dsh', '/fixtures/install-status/dsh',
                         'sh', str(module.SOURCE / 'install-dsh.sh')], {'seconds': 625})
    assert os.readlink(command) == str(prefix / 'node_modules/@deepseek-ai/dsh/lib/bin.js')
    assert [(prefix / name).read_text() for name in inputs] == inputs
    print('standard-node-consumers dsh self-test: owning actions/direct link PASS')


# Per-subprocess bound for the fake-Docker legs. Each case re-runs a whole consumer
# pipeline through the fake docker/python/go on PATH, so the unit of cost is the case,
# not the fixture. Measured (2026-10-29): the full suite took 804 s here and the same
# suite with the dsh subprocess cases skipped took 566 s, so the Pi leg's five
# mandatory cases cost ~500 s of it (~100 s each on this host, against 71 s total for
# the five on an unloaded one); a verification review saw the suite fail at 14 m 37 s
# on a *dsh* case's old 45 s bound before the Pi cases ran. 300 s is ~3x the slowest
# case measured anywhere and still bounds a hang. The bound is raised rather than
# retried: a case needing two attempts is a case whose budget was wrong, and a retry
# would hide the next real flake.
CASE_TIMEOUT_SECONDS = 300


def dsh_tests(work, environment):
    dsh_action_tests(work)
    cases = ['positive', 'driver', 'daemon-platform', 'image-platform', 'capacity',
             'create', 'copy', 'initialize', 'prepare', 'install', 'verify', 'clean',
             'disconnect', 'attachments', 'layout', 'web', 'stale', 'wrong-source',
             'wrong-selection', 'duplicate', 'missing', 'stale-details', 'dirty-temp', 'remove', 'volume-remove', 'signal']
    for case in cases:
        state_path = work / ('dsh-' + case + '.json')
        state_path.write_text(json.dumps({'commands': [], 'containers': [], 'volume': None, 'network': None}))
        env = dict(environment, AVM_FAKE_CASE=case, AVM_FAKE_STATE=str(state_path))
        with tempfile.TemporaryFile() as output:
            result = subprocess.run(['bash', str(ENTRY), 'base:fixture', '--consumer', 'dsh',
                                     '--platform', 'linux/arm64'], env=env, stdout=output,
                                    stderr=output, timeout=CASE_TIMEOUT_SECONDS)
            output.seek(0)
            text = output.read().decode()
        assert (result.returncode == 0) == (case == 'positive'), (case, result.returncode, text)
        state = json.loads(state_path.read_text())
        if case not in ['remove', 'volume-remove']:
            assert not state['containers'] and not state['volume'], (case, state)
        if case == 'positive':
            commands = state['commands']
            actions = [args[args.index(DSH_BODY) + 1] for args in commands if DSH_BODY in args]
            assert actions == ['initialize', 'prepare', 'install', 'verify', 'clean'] + ['probe'] * 4, actions
            create = next(args for args in commands if args[0] == 'create' and DSH_BODY not in args and args[args.index('--name') + 1].endswith('-probe'))
            assert '/runtime-homes:rw,mode=1777' in create and '/root:rw,mode=0770,uid=0,gid=23456' in create
            contract_mount = f'type=bind,src={ROOT / "target/fixture-helpers/linux-arm64"}/out,dst=/fixtures/contract,readonly'
            assert contract_mount in create, create
            assert not any(str(ROOT / 'images/recipe-contract') in arg for arg in create), create
            assert create[create.index('--cap-drop') + 1] == 'ALL'
            copies = [args for args in commands if args[0] == 'cp']
            assert [Path(args[1]).name for args in copies[:4]] == ['package.json', 'pnpm-lock.yaml', 'pnpm-workspace.yaml', 'pnpm-inputs.sha256']
            assert len(copies) == 6 and copies[-1][1].endswith('/usr/local/bin/dsh')
            layout = next(args for args in commands if args[0] == 'layout')
            assert layout[layout.index('--expect-version') + 1] == DSH_SELECTION
            probes = [args for args in commands if DSH_BODY in args and 'probe' in args]
            assert [(args[args.index('--reuid') + 1], args[args.index('--regid') + 1]) for args in probes] == [('12345','23456'),('0','23456'),('12345','0'),('12345','12345')]
            for args in probes:
                assert all(flag in args for flag in ['--bounding-set=-all','--inh-caps=-all','--ambient-caps=-all','--clear-groups','--no-new-privs'])
            clean = next(index for index, args in enumerate(commands) if DSH_BODY in args and 'clean' in args)
            disconnect = next(index for index, args in enumerate(commands) if args[:2] == ['network','disconnect'])
            oracle = commands.index(layout)
            first_probe = commands.index(probes[0])
            assert clean < disconnect < oracle < first_probe
            for args in commands:
                if DSH_BODY in args:
                    action = args[args.index(DSH_BODY) + 1]
                    seconds = '630' if action in ['prepare','install'] else '180'
                    assert seconds in args and '--kill-after=5' in args
        print('standard-node-consumers dsh self-test: ' + case + ' PASS')
    staged_root = (work / 'staged-fixture').resolve()
    staged = staged_root / 'inputs'
    staged.mkdir(parents=True)
    (staged_root / 'pnpm').mkdir()
    import shutil
    shutil.copyfile(ROOT / 'images/pnpm/pin.json', staged_root / 'pnpm/pin.json')
    for name in ['package.json', 'pnpm-lock.yaml', 'pnpm-workspace.yaml', 'pnpm-inputs.sha256']:
        shutil.copyfile(ROOT / 'images/tools/dsh' / name, staged / name)
    for name, flags in [('changed', ['--version', '0.1.5-rc.1']),
                        ('cordis-negative', ['--cordis-negative']),
                        ('cordis-negative-failure', ['--cordis-negative']),
                        ('inputs', ['--version', '0.1.5-rc.1', '--inputs', str(staged)])]:
        state_path = work / ('dsh-' + name + '.json')
        state_path.write_text(json.dumps({'commands': [], 'containers': [], 'volume': None, 'network': None}))
        case = 'cordis-negative' if name == 'cordis-negative-failure' else 'positive'
        env = dict(environment, AVM_FAKE_CASE=case, AVM_FAKE_STATE=str(state_path), AGENT_VM_FIXTURE_ROOT=str(staged_root))
        with tempfile.TemporaryFile() as output:
            result = subprocess.run(['bash', str(ENTRY), 'base:fixture', '--consumer', 'dsh', *flags],
                                    env=env, stdout=output, stderr=output,
                                    timeout=CASE_TIMEOUT_SECONDS)
            output.seek(0)
            text = output.read().decode()
        assert (result.returncode == 0) == (name != 'cordis-negative-failure'), (name, text)
        state = json.loads(state_path.read_text())
        if name.startswith('cordis-negative'):
            # The negative leg runs before the committed install, so a failure in it
            # cannot be mistaken for a healthy run, and the overrides-removed copy is
            # uploaded from this invocation's scratch.
            actions = [args[args.index(DSH_BODY) + 1] for args in state['commands'] if DSH_BODY in args]
            assert actions[:2] == ['initialize', 'cordis-negative'], actions
            uploads = [args for args in state['commands'] if args[0] == 'cp' and args[-1].endswith(':/invocation/cordis-negative')]
            assert len(uploads) == 1 and 'cordis-negative' in uploads[0][1], uploads
            if name == 'cordis-negative':
                assert 'cordisNegative' in text, text[-3000:]
            else:
                # A failing negative leg blocks the repair/readiness steps entirely:
                # a recorded failure cannot be mistaken for acceptance.
                assert 'dsh PASS' not in text
                assert not any('install' in args for args in state['commands'] if DSH_BODY in args)
            assert not state['containers'] and not state['volume']
            print('standard-node-consumers dsh self-test: ' + name + ' PASS')
            continue
        assert state['binding'][2] == '0.1.5-rc.1'
        layout = next(args for args in state['commands'] if args[0] == 'layout')
        assert layout[layout.index('--expect-version') + 1] == '0.1.5-rc.1'
        if name == 'inputs':
            assert all(Path(args[1]).parent == staged for args in state['commands'] if args[0] == 'cp' and not ':' in args[1])
        assert not state['containers'] and not state['volume']
        print('standard-node-consumers dsh self-test: ' + name + ' PASS')
    for flags in [['--version','latest'], ['--version','12'], ['--version','0.1.5-rc.1','--version','0.1.5-rc.2'], ['--inputs','/tmp']]:
        result = subprocess.run(['bash', str(ENTRY), 'base:fixture', '--consumer','dsh', *flags],
                                env=environment, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        assert result.returncode == 2, flags
    # A missing native helper fails instead of quietly rebuilding through the fake
    # `go` on PATH. The checkout's source-only module authorizes as a path but
    # holds no binary, which is exactly the shape both errors this control intends.
    state_path = work / 'dsh-broken-native.json'
    state_path.write_text(json.dumps({'commands': [], 'containers': [], 'volume': None, 'network': None}))
    env = dict(environment, AVM_FAKE_CASE='positive', AVM_FAKE_STATE=str(state_path),
               AGENT_VM_CONTRACT_DIR=str(ROOT / 'images/recipe-contract'))
    result = subprocess.run(['bash', str(ENTRY), 'base:fixture', '--consumer', 'dsh', '--platform', 'linux/arm64'],
                            env=env, capture_output=True, text=True,
                            timeout=CASE_TIMEOUT_SECONDS)
    assert result.returncode != 0, result.stdout
    assert 'no executable recipe-contract' in result.stdout + result.stderr, result.stdout + result.stderr
    print('standard-node-consumers dsh self-test: missing native helper FAILS without a rebuild PASS')


def contract_context_tests(module, work):
    """The adapter owns reuse; the harness checks publication and diagnostics."""
    built = work / 'unit-built' / 'linux-amd64'
    (built / 'out').mkdir(parents=True)
    (built / 'out/recipe-contract').write_bytes(b'fixture helper')
    calls = []

    def built_run(argv, **options):
        calls.append(argv)
        return subprocess.CompletedProcess(argv, 0, str(built) + '\n', '')

    # Even a same-basename context must go through the adapter, not local reuse.
    reusable = work / 'elsewhere' / 'linux-amd64'
    (reusable / 'out').mkdir(parents=True)
    (reusable / 'out/recipe-contract').write_bytes(b'wrong helper')
    with patch.dict(os.environ, {'RECIPE_CONTRACT_CONTEXT': str(reusable)}), \
            patch.object(module.subprocess, 'run', built_run):
        assert module.contract_context('linux/amd64') == built
    assert calls == [['bash', str(module.ROOT / 'script/build/recipe-contract.sh'), '--platform', 'linux/amd64']], calls
    # The native shape goes through the same adapter, without a platform argument.
    with patch.dict(os.environ, {'RECIPE_CONTRACT_CONTEXT': str(reusable)}), \
            patch.object(module.subprocess, 'run', built_run):
        assert module.contract_context_native() == built
    assert calls[-1] == ['bash', str(module.ROOT / 'script/build/recipe-contract.sh'), '--native'], calls

    # A failed build is the harness's failure, with the adapter's diagnostic.
    failed = subprocess.CompletedProcess([], 1, '', 'go.mod selects go1.27.3\n')
    with patch.dict(os.environ, {'RECIPE_CONTRACT_CONTEXT': ''}), \
            patch.object(module.subprocess, 'run', lambda argv, **options: failed):
        try:
            module.contract_context('linux/arm64')
        except module.Failure as error:
            assert 'go1.27.3' in str(error), error
        else:
            raise AssertionError('a failed helper build was accepted')

    # A "successful" build that published no binary is the same failure, earlier.
    empty = work / 'unit-empty' / 'linux-arm64'
    empty.mkdir(parents=True)
    with patch.dict(os.environ, {'RECIPE_CONTRACT_CONTEXT': ''}), \
            patch.object(module.subprocess, 'run', lambda argv, **options: subprocess.CompletedProcess(argv, 0, str(empty) + '\n', '')):
        try:
            module.contract_context('linux/arm64')
        except module.Failure as error:
            assert 'published no binary' in str(error), error
        else:
            raise AssertionError('a helper build without a binary was accepted')
    print('standard-node-consumers self-test: contract context selection PASS')


def native_record_matches(context, native):
    record = context / 'out/.recipe-contract-platform'
    return record.is_file() and record.read_text().strip() == native


def test_native_record():
    with tempfile.TemporaryDirectory(prefix='native-record-control-') as directory:
        context = Path(directory)
        (context / 'out').mkdir()
        record = context / 'out/.recipe-contract-platform'
        record.write_text('linux-arm64\n')
        assert not native_record_matches(context, 'darwin-arm64')
        assert native_record_matches(context, 'linux-arm64')


def native_composed():
    """Build (or reuse) the source checkout's real composed helper.

    Runs before any fake tool enters PATH, so a fake `go` can never be mistaken
    for a build. A recordless or non-executable context is rejected: only the
    native platform's own build can serve host-side helper calls.
    """
    adapter = Path(__file__).resolve().parents[2] / 'script/build/recipe-contract.sh'
    machine = os.uname().machine.lower()
    arch = {'arm64': 'arm64', 'aarch64': 'arm64', 'x86_64': 'amd64', 'amd64': 'amd64'}.get(machine)
    native = f'{os.uname().sysname.lower()}-{arch}'
    if arch is None:
        raise AssertionError('this machine has no native recipe-contract shape')
    supplied = os.environ.get('RECIPE_CONTRACT_CONTEXT')
    environment = {key: value for key, value in os.environ.items() if key != 'RECIPE_CONTRACT_CONTEXT'}
    if supplied:
        helper = Path(supplied) / 'out/recipe-contract'
        if native_record_matches(Path(supplied), native) and os.access(helper, os.X_OK):
            return Path(supplied)
    result = subprocess.run(['bash', str(adapter), '--native'], capture_output=True, text=True, env=environment)
    assert result.returncode == 0, ('cannot build the native helper', result.stdout, result.stderr)
    context = Path(result.stdout.strip())
    helper = context / 'out/recipe-contract'
    assert helper.is_file() and os.access(helper, os.X_OK), ('the native build published no executable helper', context)
    probe = subprocess.run([str(helper), 'pnpm-lock', 'check', 'dsh', str(context / 'absent-probe')],
                           capture_output=True, text=True)
    assert probe.returncode == 1 and probe.stderr.startswith('pnpm-lock: '), ('the helper is not executable', probe.stderr)
    return context


def pi_comparator_tests():
    """The independent shrinkwrap comparator, against the authenticated vectors.

    The npm side is the *real* 0.87.0 tarball's `npm-shrinkwrap.json`, the pnpm
    side is the real recorded `pnpm import` output of that shrinkwrap, and the
    root SRI is the registry receipt both were authenticated with (all three are
    committed Phase 0 evidence under `script/test/fixtures/pi-shrinkwrap-0.87.0`).
    No shape is invented here: the comparator has to reproduce the reviewed
    conversion, including its three representation normalisations, and every
    mutation of the real lock has to fail. These vectors never import production
    JS or a package manager.
    """
    spec = importlib.util.spec_from_file_location('pi_host', ROOT / 'script/test/standard-node-pi.py')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    fixtures = ROOT / 'script/test/fixtures/pi-shrinkwrap-0.87.0'
    shrinkwrap = json.loads((fixtures / 'authenticated-shrinkwrap.json').read_text())
    lock = json.loads((fixtures / 'result/parse-yaml.stdout').read_text())
    receipts = json.loads((fixtures / 'resolutions.json').read_text())
    root_sri = next(receipt['integrity'] for receipt in receipts
                    if receipt['name'] == '@earendil-works/pi-coding-agent')
    observed = module.compare_shrinkwrap(shrinkwrap, lock, root_sri)
    assert observed == {'mergedOccurrences': ['agent-base@9.0.0'],
                        'addedEdges': [('openai@6.40.0', 'ws')],
                        'peerDeclarations': [('debug@4.4.3', 'supports-color')]}, observed

    def fails(label, mutate, reason, root=root_sri):
        broken = json.loads(json.dumps(lock))
        mutate(broken)
        try:
            module.compare_shrinkwrap(shrinkwrap, broken, root)
        except module.base.Failure as error:
            assert reason in str(error), (label, reason, str(error))
        else:
            raise AssertionError('the comparator accepted ' + label)

    def change_sri(target):
        # `marked` carries an authenticated SRI; the five sibling records do not,
        # so changing *their* prepared SRI is (correctly) not a fidelity failure.
        target['packages']['marked@18.0.11']['resolution']['integrity'] = 'sha512-CHANGED'

    def drop_edge(target):
        for key in list(target['snapshots']):
            if key.startswith('@earendil-works/pi-tui@0.87.0'):
                target['snapshots'][key]['dependencies'].pop('marked')

    def add_identity(target):
        target['snapshots']['unreviewed-package@1.0.0'] = {}
        target['packages']['unreviewed-package@1.0.0'] = {
            'resolution': {'integrity': 'sha512-NEW'}}

    def add_edge(target):
        # An edge the authenticated graph does not declare, to an archive it does
        # install: the identity multiset is untouched, so only the edge rule can
        # catch it.
        for key in list(target['snapshots']):
            if key.startswith('@earendil-works/pi-tui@0.87.0'):
                target['snapshots'][key]['dependencies']['cross-spawn'] = '7.0.6'

    def retarget_context(target):
        # The instance was resolved against `ws@8.21.0`. Moving that text to another
        # installed package while every edge, SRI and declaration stays equal leaves
        # the stripped identities identical, so only the context comparison can see
        # it. Reproduced against the committed vectors before the check existed: the
        # comparator returned the three reviewed normalisations and accepted.
        name = '@earendil-works/pi-agent-core'
        moved = name + '@0.87.0(debug@4.4.3)'
        target['snapshots'][moved] = target['snapshots'].pop(name + '@0.87.0(ws@8.21.0)')
        for body in target['snapshots'].values():
            for field in ('dependencies', 'optionalDependencies'):
                edges = body.get(field) or {}
                if edges.get(name) == '0.87.0(ws@8.21.0)':
                    edges[name] = '0.87.0(debug@4.4.3)'

    fails('a retargeted peer context', retarget_context, 'which no authenticated record declares')
    fails('a changed SRI', change_sri, 'prepared SRI')
    fails('a dropped edge', drop_edge, 'drops the edge')
    fails('an added identity', add_identity, 'identities changed')
    fails('an added edge', add_edge, 'adds the edge')
    fails('a wrong pre-run root SRI', lambda target: None, 'prepared root SRI',
          root='sha512-NOTTHERECORDEDROOT')
    # The merge is only tolerated because the review recorded it: with the
    # allowance removed, the same real graph must fail.
    saved = module.SHRINKWRAP_NORMALISATIONS['mergedOccurrences']
    module.SHRINKWRAP_NORMALISATIONS['mergedOccurrences'] = {}
    try:
        module.compare_shrinkwrap(shrinkwrap, lock, root_sri)
    except module.base.Failure as error:
        assert 'not a reviewed normalisation' in str(error), str(error)
    else:
        raise AssertionError('an unreviewed occurrence merge was accepted')
    finally:
        module.SHRINKWRAP_NORMALISATIONS['mergedOccurrences'] = saved
    print('standard-node-consumers pi self-test: shrinkwrap comparator PASS')


def pi_tests(work, environment):
    pi_comparator_tests()
    # The harness reads the committed four inputs and nothing else, so a missing
    # file is a failure here instead of a second input source.
    for directory in (ROOT / 'images/tools/pi', ROOT / 'images/tools/pi/bridge'):
        missing = [name for name in ['package.json', 'pnpm-lock.yaml', 'pnpm-workspace.yaml',
                                     'pnpm-inputs.sha256'] if not (directory / name).is_file()]
        assert not missing, (directory, missing)
    base_environment = environment
    # The fake Docker answers the Pi leg with *content*: each action below gets the
    # document the real driver then judges, so the driver's own decisions are what
    # the case asserts -- the 6/6 byte proof, the authenticated import comparison,
    # the registration scan, the seed idempotence, the published dispatch list, the
    # two independent records and the evidence contract. `MANDATORY` is the bounded
    # subset the default aggregate runs; it holds one case per primitive. `GATED`
    # holds the rest: they need AGENT_VM_PI_PLUMBING_SELF_TEST=1 because each one
    # re-runs the whole leg (tens of seconds), and the entry says what it adds. The
    # `scripted` entries are the ones the fake does NOT model: it returns a chosen
    # exit status for a Pi action instead of producing the document that would cause
    # that status, so they prove only that the leg stops and names the action.
    # Every case below fails on a fake success, on a missing fixture, or on a
    # diagnostic that is not its own intended cause.
    MANDATORY = [
        ('positive', [], 'positive'),
        ('fake-success', [], 'fake-success'),
        ('missing-fixture', [], 'missing-fixture'),
        ('shrinkwrap-edge', ['--version', '0.87.0'], 'shrinkwrap-edge'),
    ]
    GATED = [
        # The same leg under a changed selection: the container is bound to 0.87.0.
        ('changed', ['--version', '0.87.0'], 'positive'),
        # The import route refuses an archive that is not the shrinkwrap route.
        ('no-shrinkwrap', ['--version', '0.87.0'], 'no-shrinkwrap'),
        # The registration scan's two refusals: a measured-count mismatch and an
        # ambiguous (two-positive) notification.
        ('wrong-registration', [], 'wrong-registration'),
        ('ambiguous-registration', [], 'ambiguous-registration'),
        # The mutant table must report its own diagnostic, not merely a status.
        ('wrong-mutant', [], 'wrong-mutant'),
        # Wrapper seeding is idempotent only for the reviewed content.
        ('wrong-seed', [], 'wrong-seed'),
        # The published subcommand list is the reviewed one for the selection.
        ('wrong-dispatch', ['--version', '0.87.0'], 'wrong-dispatch'),
        # The completed SRI of a sibling is the authenticated one.
        ('shrinkwrap-sri', ['--version', '0.87.0'], 'shrinkwrap-sri'),
        # A modern selection must not run the legacy transform probe.
        ('modern-legacy', [], 'modern-legacy'),
        # The resolved bridge/SDK paths, and a competing ancestor copy of the bridge
        # that would be loaded before the reviewed one.
        ('competing-resolution', [], 'competing-resolution'),
        # The bridge entry is the path the wrapper registers, not a manifest `main`:
        # a payload whose own `pi.extensions` names a different file is refused. The
        # no-entry-field shape itself (the reviewed bridge) is what every case above
        # answers with, so a model that demanded a `main` fails the mandatory
        # `positive` case -- the hole that let the real leg fail while this passed.
        ('bridge-entry-mismatch', [], 'bridge-entry-mismatch'),
        # scripted: verify-pi.sh's status.
        ('verify-fails', [], 'verify-fails'),
        # scripted: the four Pi actions below.
        ('root-sri', [], 'root-sri'),
        ('mutants', [], 'mutants'),
        ('install-pi', [], 'install-pi'),
        ('initialise-failure', [], 'initialize'),
        # scripted: the layout oracle's status (the real oracle needs a real root).
        ('layout', [], 'layout'),
    ]
    gated = os.environ.get('AGENT_VM_PI_PLUMBING_SELF_TEST') == '1'
    selected = MANDATORY + (GATED if gated else [])

    def hex_string(value, length):
        return isinstance(value, str) and len(value) == length and all(c in '0123456789abcdef' for c in value)

    for name, flags, case in selected:
        state_path = work / ('pi-' + name + '.json')
        state_path.write_text(json.dumps({'commands': [], 'containers': []}))
        env = dict(base_environment, AVM_FAKE_CASE=case, AVM_FAKE_STATE=str(state_path))
        with tempfile.TemporaryFile() as output:
            result = subprocess.run(['bash', str(ENTRY), 'base:fixture', '--consumer', 'pi', *flags],
                                    env=env, stdout=output, stderr=output,
                                    timeout=CASE_TIMEOUT_SECONDS)
            output.seek(0)
            text_ = output.read().decode()
        expected_pass = case == 'positive'
        assert (result.returncode == 0) == expected_pass, (name, result.returncode, text_[-3000:])
        state = json.loads(state_path.read_text())
        assert not state['containers'], (name, state['containers'])
        actions = [args[args.index(PI_BODY) + 1] for args in state['commands'] if PI_BODY in args]
        if name == 'positive':
            assert actions[:5] == ['initialize', 'root-sri', 'selected-archive', 'install-pi', 'graph'], actions
            assert actions.index('root-sri') < actions.index('install-pi')
            assert actions.index('selected-archive') < actions.index('install-pi')
            for required in ('archives', 'bytes', 'install-bridge',
                             'runtime', 'verify', 'registration', 'resolution', 'read',
                             'seed', 'mutants', 'clean'):
                assert required in actions, (required, actions)
            assert actions.count('verify') == 3, actions
            assert actions.count('registration') == 1, actions
            assert actions.index('install-bridge') < actions.index('verify')
            assert actions.count('probe') == 4, actions
            create = next(args for args in state['commands']
                          if args[0] == 'create' and args[args.index('--name') + 1].endswith('-probe'))
            assert '/runtime-homes:rw,mode=1777' in create and '/root:rw,mode=0770,uid=0,gid=23456' in create
            assert create[create.index('--cap-drop') + 1] == 'ALL'
            assert f'type=bind,src={ROOT / "target/fixture-helpers/linux-arm64"}/out,dst=/tmp/recipe-contract,readonly' in create, create
            # Every harness invocation carries the image platform as an environment
            # variable, never as a host default: the driver passes it, and a run that
            # dropped it would probe whatever the host happened to be.
            harness_execs = [args for args in state['commands'] if args[0] == 'exec' and PI_BODY in args]
            assert harness_execs, state['commands']
            for args in harness_execs:
                assert args[:2] == ['exec', '-e'], args
                assert args[2] == 'AGENT_VM_HARNESS_PLATFORM=linux/arm64', args
            probes = [args for args in harness_execs if 'probe' in args]
            assert [(args[args.index('--reuid') + 1], args[args.index('--regid') + 1])
                    for args in probes] == [('12345', '23456'), ('0', '23456'), ('12345', '0'),
                                            ('12345', '12345')]
            for args in probes:
                assert all(flag in args for flag in ['--bounding-set=-all', '--inh-caps=-all',
                                                     '--ambient-caps=-all', '--clear-groups',
                                                     '--no-new-privs'])
            # Exactly the four reviewed inputs of each project are copied in, and
            # nothing else from the checkout: the container's manager state is the
            # committed graph, never a second input source.
            copies = sorted(args[2].split(':', 1)[1] for args in state['commands']
                            if args[0] == 'cp' and ':' in args[2] and args[1].startswith(str(ROOT)))
            assert copies == sorted(f'{prefix}/{name_}'
                                    for prefix in ('/opt/agent-vm/pi', '/opt/agent-vm/pi-packages')
                                    for name_ in ('package.json', 'pnpm-lock.yaml',
                                                  'pnpm-workspace.yaml', 'pnpm-inputs.sha256')), copies
        if name == 'changed':
            layout = [args for args in state['commands'] if args[0] == 'layout']
            assert layout and layout[0][layout[0].index('--expect-version') + 1] == '0.87.0', layout
            assert state['pi_version'] == '0.87.0'
            # The binding is what the container was initialized with, not what the
            # flag asked for: token, source commit, Pi version, bridge version.
            assert state['pi_binding'][0].startswith('pnpm-primitives-'), state['pi_binding']
            assert hex_string(state['pi_binding'][1], 40), state['pi_binding']
            # The changed leg selects another Pi and keeps the committed bridge,
            # exactly like the CI invocation it models.
            assert state['pi_binding'][2:] == ['0.87.0', BRIDGE_SELECTION], state['pi_binding']
        if name == 'fake-success':
            size = len(PI_SHAPES[PI_SELECTION]['members'])
            assert (f'did not report {size}/{size} Pi sibling archives and installed bytes verified'
                    in text_), text_[-2000:]
        if name == 'missing-fixture':
            assert 'missing/ambiguous evidence: initialize' in text_, text_[-2000:]
        if name == 'competing-resolution':
            assert 'has another copy the loader could load' in text_, text_[-2000:]
            assert ('/opt/agent-vm/pi-packages/node_modules/pi-claude-bridge/node_modules/'
                    'pi-claude-bridge' in text_), text_[-2000:]
        if name == 'bridge-entry-mismatch':
            assert ("the bridge manifest declares the extension entries ['dist/index.js'] but the "
                    'image registers src/index.ts' in text_), text_[-2000:]
        if name == 'verify-fails':
            assert 'verify-pi.sh failed; see the verification log' in text_, text_[-2000:]
        if name == 'no-shrinkwrap':
            assert ('the selected archive carries no npm-shrinkwrap.json, so the authenticated '
                    'import route cannot be the one exercised' in text_), text_[-2000:]
        if name == 'wrong-registration':
            # The measured catalog is bound to the (Pi, bridge) pair, so the
            # diagnostic names both versions. The count comes from the driver's own
            # table, so a reviewed bump of BRIDGE_MODELS moves this expectation with
            # it instead of leaving a stale literal behind (#340).
            expected = pi_driver().BRIDGE_MODELS[(PI_SELECTION, BRIDGE_SELECTION)]
            assert (f'the bridge registered {WRONG_REGISTRATION_MODELS} models; the measured '
                    f'catalog for Pi {PI_SELECTION} with bridge {BRIDGE_SELECTION} is '
                    f'{expected}' in text_), text_[-2000:]
        if name == 'ambiguous-registration':
            assert 'registration is not one unambiguous positive' in text_, text_[-2000:]
        if name == 'wrong-mutant':
            assert 'is not the expected link-mismatch' in text_, text_[-2000:]
        if name == 'wrong-seed':
            assert 'seed idempotent: identical=False, reviewed True' in text_, text_[-2000:]
        if name == 'wrong-dispatch':
            assert 'is not the reviewed' in text_, text_[-2000:]
            assert "'update'" in text_, text_[-2000:]
        if name == 'shrinkwrap-sri':
            assert ("prepared SRI 'sha512-pi-agent-core' is not the authenticated "
                    "'sha512-NOTTHEAUTHENTICATEDONE'") in text_, text_[-2000:]
        if name == 'shrinkwrap-edge':
            # The fixture puts the unreviewed edge in the *authenticated* shrinkwrap,
            # so preparation drops it. The opposite direction (an edge preparation
            # adds) is the comparator table's `an added edge` case, which runs on
            # every invocation above.
            assert 'drops the edge unreviewed-new-edge' in text_, text_[-2000:]
        if name == 'modern-legacy':
            assert 'a modern selection ran the legacy transform probe' in text_, text_[-2000:]
        if name == 'layout':
            # The oracle's own refusal is not modelled (it needs a real image root),
            # so the case proves the leg propagates the status and names the tool.
            assert 'standard-node-layout.py' in text_ and "): status 1" in text_, text_[-2000:]
        if name in ('root-sri', 'mutants', 'install-pi', 'initialise-failure'):
            # scripted: the fake fails the action itself, so the claim is only that
            # the leg stops there with that action named and no later action run.
            action = 'initialize' if name == 'initialise-failure' else name
            assert actions[-1] == action, (name, actions)
            assert f'status 19: scripted failure: {action}' in text_, text_[-2000:]
        print('standard-node-consumers pi self-test: ' + name + ' PASS')
    if not gated:
        print('standard-node-consumers pi self-test: gated cases SKIPPED '
              '(set AGENT_VM_PI_PLUMBING_SELF_TEST=1): ' + ', '.join(entry[0] for entry in GATED))
    for flags in [['--version', 'latest'], ['--version', '0.87.0', '--version', '1.4.0'],
                  ['--bridge-version', 'nope'], ['--platform', 'linux/riscv64']]:
        result = subprocess.run(['bash', str(ENTRY), 'base:fixture', '--consumer', 'pi', *flags],
                                env=base_environment, stdout=subprocess.DEVNULL,
                                stderr=subprocess.DEVNULL)
        assert result.returncode == 2, flags
    print('standard-node-consumers pi self-test: arguments and committed inputs PASS')


def main():
    global ROOT, ENTRY
    test_native_record()
    # Before any fake tool is installed: the real helper a host upgrade would use.
    real_native = native_composed()
    with tempfile.TemporaryDirectory(prefix='standard-node-self-test-') as directory:
        work = Path(directory)
        tools = work / 'bin'
        tools.mkdir()
        for executable, mode in [('docker', '--fake-docker'), ('python3', '--fake-python'), ('go', '--fake-go')]:
            file = tools / executable
            file.write_text(f'#!{sys.executable}\nimport runpy,sys\nsys.argv=[{str(Path(__file__).resolve())!r},{mode!r},*sys.argv[1:]]\nrunpy.run_path(sys.argv[0],run_name="__main__")\n')
            file.chmod(0o755)
        # Run the real adapter in a scratch checkout so its exact-path reuse
        # rule is tested without writing into the developer's target directory.
        source_root = ROOT
        ROOT = (work / 'repo').resolve()
        (ROOT / 'script/test').mkdir(parents=True)
        (ROOT / 'script/build').mkdir()
        for path in (source_root / 'script/test').iterdir():
            destination = ROOT / 'script/test' / path.name
            if path.name in ['standard-node-consumers.py', 'standard-node-consumers.sh']:
                shutil.copyfile(path, destination)
            else:
                destination.symlink_to(path)
        shutil.copyfile(source_root / 'script/build/recipe-contract.sh',
                        ROOT / 'script/build/recipe-contract.sh')
        shutil.copytree(source_root / 'images', ROOT / 'images', symlinks=True)
        (ROOT / '.git').symlink_to(source_root / '.git')
        ENTRY = ROOT / 'script/test/standard-node-consumers.sh'
        # Two contexts, deliberately distinct: the real native helper a host upgrade
        # authorizes, at the exact path project.py derives for this checkout, and a
        # non-executable stand-in for the fake Docker mount. They must never be the
        # same directory, or the fake would overwrite the real one on a linux/arm64
        # host.
        native_arch = {'arm64': 'arm64', 'aarch64': 'arm64', 'x86_64': 'amd64', 'amd64': 'amd64'}[os.uname().machine.lower()]
        host_shape = ROOT / 'target/recipe-contract' / f'{os.uname().sysname.lower()}-{native_arch}'
        assert host_shape.resolve() != (ROOT / 'target/fixture-helpers/linux-arm64').resolve()
        shutil.copytree(real_native / 'out', host_shape / 'out')
        contract = ROOT / 'target/fixture-helpers/linux-arm64'
        (contract / 'out').mkdir(parents=True)
        (contract / 'out/recipe-contract').write_bytes(b'fixture helper')
        (contract / 'out/run-install.sh').write_text('fixture run-install\n')
        assert not os.access(contract / 'out/recipe-contract', os.X_OK), 'the fake mount helper must not be executable'
        # The scratch tree is a synthetic checkout, not a complete copy of the
        # repository. Git status must inspect the source worktree it was built
        # from; otherwise every tracked file absent from the scratch tree is
        # listed as a deletion and its output can exceed the command bound.
        environment = dict(os.environ, PATH=str(tools) + os.pathsep + os.environ['PATH'],
                           GIT_WORK_TREE=str(source_root),
                           AGENT_VM_EVIDENCE_ROOT=str(work / 'evidence-subprocess'),
                           AGENT_VM_CONTRACT_DIR=str(host_shape / 'out'),
                           RECIPE_CONTRACT_CONTEXT=str(contract))
        for variable in ['NODE_OPTIONS', 'NODE_PATH', 'BUN_OPTIONS']:
            environment.pop(variable, None)
        spec = importlib.util.spec_from_file_location('primitive_host', ROOT / 'script/test/standard-node-consumers.py')
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        # Fake-Docker runs must not leave artifact-shaped evidence in the build
        # log directory: redirect it and prove the real directory stayed untouched.
        evidence_root = work / 'evidence'
        evidence_root.mkdir()
        module.EVIDENCE_ROOT = evidence_root
        real_evidence = module.ROOT / 'target/ci-logs'
        live_invocation = module.Invocation

        def bare_invocation(**attributes):
            """Invocation stand-in that avoids evidence-directory side effects."""
            invocation = module.Invocation.__new__(module.Invocation)
            invocation.logs = Path('unused-evidence')
            invocation.containers = []
            invocation.volume = None
            invocation.network = None
            invocation.index = 0
            invocation.setup_rw = 0
            invocation.rw_kib = 0
            invocation.fixture_kib = 0
            invocation.recording_failures = []
            for name, value in attributes.items():
                setattr(invocation, name, value)
            return invocation

        def in_process(case, budget=None, on_create=None):
            """Run main() against scripted docker; budget stays a module constant."""
            state_path = work / ('in-process-' + case + '.json')
            state_path.write_text(json.dumps({'commands': [], 'containers': [], 'volume': None, 'network': None}))
            run_environment = dict(environment, AVM_FAKE_CASE=case, AVM_FAKE_STATE=str(state_path))
            created = []

            def create(*args):
                invocation = live_invocation(*args)
                if on_create is not None:
                    on_create(invocation)
                created.append(invocation)
                return invocation

            output = io.StringIO()
            saved = {sig: signal.getsignal(sig) for sig in [signal.SIGINT, signal.SIGTERM, signal.SIGHUP]}
            try:
                with patch.dict(os.environ, run_environment), patch.object(module, 'Invocation', create), \
                        contextlib.redirect_stdout(output), contextlib.redirect_stderr(output):
                    if budget is None:
                        status = module.main(['base:fixture', '--consumer', 'primitives', '--platform', 'linux/arm64'])
                    else:
                        with patch.object(module, 'PRIMITIVE_SETUP_BUDGET_KIB', budget):
                            status = module.main(['base:fixture', '--consumer', 'primitives', '--platform', 'linux/arm64'])
            finally:
                for sig, handler in saved.items():
                    signal.signal(sig, handler)
            return status, output.getvalue(), json.loads(state_path.read_text()), created[0]

        cases = ['positive', 'driver', 'daemon-platform', 'image-platform', 'container-platform',
                 'capacity', 'capacity-start', 'budget', 'home-budget', 'device-setup', 'device-type', 'acl-create', 'acl-readback',
                 'acl-remove', 'device-remove', 'create', 'copy', 'start', 'readiness', 'exec',
                 'wait', 'disconnect', 'attachments', 'remove', 'volume-remove', 'network-remove',
                 'stale', 'missing', 'watchdog-timeout', 'signal', 'exec-and-cleanup']
        for case in cases:
            state_path = work / (case + '.json')
            state_path.write_text(json.dumps({'commands': [], 'containers': [], 'volume': None, 'network': None}))
            env = dict(environment, AVM_FAKE_CASE=case, AVM_FAKE_STATE=str(state_path))
            result = subprocess.run(['bash', str(ENTRY), 'base:fixture', '--consumer', 'primitives', '--platform', 'linux/arm64'],
                                    env=env, capture_output=True, text=True, timeout=150)
            child_failures = ['capacity-start', 'device-setup', 'acl-create', 'acl-readback', 'acl-remove', 'device-remove',
                              'create', 'copy', 'start', 'readiness', 'exec', 'disconnect', 'remove',
                              'volume-remove', 'network-remove', 'exec-and-cleanup']
            expected = 0 if case == 'positive' else 124 if case == 'watchdog-timeout' else 143 if case == 'signal' else 19 if case in child_failures else 1
            assert result.returncode == expected, (case, result.returncode, result.stdout, result.stderr)
            marker = 'standard-node-consumers: primitives PASS'
            assert (marker in result.stdout) == (case == 'positive'), (case, result.stdout)
            state = json.loads(state_path.read_text())
            if case == 'positive':
                assert not state['containers'] and not state['volume'] and not state['network']
                creates = [args for args in state['commands'] if args[0] == 'create']
                assert len(creates) == 4
                assert all('--name' in args for args in creates)
                assert not any(args[0] == 'run' for args in state['commands'])
                main_create = next(args for args in creates if args[args.index('--name') + 1].endswith('-probe'))
                assert '/root:rw,mode=0770,uid=0,gid=23456' in main_create
                assert '/runtime-homes:rw,mode=1777' in main_create
                assert 'MKNOD' not in main_create and 'CHOWN' not in main_create
                assert main_create[main_create.index('--cap-drop') + 1] == 'ALL'
                assert sum('readonly' in arg for arg in main_create) == 2
                # The audit execs `<mount>/recipe-contract`, so the mount must be a
                # composed directory. The source-only module holds no binary.
                assert f'type=bind,src={contract}/out,dst=/contract,readonly' in main_create, main_create
                assert not any(str(ROOT / 'images/recipe-contract') in arg for arg in main_create), main_create
                probes = [args for args in state['commands'] if 'probe' in args and '--bounding-set=-all' in args]
                assert len(probes) == 28
                assert all('--no-new-privs' in args and '--clear-groups' in args for args in probes)
            if case not in ['remove', 'volume-remove', 'network-remove', 'exec-and-cleanup']:
                assert not state['containers'] and not state['volume'] and not state['network'], (case, state)
            if case == 'exec-and-cleanup':
                # A real probe fails first; cleanup then fails with a different
                # status. Replacing the primary status with 23 must fail here.
                probes = [args for args in state['commands'] if args[0] == 'exec' and 'probe' in args]
                assert len(probes) == 1, (case, len(probes))
                assert state['containers'] and state['containers'][0].endswith('-probe'), state
                assert state['volume'] is None and state['network'] is None, state
                assert 'scripted failure: exec-and-cleanup' in result.stderr
                assert 'scripted failure: cleanup' in result.stderr and 'owned cleanup failed' in result.stderr
                assert 'status 19' in result.stderr and 'status 23' in result.stderr, result.stderr
            print('standard-node-consumers self-test: ' + case + ' PASS')
        contract_context_tests(module, work)
        dsh_tests(work, environment)
        for args in [[], ['base', '--bad'], ['base', '--consumer', 'primitives', '--extra'],
                     ['base', '--consumer', 'primitives', '--platform', 'linux/riscv64']]:
            result = subprocess.run(['bash', str(ENTRY), *args], env=environment, capture_output=True)
            assert result.returncode == 2
        result = subprocess.run(['bash', str(ENTRY), 'base', '--consumer', 'copilot'],
                                env=environment, capture_output=True)
        assert result.returncode == 2 and b'consumer not migrated to pnpm yet' in result.stderr
        pi_tests(work, environment)
        sentinel = work / 'preloaded'
        preload = work / 'preload.cjs'
        preload.write_text(f'require("fs").writeFileSync({str(sentinel)!r}, "unsafe")')
        for variable, value in [('NODE_OPTIONS', '--require=' + str(preload)), ('NODE_PATH', str(work)), ('BUN_OPTIONS', '--preload=' + str(preload))]:
            result = subprocess.run(['bash', str(ENTRY), 'base', '--consumer', 'primitives'],
                                    env=dict(environment, **{variable: value}), capture_output=True)
            assert result.returncode == 1 and not sentinel.exists()
            assert b'runtime overrides' in result.stderr
        # That loop drives the host audit, which is a different file from the fixture
        # body the container starts: the fake docker answers for `BODY` by construction,
        # so no case above ever ran the body's own guard. Drive it directly. The body's
        # environment is stated here rather than inherited -- no fake docker, no fake
        # `python3` -- because a run that got past the guard would otherwise be answered
        # by the fake instead of failing at the body's own `exec`.
        body = ROOT / 'script/test/fixtures/standard-node-consumers.sh'
        for variable, value in [('NODE_OPTIONS', '--require=/tmp/evil.js'), ('NODE_PATH', '/tmp'),
                                ('BUN_OPTIONS', '--preload=/tmp/evil.js')]:
            result = subprocess.run(['bash', str(body), 'ready'],
                                    env={'PATH': '/usr/bin:/bin', variable: value},
                                    capture_output=True, text=True)
            assert result.returncode == 1, (variable, result.returncode, result.stderr)
            assert result.stderr == 'standard-node-consumers: manager runtime overrides are unsupported\n', \
                (variable, result.stderr)
            assert 'PASS' not in result.stdout + result.stderr, (variable, result.stdout)
        print('standard-node-consumers self-test: fixture runtime-override guard PASS')
        # S1: an unwritable evidence filesystem must not abort owned cleanup or
        # replace a real child status, yet must still fail when nothing else did.
        invocation = bare_invocation(logs=FullEvidence(), containers=['owned-container'],
                                     network='owned-network', volume='owned-volume')
        commands = []

        def cleanup_run(args, **kwargs):
            commands.append(list(args))
            found = 'owned-container\n' if args[1] == 'ps' else ''
            return subprocess.CompletedProcess(args, 0, found, ''), False

        with patch.object(invocation, 'run', cleanup_run):
            try:
                invocation.cleanup()
            except module.Failure as error:
                assert error.status == module.RECORDING_STATUS, error.status
                assert 'evidence' in str(error)
            else:
                raise AssertionError('cleanup swallowed an evidence-recording failure')
        assert [args[1:3] for args in commands] == [['ps', '-aq'], ['rm', '-f'], ['network', 'rm'], ['volume', 'rm']], commands
        assert invocation.containers == [] and len(invocation.recording_failures) == 4

        invocation = bare_invocation(logs=FullEvidence())
        with patch.object(invocation, 'run', lambda args: (subprocess.CompletedProcess(args, 19, '', 'scripted child failure\n'), False)), \
                contextlib.redirect_stderr(io.StringIO()) as gap:
            try:
                invocation.command('docker', 'exec', 'probe')
            except module.Failure as error:
                assert error.status == 19 and 'status 19' in str(error), error.status
            else:
                raise AssertionError('child failure was swallowed')
        assert 'evidence' in gap.getvalue()

        invocation = bare_invocation(logs=FullEvidence())
        with patch.object(invocation, 'run', lambda args: (subprocess.CompletedProcess(args, 0, 'ok\n', ''), False)):
            try:
                invocation.command('docker', 'ps')
            except module.Failure as error:
                assert error.status == module.RECORDING_STATUS, error.status
            else:
                raise AssertionError('unrecorded success was accepted')

        # The budget preflight inventories the same evidence filesystem, so its
        # OSError must also become a recording failure, never escape cleanup.
        def unreadable_evidence():
            raise OSError(errno.EIO, 'Input/output error')

        inventory_commands = []

        def inventory_run(args, **kwargs):
            inventory_commands.append(list(args))
            found = 'owned-container\n' if args[1] == 'ps' else ''
            return subprocess.CompletedProcess(args, 0, found, ''), False

        invocation = bare_invocation(logs=FullEvidence(), containers=['owned-container'],
                                     network='owned-network', volume='owned-volume')
        with patch.object(invocation, 'run', inventory_run), \
                patch.object(invocation, 'evidence_allowance_bytes', unreadable_evidence):
            try:
                invocation.cleanup()
            except module.Failure as error:
                assert error.status == module.RECORDING_STATUS, error.status
                assert 'evidence' in str(error)
            else:
                raise AssertionError('budget-inventory OSError escaped cleanup')
        assert [args[1:3] for args in inventory_commands] == \
            [['ps', '-aq'], ['rm', '-f'], ['network', 'rm'], ['volume', 'rm']], inventory_commands
        assert invocation.containers == []

        invocation = bare_invocation(logs=FullEvidence())
        with patch.object(invocation, 'run', lambda args: (subprocess.CompletedProcess(args, 19, '', 'scripted child failure\n'), False)), \
                patch.object(invocation, 'evidence_allowance_bytes', unreadable_evidence), \
                contextlib.redirect_stderr(io.StringIO()) as gap:
            try:
                invocation.command('docker', 'exec', 'probe')
            except module.Failure as error:
                assert error.status == 19 and 'status 19' in str(error), error.status
            else:
                raise AssertionError('child failure was swallowed by budget inventory failure')
        assert 'evidence' in gap.getvalue()

        invocation = bare_invocation(logs=FullEvidence())
        with patch.object(invocation, 'run', lambda args: (subprocess.CompletedProcess(args, 0, 'ok\n', ''), False)), \
                patch.object(invocation, 'evidence_allowance_bytes', unreadable_evidence):
            try:
                invocation.command('docker', 'ps')
            except module.Failure as error:
                assert error.status == module.RECORDING_STATUS, error.status
            else:
                raise AssertionError('unrecorded success was accepted after inventory failure')

        def stub_main(child_status):
            invocation = bare_invocation(logs=FullEvidence(), containers=['owned-container'],
                                         network='owned-network', volume='owned-volume')

            def execute():
                if child_status:
                    raise module.Failure('primary child failure', child_status)

            invocation.execute = execute
            output = io.StringIO()
            with patch.object(module, 'Invocation', lambda *args: invocation), \
                    patch.object(invocation, 'run', cleanup_run), \
                    contextlib.redirect_stdout(output), contextlib.redirect_stderr(output):
                status = module.main(['base:fixture', '--consumer', 'primitives', '--platform', 'linux/arm64'])
            return status, output.getvalue(), invocation

        status, output, invocation = stub_main(19)
        assert status == 19, (status, output)
        assert 'primary child failure' in output and 'evidence' in output
        assert invocation.containers == []
        status, output, invocation = stub_main(None)
        assert status == module.RECORDING_STATUS, (status, output)
        assert 'standard-node-consumers: primitives PASS' not in output

        # S2: capture is bounded while reading and the shared budget is rechecked
        # after every command, including late probes, before PASS is possible.
        result, overrun = bare_invocation().run([sys.executable, '-c',
            'import sys; sys.stdout.write("o" * 1000000); sys.stderr.write("e" * 1000000)'])
        assert overrun and result.returncode < 0, result.returncode
        assert len(result.stdout) + len(result.stderr) <= module.COMMAND_OUTPUT_LIMIT_KIB * 1024
        result, overrun = bare_invocation().run([sys.executable, '-c',
            'import sys; print("out"); print("err", file=sys.stderr)'])
        assert not overrun and result.stdout == 'out\n' and result.stderr == 'err\n'

        # A descendant holding the output pipes must not extend a command past
        # its deadline; a prompt descendant still drains and succeeds.
        held = ('import subprocess, sys; subprocess.Popen([sys.executable, "-c", '
                '"import time; time.sleep(10)"]); print("leader done")')
        prompt = ('import subprocess, sys; subprocess.Popen([sys.executable, "-c", '
                  '"import time; time.sleep(0.1)"]); print("leader done")')
        with patch.object(module, 'COMMAND_TIMEOUT_SECONDS', 1.0):
            started = time.monotonic()
            try:
                bare_invocation().run([sys.executable, '-c', held])
                raise AssertionError('held output pipe was accepted')
            except module.Failure as error:
                assert error.status == 124 and 'drain' in str(error), (error.status, str(error))
            assert time.monotonic() - started < 2.5, 'drain was not bounded by the command deadline'
        result, overrun = bare_invocation().run([sys.executable, '-c', prompt])
        assert not overrun and result.returncode == 0 and result.stdout.strip() == 'leader done'

        # Reader failures must fail the command instead of silently truncating
        # evidence into a success.
        class BrokenPipe:
            def read1(self, size):
                raise OSError(5, 'Input/output error')

        capture = module.Capture(None, 1024)
        capture._drain('stdout', BrokenPipe())
        assert isinstance(capture.error, OSError)

        class ReaderFailure(module.Capture):
            def _drain(self, name, pipe):
                self.error = OSError(5, 'Input/output error')

        with patch.object(module, 'Capture', ReaderFailure):
            try:
                bare_invocation().run([sys.executable, '-c', 'print("out")'])
                raise AssertionError('reader failure was swallowed')
            except module.Failure as error:
                assert error.status == 1 and 'capture failed' in str(error), (error.status, str(error))

        status, output, state, invocation = in_process('late-output')
        assert status == 1 and 'capture bound' in output, (status, output)
        assert 'standard-node-consumers: primitives PASS' not in output
        probes = [args for args in state['commands'] if args[0] == 'exec' and 'probe' in args]
        assert len(probes) == 1, len(probes)
        assert not state['containers'] and not state['volume'] and not state['network'], state
        largest = max(file.stat().st_size for file in invocation.logs.rglob('*') if file.is_file())
        assert largest <= module.COMMAND_OUTPUT_LIMIT_KIB * 1024 + 1024, largest

        status, output, state, _ = in_process('cumulative-log', budget=1024)
        assert status == 1 and 'setup budget overrun' in output, (status, output)
        assert 'standard-node-consumers: primitives PASS' not in output
        probes = [args for args in state['commands'] if args[0] == 'exec' and 'probe' in args]
        assert 1 <= len(probes) < 28, len(probes)
        assert not state['containers'] and not state['volume'] and not state['network'], state

        # Recording itself must respect the remaining allowance: cap a log body
        # that does not fit and keep the retained allocation under the budget.
        with tempfile.TemporaryDirectory(prefix='evidence-budget-') as evidence:
            invocation = bare_invocation(logs=Path(evidence))
            invocation.rw_kib = module.PRIMITIVE_SETUP_BUDGET_KIB - 8
            failure = invocation.record(['docker', 'probe'],
                                        subprocess.CompletedProcess(['docker', 'probe'], 0, 'X' * 20000, ''), False)
            assert failure is not None and failure.status == 1 and 'overrun' in str(failure)
            assert invocation.evidence_allocated_bytes() <= 8 * 1024
            assert module.EVIDENCE_TRUNCATED in next(Path(evidence).rglob('*.log')).read_bytes()

        # Cleanup with an exhausted allowance still removes every owned resource,
        # retains nothing further, and fails instead of printing PASS.
        with tempfile.TemporaryDirectory(prefix='evidence-exhausted-') as evidence:
            invocation = bare_invocation(logs=Path(evidence), containers=['owned-container'],
                                         network='owned-network', volume='owned-volume')
            invocation.rw_kib = module.PRIMITIVE_SETUP_BUDGET_KIB
            commands = []

            def exhausted_run(args, **kwargs):
                commands.append(list(args))
                found = 'owned-container\n' if args[1] == 'ps' else ''
                return subprocess.CompletedProcess(args, 0, found, ''), False

            with patch.object(invocation, 'run', exhausted_run):
                try:
                    invocation.cleanup()
                except module.Failure as error:
                    assert 'overrun' in str(error) and 'owned cleanup failed' in str(error)
                else:
                    raise AssertionError('exhausted allowance accepted cleanup')
            assert [args[1:3] for args in commands] == [['ps', '-aq'], ['rm', '-f'], ['network', 'rm'], ['volume', 'rm']], commands
            assert invocation.containers == []
            assert not list(Path(evidence).rglob('*.log'))
            assert invocation.retained_kib() <= module.PRIMITIVE_SETUP_BUDGET_KIB

        # End to end: budget set to the pre-cleanup retention must not be
        # overshot by cleanup logs, must not print PASS, and must still remove
        # owned resources; a small headroom repairs the positive.
        def watch_cleanup(invocation):
            original = invocation.cleanup

            def cleanup():
                invocation.pre_cleanup_kib = invocation.retained_kib()
                invocation.pre_cleanup_logs = len(list(invocation.logs.rglob('*.log')))
                return original()

            invocation.cleanup = cleanup

        status, output, state, relaxed = in_process('positive', budget=1024, on_create=watch_cleanup)
        assert status == 0 and 'standard-node-consumers: primitives PASS' in output, (status, output)
        assert not state['containers'] and not state['volume'] and not state['network'], state
        assert relaxed.retained_kib() <= 1024
        tight_budget = relaxed.pre_cleanup_kib + 1
        status, output, state, tight = in_process('positive', budget=tight_budget, on_create=watch_cleanup)
        assert status != 0 and 'standard-node-consumers: primitives PASS' not in output, (status, output)
        assert 'owned cleanup failed' in output and 'setup budget overrun' in output, output
        assert not state['containers'] and not state['volume'] and not state['network'], state
        assert tight.retained_kib() <= tight_budget, (tight.retained_kib(), tight_budget)
        assert len(list(tight.logs.rglob('*.log'))) == tight.pre_cleanup_logs

        # A cumulative overrun only visible in the final state must still block
        # PASS, even when cleanup itself succeeded.
        invocation = bare_invocation(logs=FullEvidence(), rw_kib=module.PRIMITIVE_SETUP_BUDGET_KIB + 1)
        invocation.execute = lambda: None
        output = io.StringIO()
        with patch.object(module, 'Invocation', lambda *args: invocation), \
                contextlib.redirect_stdout(output), contextlib.redirect_stderr(output):
            status = module.main(['base:fixture', '--consumer', 'primitives', '--platform', 'linux/arm64'])
        assert status == 1 and 'standard-node-consumers: primitives PASS' not in output.getvalue(), (status, output.getvalue())
        assert 'setup budget overrun' in output.getvalue()

        # A host-command timeout must be a hard failure, not missing evidence success.
        with patch.object(module, 'COMMAND_TIMEOUT_SECONDS', 0.2):
            try:
                bare_invocation().run(['sleep', '30'])
                raise AssertionError('timeout swallowed')
            except module.Failure as error:
                assert error.status == 124 and 'timeout' in str(error)
        # The redirect is proven positively: a child's evidence appears under the
        # redirected root, not the build-log default. A real harness may legitimately
        # add its own evidence while this self-test runs, so only this run's tokens
        # are checked for leakage into target/ci-logs.
        own_tokens = set()

        def note_tokens(state):
            for args in state['commands']:
                if args[0] != 'create' or '--name' not in args:
                    continue
                name = args[args.index('--name') + 1]
                for suffix in ('-capacity', '-setup', '-probe'):
                    if name.endswith(suffix):
                        own_tokens.add(name[:-len(suffix)])

        for path in work.glob('*.json'):
            note_tokens(json.loads(path.read_text()))
        redirected = {path.name for path in (work / 'evidence-subprocess').glob('pnpm-primitives-*')}
        assert own_tokens, 'the self-test recorded no invocation token'
        assert redirected, 'no child evidence reached the redirected evidence root'
        own_tokens |= redirected
        leaked = sorted(path.name for path in real_evidence.glob('pnpm-primitives-*')
                        if path.name in own_tokens) if real_evidence.is_dir() else []
        assert not leaked, ('the fake suite wrote evidence into target/ci-logs', leaked)
    print('standard-node-consumers: plumbing self-test PASS (no native acceptance claim)')


if __name__ == '__main__':
    if len(sys.argv) > 1 and sys.argv[1] == '--fake-docker':
        sys.exit(fake_docker(sys.argv[2:]))
    if len(sys.argv) > 1 and sys.argv[1] == '--fake-python':
        sys.exit(fake_python(sys.argv[2:]))
    if len(sys.argv) > 1 and sys.argv[1] == '--fake-go':
        sys.exit(fake_go(sys.argv[2:]))
    main()

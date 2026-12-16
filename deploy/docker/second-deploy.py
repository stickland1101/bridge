#!/usr/bin/env python3
"""Pull/smoke, then explicitly switch existing Docker services; no builds or cron edits."""
import argparse
import copy
import fcntl
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import socket
import subprocess
import sys
import uuid

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent
sys.path.insert(0, str(ROOT / 'deploy'))
from check_mcp_relay_override import BAKED_PATH, EXPECTED_BLOCKED, override_file_errors, static_errors

REGISTRY = 'ghcr.io/stickland1101/'
REPOS = dict(control='bridge-control', relay='bridge-relay', executor='bridge-executor', colab='colab-lab')
RELAY_ENV = Path('/home/collin/.config/bridge/relay.env')
RELAY_REPLACES_LABEL = 'org.stickland.bridge.relay-previous'  # canonical guard's ownership marker
RELAY_STATE_UNKNOWN = 75  # canonical guard's indeterminate-mutation exit status
BRANCH = 'refs/heads/feat/second-deploy-gpt62sol-20261216'
SHA = r'[a-f0-9]{40}'
CONTROL_ORDER = ('mcp-relay', 'mcp-bridge', 'dash', 'dash-tasks', 'ui-proxy', 'executor-link',
                 'transcript-sync', 'a2a-server', 'cred-broker', 'cred-lease')


class Blocked(Exception):
    pass


class Indeterminate(Blocked):
    """The Docker daemon may still be applying a timed-out operation."""


def require(ok, why):
    if not ok:
        raise Blocked(why)


def run(*argv, extra_env=None, timeout=120, check=True, stdin=None):
    # Ignore ambient Compose/project/image overrides and the relay guard's test shims.
    env = {k: v for k, v in os.environ.items()
           if not k.startswith(('COMPOSE_', 'RELAY_SPEC_GUARD_')) and k != 'DOCKER_DEFAULT_PLATFORM'}
    env.update(extra_env or {})
    cmd = [str(a) for a in argv]
    label = f'{Path(cmd[0]).name} {Path(cmd[1]).name}'
    try:
        p = subprocess.run(cmd, cwd=ROOT, env=env, timeout=timeout, capture_output=True, input=stdin)
    except subprocess.TimeoutExpired:
        raise Indeterminate(f'{label} timed out after {timeout}s; inspect before retrying') from None
    if check and p.returncode:
        # Compose output can include interpolated secrets. Do not print it.
        raise Blocked(f'{label} failed (exit {p.returncode})')
    return p


def text(*argv, **kwargs):
    return run(*argv, **kwargs).stdout.decode().strip()


def read_json(path):
    return json.loads(path.read_bytes())


def write_json(path, value):
    tmp = path.with_suffix('.tmp')
    with tmp.open('w') as fh:
        json.dump(value, fh, indent=2)
        fh.write('\n')
        fh.flush()
        os.fsync(fh.fileno())
    tmp.replace(path)
    fd = os.open(path.parent, os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def git_revision():
    require(run('git', 'diff', '--quiet', 'HEAD', '--', check=False).returncode == 0,
            'bridge checkout has tracked changes')
    return text('git', 'rev-parse', 'HEAD')


def github_head(checkout, repo, ref):
    git = ('git', '-C', checkout)
    path = f'stickland1101/{repo}.git'
    url = text(*git, 'remote', 'get-url', 'origin')
    require(url in (f'https://github.com/{path}', f'git@github.com:{path}',
                    f'https://code.stickland.top/v1/cred/v1/git/git/github/{path}'),
            f'{repo}: origin must be the exact GitHub repository (direct or approved credential relay)')
    parts = text(*git, 'ls-remote', '--exit-code', 'origin', ref,
                 extra_env={'GIT_TERMINAL_PROMPT': '0'}).split()
    require(len(parts) == 2 and parts[1] == ref and re.fullmatch(SHA, parts[0]),
            f'{repo}: no unambiguous GitHub ref readback')
    return parts[0]


def verify_manifest(cfg, revision):
    for key in ('bridge_revision', 'colab_revision', 'colab_fix_revision'):
        require(re.fullmatch(SHA, cfg[key]), f'{key}: need a full Git SHA')
    require(cfg['bridge_revision'] == revision, 'checkout does not match bridge_revision')
    for key in ('bridge_cnb_run', 'colab_cnb_run'):
        require(cfg[key].startswith('https://cnb.cool/') and len(cfg[key]) > len('https://cnb.cool/'),
                f'{key}: need the reviewed successful CNB run URL')
    require(not cfg['colab_revision'].startswith('6b1c968'), 'first-deploy Colab image is not a candidate')
    require(re.fullmatch(r'[a-zA-Z0-9][a-zA-Z0-9_.-]{0,47}', cfg['colab_service']),
            'identify the existing Colab Compose service in colab_service')
    cmd = cfg['colab_smoke']
    require(isinstance(cmd, list) and cmd and all(isinstance(x, str) and x for x in cmd)
            and cmd[0].startswith('/'), 'colab_smoke: review the image-local absolute entrypoint + argv')
    refs = cfg['images']
    require(set(refs) == set(REPOS), 'manifest must name all four images')
    for role, repo in REPOS.items():
        require(re.fullmatch(re.escape(REGISTRY + repo) + r'@sha256:[a-f0-9]{64}', refs[role]),
                f'{role}: need the expected GHCR repository pinned by digest (not tag)')


def image_info(ref):
    return json.loads(text('docker', 'image', 'inspect', ref))[0]


def verify_images(cfg):
    ids = {}
    for role, ref in cfg['images'].items():
        doc = image_info(ref)
        repo = 'colab-lab' if role == 'colab' else 'bridge'
        revision = cfg['colab_revision' if role == 'colab' else 'bridge_revision']
        labels = doc['Config'].get('Labels') or {}
        require(ref in (doc.get('RepoDigests') or []), f'{role}: pulled RepoDigests does not match')
        require(labels.get('org.opencontainers.image.revision') == revision,
                f'{role}: image revision does not match GitHub commit')
        require(labels.get('org.opencontainers.image.source') == f'https://github.com/stickland1101/{repo}',
                f'{role}: wrong OCI source label')
        ids[role] = doc['Id']
    return ids


def room(docker_root, gib):
    require(shutil.disk_usage(docker_root).free >= gib * (1 << 30), f'Docker disk needs {gib} GiB free')
    available = next(line.split()[1] for line in Path('/proc/meminfo').read_text().splitlines()
                     if line.startswith('MemAvailable:'))
    require(int(available) >= 512 * 1024, 'less than 512 MiB MemAvailable; defer the window')


def inspect(name, optional=False):
    p = run('docker', 'container', 'inspect', name, check=False)
    if p.returncode and optional and b'no such container' in p.stderr.lower():
        return None
    require(p.returncode == 0, f'cannot inspect container {name}')
    return json.loads(p.stdout)[0]


def compose(bundle, file, *args, **kwargs):
    return text('docker', 'compose', '--project-directory', bundle, '--env-file', '/dev/null',
                '--profile', '*', '-f', bundle / file, *args, **kwargs)


def compose_write(bundle, filename, spec):
    # Compose v2 config already escapes literal dollars as $$. Re-escaping
    # them changes the live environment/commands (and the service hash).
    # Refuse hand-rendered/unsupported models rather than guessing which
    # strings Compose would expand. Compose interpolates values, not keys.
    def validate(item):
        if isinstance(item, str):
            require('$' not in item.replace('$$', ''),
                    f'{filename}: use Compose config --format json with escaped dollars')
        elif isinstance(item, list):
            for value in item:
                validate(value)
        elif isinstance(item, dict):
            require(not any('$' in k for k in item), f'{filename}: cannot replay dollar signs in Compose keys')
            for value in item.values():
                validate(value)
    validate(spec)
    write_json(bundle / filename, spec)


def service_container(bundle, file, service, *, optional=False):
    ids = compose(bundle, file, 'ps', '-a', '-q', service).splitlines()
    if optional and not ids:
        return None
    require(len(ids) == 1, f'{service}: need exactly one Compose container')
    doc = inspect(ids[0])
    require(doc.get('Name') != '/bridge-relay', 'canonical bridge-relay is never a Compose target')
    labels = doc['Config'].get('Labels') or {}
    require(labels.get('com.docker.compose.service') == service
            and labels.get('com.docker.compose.oneoff', '').lower() == 'false',
            f'{service}: not a regular Compose service container')
    return doc


def running_service(bundle, file, service, *, healthy=False):
    doc = service_container(bundle, file, service)
    require(doc['State']['Running'], f'{service}: container is not running')
    if healthy:
        require(doc['State'].get('Health', {}).get('Status') == 'healthy',
                f'{service}: no passing live Docker healthcheck')
    return doc


def bind_paths(service):
    env = service.get('environment') or {}
    require(not service.get('env_file') and not service.get('label_file')
            and isinstance(env, dict) and all(value is not None for value in env.values()),
            'render service env and labels before capturing rollback JSON')
    for mount in service.get('volumes', []):
        if mount['type'] == 'bind':
            # Compose's saved JSON doubles literal dollars; stat the real path.
            path = Path(mount['source'].replace('$$', '$'))
            require(path.is_absolute() and path.exists(), 'rendered bind sources must exist and be absolute')
            mount.setdefault('bind', {})['create_host_path'] = False


def verify_mcp_service(service, override):
    env = service['environment']
    require(env.get('CODEG_MCP_BIN') == BAKED_PATH and service.get('pid') == 'host'
            and service.get('entrypoint') == ['python3', '/usr/local/bin/codeg-mcp-relay']
            and env.get('CODEG_MCP_RELAY_BLOCKED_TOOLS') == ','.join(EXPECTED_BLOCKED)
            and not env.get('CODEG_MCP_RELAY_SKIP_AGGREGATOR_CHECK'), 'candidate MCP startup contract changed')
    volumes = service['volumes']
    mounts = [m for m in volumes
              if m['target'] == BAKED_PATH or PurePosixPath(m['target']) in PurePosixPath(BAKED_PATH).parents]
    require(len(mounts) == 1 and mounts[0]['target'] == BAKED_PATH
            and mounts[0].get('read_only') is True and mounts[0]['type'] == 'bind'
            and mounts[0]['source'].replace('$$', '$') == str(override),
            'candidate mcp-relay must keep the verified single-file read-only override')
    for path, ro in (('/tmp', False), ('/usr/local/bin/codeg-mcp', True), ('/home/collin/bridge', False)):
        binds = [m for m in volumes if m['target'] == path]
        require(len(binds) == 1 and binds[0]['type'] == 'bind' and binds[0]['source'] == path
                and binds[0].get('read_only', False) == ro, f'candidate mcp-relay lost required {path} bind')


def named_mounts(service):
    mounts = [m for m in service.get('volumes', []) if m['type'] == 'volume']
    require(all(m.get('source') for m in mounts) and not service.get('volumes_from'),
            'anonymous or inherited volumes require a keeper-reviewed plan')
    return {m['target']: m for m in mounts}


def verify_compose_service(group, name, old, new, live):
    for spec in (old, new):
        svc = spec['services'][name]
        require(svc.get('scale', 1) == 1 and (svc.get('deploy') or {}).get('replicas', 1) == 1,
                f'{group}/{name}: only single-replica service definitions are supported')
    before, after = (spec['services'][name] for spec in (old, new))
    old_name = before.get('container_name')
    require(old_name != 'bridge-relay' and old_name == after.get('container_name'),
            f'{group}/{name}: cannot change container name or use canonical bridge-relay')
    require((before.get('network_mode'), before.get('networks')) ==
            (after.get('network_mode'), after.get('networks')), f'{group}/{name}: network attachment would change')
    volumes = named_mounts(before)
    require(volumes == named_mounts(after), f'{group}/{name}: named volume attachment would change')
    expected = {dst: old['volumes'][m['source']]['name'].replace('$$', '$') for dst, m in volumes.items()}
    actual = {m['Destination']: m['Name'] for m in live.get('Mounts', []) if m['Type'] == 'volume'}
    require(actual == expected, f'{group}/{name}: live volume names differ from the saved Compose spec')


def prepare_compose(bundle, group, old, new, services, ref, token):
    require(re.fullmatch(r'[a-z0-9][a-z0-9_-]*', old['name']) and old['name'] == new['name'],
            f'{group}: invalid or changed Compose project name')
    for key in ('networks', 'volumes'):
        require(old.get(key, {}) == new.get(key, {}), f'{group}: existing Compose {key} cannot change')
    compose_write(bundle, f'{group}.current.json', old)
    records = {}
    for service in services:
        require(service in old['services'] and service in new['services'], f'{group}: missing {service}')
        doc = running_service(bundle, f'{group}.current.json', service)
        labels = doc['Config'].get('Labels') or {}
        hashes = compose(bundle, f'{group}.current.json', 'config', '--hash', service).split()
        require(labels.get('com.docker.compose.project') == old['name']
                and len(hashes) == 2 and hashes[0] == service and re.fullmatch(r'[a-f0-9]{64}', hashes[1])
                and labels.get('com.docker.compose.config-hash') == hashes[1],
                f'{group}/{service}: running configuration does not match rollback input')
        verify_compose_service(group, service, old, new, doc)
        health = new['services'][service].get('healthcheck') or {}
        test = health.get('test') or (image_info(ref)['Config'].get('Healthcheck') or {}).get('Test')
        require(not health.get('disable') and test and test[0] != 'NONE',
                f'{group}/{service}: no candidate Docker healthcheck')
        tag = f'bridge-second-deploy-rollback:{token}-{group}-{service.lower()}'
        write_json(bundle / f'{group}.{service}.inspect.json', doc)
        run('docker', 'image', 'tag', doc['Image'], tag)
        records[service] = dict(id=doc['Id'], image_id=doc['Image'], rollback_image=tag)
        for spec, image in ((old, tag), (new, ref)):
            svc = spec['services'][service]
            bind_paths(svc)
            svc.pop('build', None)
            svc.update(image=image, pull_policy='never')
    for stage, spec in (('new', new), ('old', old)):
        if group == 'control':
            spec['services'].pop('relay', None)
        file = f'{group}.{stage}.json'
        compose_write(bundle, file, spec)
        compose(bundle, file, 'config', '--quiet')
    return records


def relay_guard(bundle, ref, mode, *args):
    proc = run(sys.executable, ROOT / 'deploy/relay-spec-guard.py', mode,
               '--evidence-dir', bundle, *args, extra_env={'BRIDGE_RELAY_IMAGE': ref}, timeout=420, check=False)
    if proc.returncode:
        log = bundle / f'relay-{mode}-{uuid.uuid4().hex[:8]}.log'
        try:
            log.write_bytes(proc.stdout + b'\n' + proc.stderr)
            detail = f'see {log}'
        except OSError:
            detail = 'could not write private relay log'
        if proc.returncode == RELAY_STATE_UNKNOWN:
            raise Indeterminate(f'relay {mode} state unknown; {detail}')
        raise Blocked(f'relay {mode} failed (exit {proc.returncode}); {detail}')
    print(proc.stdout.decode().strip(), flush=True)


def smoke(bundle, cfg, override, docker_root):
    refs = cfg['images']
    for file, env in (
            ('smoke-test.sh', {'RELAY_IMAGE': refs['relay'], 'EXECUTOR_IMAGE': refs['executor']}),
            ('smoke-test-control-cred.sh', {'CONTROL_IMAGE': refs['control']})):
        room(docker_root, 2)
        print(text('bash', HERE / file, extra_env=env, timeout=240), flush=True)
    isolated = ['docker', 'run', '--rm', '--pull=never', '--network=none', '--memory=256m',
                '--read-only', '--tmpfs', '/tmp:rw,size=32m', '--pids-limit=64', '--cap-drop=ALL']
    room(docker_root, 2)
    baked = text(*isolated, '--user', '1000:1000', '--entrypoint', 'sha256sum', refs['control'], BAKED_PATH)
    require(baked.split() and baked.split()[0] == digest(override),
            'baked and mounted aggregator digests differ')
    room(docker_root, 2)
    print(text(*isolated, '-i', '--user', '1000:1000', '--entrypoint', 'python3',
               '--tmpfs', '/home/collin:rw,uid=1000,gid=1000,size=16m',
               '--mount', f'type=bind,src={override},dst={BAKED_PATH},readonly',
               '-e', 'PYTHONDONTWRITEBYTECODE=1', refs['control'], '-',
               stdin=(HERE / 'smoke-mcp-lane-notify.py').read_bytes(), timeout=45), flush=True)
    entrypoint, *argv = cfg['colab_smoke']
    room(docker_root, 2)
    text(*isolated, '--entrypoint', entrypoint, refs['colab'], *argv, timeout=60)
    print('COLAB-ISOLATED-SMOKE-OK (not a new-lease test)', flush=True)
    room(docker_root, 2)
    relay_guard(bundle, refs['relay'], 'smoke')


def backup_config(bundle, paths):
    saved = {}
    for i, path in enumerate(dict.fromkeys(paths)):
        require(path.is_file() and path.stat().st_size <= 16 << 20,
                f'need a readable, small regular config file: {path}')
        data = path.read_bytes()
        dest = bundle / f'config-{i:02d}.backup'
        dest.write_bytes(data)
        saved[str(path)] = {'file': dest.name, 'sha256': hashlib.sha256(data).hexdigest()}
    cron = run('crontab', '-l', extra_env={'LC_ALL': 'C'}, check=False)
    require(cron.returncode == 0 or (cron.returncode == 1 and cron.stderr.startswith(b'no crontab for ')),
            'could not snapshot invoking user crontab')
    (bundle / 'crontab.current').write_bytes(cron.stdout if cron.returncode == 0 else b'')
    (bundle / 'crontab.status').write_text('present\n' if cron.returncode == 0 else 'absent\n')
    return saved


def preflight(args, bundle, daemon, docker_root):
    require(all((args.manifest, args.colab_checkout, args.control_env, args.current_control,
                 args.current_colab, args.control_services)), 'preflight is missing required inputs')
    cfg = read_json(args.manifest)
    verify_manifest(cfg, git_revision())
    require(github_head(ROOT, 'bridge', BRANCH) == cfg['bridge_revision'],
            'GitHub second-deploy branch no longer matches this candidate')
    colab_main = github_head(args.colab_checkout, 'colab-lab', 'refs/heads/main')
    check = static_errors()
    require(not check, '; '.join(check))
    for older, newer in ((cfg['colab_fix_revision'], cfg['colab_revision']),
                         (cfg['colab_revision'], colab_main)):
        require(run('git', '-C', args.colab_checkout, 'merge-base', '--is-ancestor', older, newer,
                    check=False).returncode == 0, 'Colab candidate must include the verified fix from origin/main')
    require(RELAY_ENV.is_file() and RELAY_ENV.stat().st_size > 0, f'missing real {RELAY_ENV}')
    selected = set(args.control_services)
    require({'dash', 'mcp-relay'} <= selected <= set(CONTROL_ORDER),
            'select existing control services including dash and mcp-relay; relay is never Compose')
    services = [s for s in CONTROL_ORDER if s in selected]
    old_control = read_json(args.current_control)
    colab = read_json(args.current_colab)
    require(old_control['name'] != colab['name'], 'Compose projects must be distinct')
    old_relay = inspect('bridge-relay')
    require(old_relay['State']['Running'] and not any(k.startswith('com.docker.compose.')
            for k in (old_relay['Config'].get('Labels') or {})),
            'unsupported topology: expected a running docker-run bridge-relay')
    room(docker_root, 4)
    refs = cfg['images']
    for ref in refs.values():
        room(docker_root, 2)
        text('docker', 'pull', ref, timeout=900)
    room(docker_root, 2)
    ids = verify_images(cfg)
    token = uuid.uuid4().hex[:12]
    # A versioned copy avoids altering the incumbent bind-mounted inode/path.
    override = bundle / 'deploy-overrides/codeg-mcp-workspace.py'
    override.parent.mkdir(mode=0o755)
    shutil.copyfile(ROOT / 'deploy/codeg-mcp-workspace.py', override)
    override.chmod(0o755)
    require(not (errors := override_file_errors(override)), '; '.join(errors))
    config_paths = [RELAY_ENV, args.control_env, *args.track_config]
    if args.control_site:
        config_paths.append(args.control_site)
    saved = backup_config(bundle, config_paths)
    write_json(bundle / 'relay.inspect.json', old_relay)
    smoke(bundle, cfg, override, docker_root)
    stack = ['-f', HERE / 'compose.control.yml']
    if args.control_site:
        stack += ['-f', args.control_site]
    stack += ['-f', HERE / 'compose.second-deploy.yml']
    new_control = json.loads(text('docker', 'compose', '-p', old_control['name'],
                                  '--env-file', args.control_env, '--profile', '*', *stack,
                                  'config', '--format', 'json', extra_env={
                                      'BRIDGE_CONTROL_IMAGE': refs['control'],
                                      'BRIDGE_SECOND_DEPLOY_MCP_OVERRIDE': str(override)}))
    verify_mcp_service(new_control['services']['mcp-relay'], override)
    new_colab = read_json(args.candidate_colab) if args.candidate_colab else copy.deepcopy(colab)
    records = {'control': prepare_compose(bundle, 'control', old_control,
                                          new_control, services, refs['control'], token),
               'colab': prepare_compose(bundle, 'colab', colab, new_colab,
                                        [cfg['colab_service']], refs['colab'], token)}
    files = {p.name: digest(p) for p in bundle.iterdir() if p.is_file()}
    state = dict(daemon=daemon, cfg=cfg, colab_main=colab_main, image_ids=ids,
                 records=records, control_services=services, relay_id=old_relay['Id'],
                 previous=f'bridge-relay-previous-{token}', configs=saved,
                 files=files, stage='ready', touched=[])
    write_json(bundle / 'receipt.json', state)
    print(f'SECOND-DEPLOY-PREFLIGHT-OK {bundle / "receipt.json"}', flush=True)


def up(bundle, group, version, service):
    compose(bundle, f'{group}.{version}.json', 'up', '-d', '--no-deps', '--no-build',
            '--pull', 'never', '--force-recreate', '--wait', '--wait-timeout', '90', service)


def restore_relay(state):
    current = inspect('bridge-relay', optional=True)
    if current is not None and current['Id'] == state['relay_id']:
        if current['State']['Running']:
            return
        text('docker', 'start', current['Id'])
    else:
        saved = inspect(state['previous'])
        require(saved['Id'] == state['relay_id'], 'preserved relay ID mismatch; recover manually')
        if current is not None:
            labels = current['Config'].get('Labels') or {}
            require(current['Image'] == state['image_ids']['relay']
                    and labels.get(RELAY_REPLACES_LABEL) == state['previous'],
                    'unexpected relay; refusing to remove it')
            text('docker', 'rm', '-f', current['Id'])
        text('docker', 'rename', saved['Id'], 'bridge-relay')
        text('docker', 'start', saved['Id'])
    restored = inspect('bridge-relay')
    require(restored['Id'] == state['relay_id'] and restored['State']['Running'],
            'original relay was not restored')


def rollback(bundle, state):
    require(state['touched'], 'nothing to roll back')
    failures = []
    for group, service in reversed(state['touched']):
        try:
            if group == 'relay':
                restore_relay(state)
            else:
                rec = state['records'][group][service]
                require(image_info(rec['rollback_image'])['Id'] == rec['image_id'],
                        f'{service}: previous image tag lost or changed')
                file = f'{group}.old.json'
                current = service_container(bundle, file, service, optional=True)
                if current is not None:
                    require(current['Image'] in (rec['image_id'], state['image_ids'][group]),
                            f'{service}: unexpected image; refusing to replace current container')
                    if current['Id'] == rec['id'] and current['State']['Running']:
                        continue  # The failed operation never replaced this service.
                up(bundle, group, 'old', service)
                require(running_service(bundle, file, service)['Image'] == rec['image_id'],
                        f'{service}: did not restore previous image')
        except Indeterminate:
            raise  # Do not concurrently touch services while Docker's state is unknown.
        except (Blocked, OSError, KeyError, ValueError, TypeError) as e:
            failures.append(f'{service}: {e}')
    require(not failures, 'ROLLBACK INCOMPLETE: ' + '; '.join(failures))
    state.update(stage='rolled_back', touched=[])
    write_json(bundle / 'receipt.json', state)
    print('SECOND-DEPLOY-ROLLBACK-OK (recheck live health and feature config)', flush=True)


def switch(args, bundle, state, docker_root):
    require(args.drained and state['stage'] == 'ready' and not state['touched'],
            'switch requires a fresh preflight receipt and explicit --drained acknowledgement')
    require(all(digest(Path(path)) == rec['sha256'] for path, rec in state['configs'].items()),
            'tracked site configuration changed; rerun preflight')
    verify_manifest(state['cfg'], git_revision())
    require(verify_images(state['cfg']) == state['image_ids'], 'local image IDs changed')
    relay = inspect('bridge-relay')
    require(relay['Id'] == state['relay_id'] and relay['State']['Running'], 'relay changed; rerun preflight')
    require(inspect(state['previous'], optional=True) is None, 'reserved relay name already exists')
    for group, services in state['records'].items():
        for service, rec in services.items():
            require(running_service(bundle, f'{group}.old.json', service)['Id'] == rec['id'],
                    f'{service} changed; rerun preflight')
            require(image_info(rec['rollback_image'])['Id'] == rec['image_id'],
                    f'{service}: missing or changed rollback image')
    override = bundle / 'deploy-overrides/codeg-mcp-workspace.py'
    require(not (errors := override_file_errors(override)), '; '.join(errors))
    room(docker_root, 2)

    def journal(group, service):
        state['touched'].append([group, service])
        write_json(bundle / 'receipt.json', state)

    refs = state['cfg']['images']
    try:
        journal('relay', 'bridge-relay')
        relay_guard(bundle, refs['relay'], 'rebuild', '--previous', state['previous'],
                    '--expected-id', state['relay_id'])
        relay = inspect('bridge-relay')
        require(relay['State']['Running'] and relay['Image'] == state['image_ids']['relay']
                and (relay['Config'].get('Labels') or {}).get(RELAY_REPLACES_LABEL) == state['previous']
                and inspect(state['previous'])['Id'] == state['relay_id'],
                'relay replacement or preserved container does not match the receipt')
        for group, service in ([('control', name) for name in state['control_services']]
                               + [('colab', state['cfg']['colab_service'])]):
            room(docker_root, 2)
            journal(group, service)
            up(bundle, group, 'new', service)
            doc = running_service(bundle, f'{group}.new.json', service, healthy=True)
            require(doc['Image'] == state['image_ids'][group], f'{service} is on the wrong image')
            if service == 'mcp-relay':
                print(text(sys.executable, ROOT / 'deploy/check_mcp_relay_override.py', '--live',
                           '--override', override, '--container', doc['Id']), flush=True)
    except (Indeterminate, KeyboardInterrupt):
        print('CUTOVER STATE UNKNOWN: inspect the journal and Docker before rollback', file=sys.stderr, flush=True)
        raise
    except (Blocked, OSError, KeyError, ValueError, TypeError):
        print('CUTOVER FAILED: restoring journaled services', file=sys.stderr, flush=True)
        rollback(bundle, state)
        raise
    state['stage'] = 'switched'
    write_json(bundle / 'receipt.json', state)
    print('SECOND-DEPLOY-SWITCHED: post-cutover acceptance still required', flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('step', choices=('preflight', 'switch', 'rollback'))
    parser.add_argument('--host', required=True, help='explicit local deployment hostname')
    parser.add_argument('--bundle', type=Path, required=True, help='private rollback directory (new for preflight)')
    parser.add_argument('--manifest', type=Path)
    parser.add_argument('--colab-checkout', type=Path)
    parser.add_argument('--control-env', type=Path)
    parser.add_argument('--current-control', type=Path, help='current Compose config --format json')
    parser.add_argument('--current-colab', type=Path, help='current Compose config --format json')
    parser.add_argument('--candidate-colab', type=Path, help='optional reviewed same-project Colab config JSON')
    parser.add_argument('--control-site', type=Path, help='reviewed control Compose site overlay')
    parser.add_argument('--track-config', action='append', type=Path, default=[],
                        help='private small file to snapshot and check for drift (repeatable)')
    parser.add_argument('--control-services', nargs='+')
    parser.add_argument('--drained', action='store_true', help='keeper confirmed drain, backups, and launch ownership')
    args = parser.parse_args()
    os.umask(0o077)
    bundle = args.bundle.resolve()
    try:
        for key in ('manifest', 'colab_checkout', 'control_env', 'current_control',
                    'current_colab', 'candidate_colab', 'control_site'):
            if getattr(args, key) is not None:
                setattr(args, key, getattr(args, key).resolve(strict=True))
        args.track_config = [p.resolve(strict=True) for p in args.track_config]
        require(args.host == socket.gethostname(), '--host must identify this local Docker host')
        require(',' not in str(bundle) and '\n' not in str(bundle), 'bundle path is not safe for the Docker bind')
        require(not os.environ.get('DOCKER_CONTEXT') and not os.environ.get('DOCKER_HOST')
                and text('docker', 'context', 'show') == 'default', 'use the default local Docker context')
        daemon, docker_root = text('docker', 'info', '--format', '{{.ID}}\t{{.DockerRootDir}}').split('\t')
        # Serializes operations even if an operator chooses a different bundle.
        lock = Path.home() / '.bridge-second-deploy.lock'
        with lock.open('a') as fd:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            if args.step == 'preflight':
                # Docker must be able to read the durable bind source. Snapshot
                # secrets stay inside this private 0700 directory.
                bundle.mkdir(mode=0o700)
                preflight(args, bundle, daemon, docker_root)
            else:
                require(bundle.stat().st_uid == os.getuid() and bundle.stat().st_mode & 0o077 == 0,
                        'bundle must be owned by this user with no group/other permissions')
                state = read_json(bundle / 'receipt.json')
                require(state['daemon'] == daemon, 'receipt is from a different Docker daemon')
                require(all(digest(bundle / f) == sha for f, sha in state['files'].items()),
                        'saved Compose configurations changed; recover from reviewed backups')
                if args.step == 'switch':
                    switch(args, bundle, state, docker_root)
                else:
                    rollback(bundle, state)
    except KeyboardInterrupt:
        print('INTERRUPTED: inspect receipt and live service state before retrying', file=sys.stderr)
        return 130
    except (Blocked, OSError, KeyError, ValueError, TypeError) as e:
        print(f'BLOCKED: {type(e).__name__}: {e}', file=sys.stderr)
        return 2
    return 0


if __name__ == '__main__':
    sys.exit(main())

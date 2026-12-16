#!/usr/bin/env python3
"""Second-deploy regression tests. No daemon, real keys, or remote changes.

Set SECOND_DEPLOY_TEST_COMPOSE to the path of a Compose v2 executable to
add a daemon-free config round-trip against the real Compose parser.
"""
import contextlib
import copy
import importlib.util
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
from types import SimpleNamespace
import unittest
from unittest import mock


def load(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


HERE = Path(__file__).resolve().parent
sd = load('second_deploy', HERE / 'docker/second-deploy.py')
guard = load('relay_spec_guard', HERE / 'relay-spec-guard.py')
COMPOSE = os.environ.get('SECOND_DEPLOY_TEST_COMPOSE')


def manifest():
    return dict(bridge_revision='a' * 40, bridge_cnb_run='https://cnb.cool/bridge/run',
                colab_revision='b' * 40, colab_fix_revision='c' * 40,
                colab_cnb_run='https://cnb.cool/colab/run', colab_service='colab-lab',
                colab_smoke=['/bin/probe'], images={
                    role: sd.REGISTRY + repo + '@sha256:' + str(i) * 64
                    for i, (role, repo) in enumerate(sd.REPOS.items(), 1)})


class Fixture(unittest.TestCase):
    def setUp(self):
        root = tempfile.TemporaryDirectory(prefix='second-deploy-test-')
        self.addCleanup(root.cleanup)
        self.bundle = Path(root.name)
        self.cfg = manifest()
        self.ids = {role: 'sha256:' + str(i) * 64 for i, role in enumerate(sd.REPOS, 1)}

    def patch(self, module, name, **kwargs):
        manager = mock.patch.object(module, name, **kwargs)
        self.addCleanup(manager.stop)
        return manager.start()


class SecondDeployTest(Fixture):
    def test_manifest_requires_new_colab_and_pinned_expected_repositories(self):
        sd.verify_manifest(self.cfg, 'a' * 40)
        for mutate in (lambda c: c.update(colab_revision='6b1c968' + '0' * 33),
                       lambda c: c.update(bridge_revision='e' * 40),
                       lambda c: c.update(colab_smoke=['probe']),
                       lambda c: c['images'].update(relay=sd.REGISTRY + 'bridge-relay:latest'),
                       lambda c: c['images'].update(relay=c['images']['control'])):
            cfg = copy.deepcopy(self.cfg)
            mutate(cfg)
            with self.assertRaises(sd.Blocked):
                sd.verify_manifest(cfg, 'a' * 40)

    def test_local_image_must_match_digest_source_and_revision(self):
        docs = {ref: dict(Id=self.ids[role], RepoDigests=[ref], Config={'Labels': {
            'org.opencontainers.image.source': 'https://github.com/stickland1101/' +
                                               ('colab-lab' if role == 'colab' else 'bridge'),
            'org.opencontainers.image.revision': self.cfg['colab_revision' if role == 'colab' else 'bridge_revision'],
        }}) for role, ref in self.cfg['images'].items()}
        self.patch(sd, 'image_info', side_effect=docs.__getitem__)
        self.assertEqual(self.ids, sd.verify_images(self.cfg))
        control = self.cfg['images']['control']
        original = copy.deepcopy(docs[control])
        for target, key, value in ((None, 'RepoDigests', []),
                                   ('Labels', 'org.opencontainers.image.source', 'https://invalid.test/bridge'),
                                   ('Labels', 'org.opencontainers.image.revision', '0' * 40)):
            entry = docs[control] if target is None else docs[control]['Config'][target]
            entry[key] = value
            with self.subTest(key=key), self.assertRaises(sd.Blocked):
                sd.verify_images(self.cfg)
            docs[control] = copy.deepcopy(original)

    def test_failed_smoke_does_not_create_ready_receipt(self):
        manifest_file = self.bundle / 'candidate.json'
        manifest_file.write_text(json.dumps(self.cfg))
        control, colab, relay_env = (self.bundle / file for file in ('control.json', 'colab.json', 'relay.env'))
        control.write_text('{"name":"current-control"}')
        colab.write_text('{"name":"current-colab"}')
        relay_env.write_text('FIXTURE=yes\n')
        args = SimpleNamespace(manifest=manifest_file, colab_checkout=self.bundle, control_env=control,
                               current_control=control, current_colab=colab,
                               control_services=['mcp-relay', 'dash'], track_config=[], control_site=None)
        self.patch(sd, 'git_revision', return_value='a' * 40)
        self.patch(sd, 'github_head', side_effect=['a' * 40, 'd' * 40])
        self.patch(sd, 'static_errors', return_value=[])
        self.patch(sd, 'RELAY_ENV', new=relay_env)
        commands = self.patch(sd, 'run', return_value=subprocess.CompletedProcess([], 0, b'', b''))
        self.patch(sd, 'room', return_value=None)
        self.patch(sd, 'inspect', return_value={'Id': 'a' * 64, 'State': {'Running': True}, 'Config': {}})
        self.patch(sd, 'verify_images', return_value=self.ids)
        self.patch(sd, 'smoke', side_effect=sd.Blocked('failed smoke fixture'))
        with self.assertRaisesRegex(sd.Blocked, 'failed smoke'):
            sd.preflight(args, self.bundle, 'daemon', self.bundle)
        self.assertFalse((self.bundle / 'receipt.json').exists())
        self.assertEqual(['git', 'git', 'docker', 'docker', 'docker', 'docker', 'crontab'],
                         [call.args[0] for call in commands.call_args_list])
        self.assertTrue(all(call.args[:2] == ('docker', 'pull') for call in commands.call_args_list[2:6]))

    def test_guard_mutation_timeout_surfaces_as_indeterminate(self):
        with mock.patch.object(guard.subprocess, 'run', side_effect=subprocess.TimeoutExpired('docker', 1)):
            with self.assertRaises(guard.DockerStateUnknown):
                guard.run([guard.DOCKER, 'rename', 'old', 'saved'], timeout=1)
        self.assertEqual(guard.STATE_UNKNOWN, sd.RELAY_STATE_UNKNOWN)
        proc = subprocess.CompletedProcess([], sd.RELAY_STATE_UNKNOWN, b'', b'fixture timeout')
        with mock.patch.object(sd, 'run', return_value=proc):
            with self.assertRaises(sd.Indeterminate):
                sd.relay_guard(self.bundle, self.cfg['images']['relay'], 'rebuild')
        self.assertEqual(1, len(list(self.bundle.glob('relay-rebuild-*.log'))))
        with mock.patch.object(sd, 'run', return_value=proc), \
                mock.patch.object(Path, 'write_bytes', side_effect=OSError('disk full')):
            with self.assertRaises(sd.Indeterminate):
                sd.relay_guard(self.bundle, self.cfg['images']['relay'], 'rebuild')

    def test_compose_write_does_not_reescape_and_rejects_unrendered_needles(self):
        spec = {'services': {'dash': {'command': ['echo', '$$HOME']}}}
        sd.compose_write(self.bundle, 'fixture.json', spec)
        self.assertEqual(spec, sd.read_json(self.bundle / 'fixture.json'))
        for bad in ({'env': '$HOME'}, {'$$NAME': 'x'}):
            with self.assertRaises(sd.Blocked):
                sd.compose_write(self.bundle, 'fixture.json', bad)


class CutoverTest(Fixture):
    # Exercise the actual journal/rollback logic, with Docker reads and
    # mutations modeled in memory. Each fake mutation checks the receipt first.
    def setup_incumbents(self, failure):
        self.events = []
        self.relay = {'Id': 'e' * 64, 'State': {'Running': True}, 'Config': {}}
        self.preserved = None
        old = lambda name: {'Id': 'old-' + name, 'Image': 'sha256:old-' + name, 'State': {'Running': True}}
        self.live = {name: old(name) for name in ('mcp-relay', 'dash', 'colab-lab')}
        self.state = dict(stage='ready', touched=[], cfg=self.cfg, image_ids=self.ids, configs={},
                          relay_id=self.relay['Id'], previous='bridge-relay-previous-0123456789ab',
                          control_services=['mcp-relay', 'dash'], records={
                              group: {name: dict(id=self.live[name]['Id'], image_id=self.live[name]['Image'],
                                                 rollback_image='rollback-' + name) for name in names}
                              for group, names in [('control', ['mcp-relay', 'dash']), ('colab', ['colab-lab'])]})
        self.patch(sd, 'git_revision', return_value='a' * 40)
        self.patch(sd, 'verify_images', return_value=self.ids)
        self.patch(sd, 'room', return_value=None)
        self.patch(sd, 'override_file_errors', return_value=[])
        self.patch(sd, 'inspect', side_effect=lambda name, **_: self.relay if name == 'bridge-relay' else self.preserved)
        self.patch(sd, 'service_container', side_effect=lambda _bundle, _file, name, **_: self.live[name])
        self.patch(sd, 'image_info', side_effect=lambda tag: {'Id': old(tag.removeprefix('rollback-'))['Image']})

        def replace(_bundle, _ref, mode, *cli):
            self.assertEqual(('rebuild', '--previous', self.state['previous'], '--expected-id', self.relay['Id']),
                             (mode, *cli))
            self.assertEqual(['relay', 'bridge-relay'], sd.read_json(self.bundle / 'receipt.json')['touched'][-1])
            self.preserved = dict(self.relay, State={'Running': False})
            self.relay = dict(self.relay, Id='f' * 64, Image=self.ids['relay'], Config={
                'Labels': {sd.RELAY_REPLACES_LABEL: self.state['previous']}})
            self.events.append(('new', 'bridge-relay'))

        def up(_bundle, group, version, name):
            self.assertIn([group, name], sd.read_json(self.bundle / 'receipt.json')['touched'])
            self.events.append((version, name))
            if version == 'new':
                self.live[name] = {'Id': 'new-' + name, 'Image': self.ids[group],
                                   'State': {'Running': True, 'Health': {'Status': 'healthy'}}}
                if name == 'dash' and failure:
                    raise failure('dash failure fixture')
            else:
                self.live[name] = old(name)

        def text(*args, **_):
            if args[0] != 'docker':
                self.assertIn('--live', args)
                return 'mcp override fixture OK'
            if args[1] == 'rm':
                self.assertEqual(('-f', self.relay['Id']), args[2:])
                self.relay = None
            elif args[1] == 'rename':
                self.assertEqual((self.preserved['Id'], 'bridge-relay'), args[2:])
                self.relay, self.preserved = self.preserved, None
            elif args[1] == 'start':
                self.assertEqual((self.relay['Id'],), args[2:])
                self.relay['State']['Running'] = True
                self.events.append(('old', 'bridge-relay'))
            else:
                self.fail(f'unexpected Docker command: {args}')

        self.patch(sd, 'relay_guard', side_effect=replace)
        self.patch(sd, 'up', side_effect=up)
        self.patch(sd, 'text', side_effect=text)

    def test_no_switch_without_drain_confirmation(self):
        self.setup_incumbents(None)
        with self.assertRaisesRegex(sd.Blocked, '--drained'):
            sd.switch(SimpleNamespace(drained=False), self.bundle, self.state, self.bundle)
        self.assertFalse(self.events)

    def test_success_then_explicit_rollback(self):
        self.setup_incumbents(None)
        with contextlib.redirect_stdout(io.StringIO()):
            sd.switch(SimpleNamespace(drained=True), self.bundle, self.state, self.bundle)
            self.assertEqual('switched', sd.read_json(self.bundle / 'receipt.json')['stage'])
            sd.rollback(self.bundle, self.state)
        ordered = ['bridge-relay', 'mcp-relay', 'dash', 'colab-lab']
        self.assertEqual([('new', name) for name in ordered] + [('old', name) for name in reversed(ordered)],
                         self.events)
        self.assertEqual('rolled_back', sd.read_json(self.bundle / 'receipt.json')['stage'])

    def test_handled_failure_rolls_back_only_journaled_services_in_reverse(self):
        self.setup_incumbents(sd.Blocked)
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaisesRegex(sd.Blocked, 'dash failure'):
                sd.switch(SimpleNamespace(drained=True), self.bundle, self.state, self.bundle)
        ordered = ['bridge-relay', 'mcp-relay', 'dash']
        self.assertEqual([('new', n) for n in ordered] + [('old', n) for n in reversed(ordered)], self.events)
        self.assertEqual([], sd.read_json(self.bundle / 'receipt.json')['touched'])

    def test_indeterminate_docker_operation_leaves_recovery_journal(self):
        self.setup_incumbents(sd.Indeterminate)
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(sd.Indeterminate):
                sd.switch(SimpleNamespace(drained=True), self.bundle, self.state, self.bundle)
        self.assertEqual([('new', 'bridge-relay'), ('new', 'mcp-relay'), ('new', 'dash')], self.events)
        self.assertEqual(['control', 'dash'], sd.read_json(self.bundle / 'receipt.json')['touched'][-1])

    def test_rollback_refuses_to_remove_unexpected_relay_with_matching_image(self):
        self.setup_incumbents(None)
        sd.write_json(self.bundle / 'receipt.json', dict(self.state, touched=[['relay', 'bridge-relay']]))
        with contextlib.redirect_stdout(io.StringIO()):
            sd.relay_guard(self.bundle, None, 'rebuild', '--previous', self.state['previous'],
                           '--expected-id', self.relay['Id'])
        self.relay['Config']['Labels'] = {}
        with self.assertRaisesRegex(sd.Blocked, 'unexpected relay'):
            sd.restore_relay(self.state)
        self.assertEqual([('new', 'bridge-relay')], self.events)


@unittest.skipUnless(COMPOSE, 'set SECOND_DEPLOY_TEST_COMPOSE for offline Compose config checks')
class ComposeRenderTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(prefix='second-deploy-compose-test-')
        self.addCleanup(tmp.cleanup)
        self.bundle = Path(tmp.name)

    def config(self, bundle, file, command, *args, overlays=(), extra_env=None):
        self.assertEqual('config', command)  # Never invoke a daemon operation.
        env = dict(PATH=os.environ['PATH'], HOME=str(bundle), **(extra_env or {}))
        files = [arg for path in (file, *overlays) for arg in ('-f', path)]
        return subprocess.check_output([COMPOSE, '--env-file', '/dev/null', '--project-directory', bundle,
                                        '--profile', '*', *files, command, *args],
                                       env=env, text=True, timeout=20).strip()

    def test_compose_hash_round_trip_keeps_shell_dollars_and_project_resources(self):
        site = self.bundle / 'site'
        site.mkdir()
        source = site / 'compose.yml'
        (site / 'data$').mkdir()
        source.write_text('''name: test-second-deploy
services:
  dash:
    image: fixture:old
    command: ["sh", "-c", "echo $$HOME"]
    environment: {FIXTURE: "value$$UNSET"}
    volumes: ["./data$$:/fixture:ro", "state:/state"]
    healthcheck: {test: ["CMD", "true"]}
  relay:
    image: fixture:relay
volumes:
  state: {}
''')
        original = json.loads(self.config(site, source, 'config', '--format', 'json'))
        svc, config_hash = self.config(site, source, 'config', '--hash', 'dash').split()
        self.assertEqual('dash', svc)
        name = original['name']
        doc = dict(Id='incumbent', Image='sha256:incumbent', Config={'Labels': {
            'com.docker.compose.project': name, 'com.docker.compose.config-hash': config_hash}},
            Mounts=[{'Type': 'volume', 'Destination': '/state', 'Name': f'{name}_state'}])

        def config(bundle, file, *argv, **kwargs):
            return self.config(bundle, bundle / file, *argv, **kwargs)
        with mock.patch.object(sd, 'compose', side_effect=config), \
                mock.patch.object(sd, 'running_service', return_value=doc), mock.patch.object(sd, 'run') as run:
            cfg = manifest()
            sd.prepare_compose(self.bundle, 'control', original, copy.deepcopy(original), ['dash'],
                               cfg['images']['control'], 'fixture')
            run.assert_called_once_with('docker', 'image', 'tag', doc['Image'],
                                        'bridge-second-deploy-rollback:fixture-control-dash')
        scaled = copy.deepcopy(original)
        scaled['services']['dash']['deploy'] = {'replicas': 2}
        with self.assertRaisesRegex(sd.Blocked, 'single-replica'):
            sd.verify_compose_service('control', 'dash', original, scaled, doc)
        with self.assertRaisesRegex(sd.Blocked, 'live volume names'):
            sd.verify_compose_service('control', 'dash', original, original, dict(doc, Mounts=[]))
        for stage in ('old', 'new'):
            replay = json.loads(self.config(self.bundle, self.bundle / f'control.{stage}.json',
                                            'config', '--format', 'json'))
            self.assertEqual({'dash'}, set(replay['services']))
            self.assertEqual(name, replay['name'])
            for resource in ('volumes', 'networks'):
                self.assertEqual(original[resource], replay[resource])
            dash = replay['services']['dash']
            self.assertEqual(['sh', '-c', 'echo $$HOME'], dash['command'])
            self.assertEqual('value$$UNSET', dash['environment']['FIXTURE'])
            self.assertEqual('never', dash['pull_policy'])
            mount = dash['volumes'][0]
            self.assertEqual(str(site / 'data$$'), mount['source'])
            self.assertTrue(mount['read_only'])
            self.assertFalse(mount['bind'].get('create_host_path'))

    def test_compose_config_replays_resolved_env_file_without_reading_it_again(self):
        source = self.bundle / 'compose.yml'
        envfile = self.bundle / 'fixture.env'
        envfile.write_text("FIXTURE='value$UNSET'\n")
        source.write_text('''services:
  dash:
    image: fixture:old
    env_file: fixture.env
''')
        model = json.loads(self.config(self.bundle, source, 'config', '--format', 'json'))
        envfile.unlink()
        sd.bind_paths(model['services']['dash'])
        sd.compose_write(self.bundle, 'replay.json', model)
        result = json.loads(self.config(self.bundle, self.bundle / 'replay.json', 'config', '--format', 'json'))
        self.assertEqual({'FIXTURE': 'value$$UNSET'}, result['services']['dash']['environment'])

    def test_real_mcp_override_render_rejects_parent_mount(self):
        override = self.bundle / 'deploy-overrides/codeg-mcp-workspace.py'
        override.parent.mkdir()
        shutil.copyfile(HERE / 'codeg-mcp-workspace.py', override)
        env = {'BRIDGE_SECOND_DEPLOY_MCP_OVERRIDE': str(override),
               'BRIDGE_CONTROL_IMAGE': manifest()['images']['control']}
        doc = json.loads(self.config(self.bundle, sd.HERE / 'compose.control.yml', 'config', '--format', 'json',
                                     overlays=(sd.HERE / 'compose.second-deploy.yml',), extra_env=env))
        mcp = doc['services']['mcp-relay']
        sd.verify_mcp_service(mcp, override)
        with self.assertRaisesRegex(sd.Blocked, 'startup contract'):
            sd.verify_mcp_service(dict(mcp, entrypoint=['/bin/true']), override)
        mcp['volumes'].append(dict(type='bind', source='/usr/local', target='/usr/local'))
        with self.assertRaisesRegex(sd.Blocked, 'single-file read-only override'):
            sd.verify_mcp_service(mcp, override)


if __name__ == '__main__':
    unittest.main()

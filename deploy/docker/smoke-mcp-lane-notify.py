#!/usr/bin/env python3
"""Run inside a network=none, tmpfs-only control candidate. Uses no real keys."""
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import time


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def main():
    home = Path('/home/collin')
    state = home / '.local/state/bridge'
    state.mkdir(parents=True)
    secret = secrets.token_hex(32)
    (state / 'secret').write_text(secret)
    env = dict(os.environ,
               HOME=str(home), CODEG_MCP_RELAY_LISTEN='127.0.0.1:18990',
               CODEG_MCP_RELAY_SECRET_FILE=str(state / 'secret'),
               CODEG_MCP_RELAY_LOG=str(state / 'relay.log'),
               CODEG_MCP_BIN='/usr/local/bin/codeg-mcp-workspace',
               CODEG_MCP_RELAY_BLOCKED_TOOLS='workspace_bash,workspace_sync,workspace_control_bash')
    with subprocess.Popen(['python3', '/usr/local/bin/codeg-mcp-relay'], env=env) as relay:
        try:
            conn = None
            for _ in range(25):
                require(relay.poll() is None, 'MCP relay refused startup')
                try:
                    conn = socket.create_connection(('127.0.0.1', 18990), timeout=5)
                    break
                except ConnectionRefusedError:
                    time.sleep(0.2)
            require(conn is not None, 'MCP relay did not listen')
            with conn, conn.makefile('rb') as replies:
                def send(msg):
                    conn.sendall((json.dumps(msg) + '\n').encode())

                def request(mid, method, params=None):
                    send(dict(jsonrpc='2.0', id=mid, method=method, params=params or {}))
                    reply = json.loads(replies.readline(1024 * 1024))
                    require(reply.get('id') == mid and 'result' in reply, f'MCP {method} failed')
                    return reply['result']

                # Deliberately no broker socket or host PID namespace. Check only
                # the aggregator's local lane_notify path, not native broker tools.
                send(dict(secret=secret, args=[
                    '--parent-connection-id', 'smoke', '--parent-pid', '1',
                    '--socket-path', '/tmp/codeg-delegation-second-deploy-smoke.sock',
                    '--token', 'unused-smoke-token',
                ]))
                request(1, 'initialize', dict(protocolVersion='2024-11-05',
                                              capabilities={}, clientInfo=dict(name='smoke', version='1')))
                send(dict(jsonrpc='2.0', method='notifications/initialized'))
                tools = {t['name'] for t in request(2, 'tools/list')['tools']}
                require('lane_notify' in tools, 'tools/list lost lane_notify')
                require(not (tools & {'workspace_bash', 'workspace_sync', 'workspace_control_bash'}),
                        'tools/list exposed blocked tools')
                args = dict(lane_id='second-deploy-smoke', kind='start', seq=1,
                            external_id='second-deploy-smoke', marker='SMOKE')
                for mid in (3, 4):
                    result = request(mid, 'tools/call', dict(name='lane_notify', arguments=args))
                    require(not result.get('isError'), 'lane_notify returned an error')
                    data = json.loads(result['content'][0]['text'])
                    require(data['ok'] and data['seq'] == 1 and data['dedup'] is (mid == 4),
                            'lane_notify seq/dedup mismatch')
                events = list((state / 'lane-inbox' / args['lane_id']).glob('1-start-*.json'))
                require(len(events) == 1 and json.loads(events[0].read_bytes())['marker'] == 'SMOKE',
                        'lane_notify did not persist exactly one event')
        finally:
            if relay.poll() is None:
                relay.terminate()
    print('MCP-LANE-NOTIFY-SMOKE-OK')


if __name__ == '__main__':
    main()

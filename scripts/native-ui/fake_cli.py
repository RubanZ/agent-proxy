#!/usr/bin/env python3
"""In-memory UI contract, no agents, network, services or system key store."""
import json
import pathlib
import sys

args = sys.argv[3:]
fixture = json.loads((pathlib.Path(__file__).parent.parent / 'fixtures/native-ui.json').read_text())
addon = fixture['addon']
state_file = pathlib.Path(sys.argv[2]) / 'fixture-state.json'
state = json.loads(state_file.read_text()) if state_file.exists() else {'installed': True, 'addon': addon}
command = args[:2]
result = {}
if args == ['status']:
    result = fixture['snapshot']
elif args == ['discover-agents']:
    result = fixture['discovered']
elif args == ['engine', 'status']:
    result = {'state': 'missing', 'version': '', 'message': 'Не установлено'}
elif command == ['addon', 'list']:
    result = [state['addon']] if state['installed'] else []
elif command in (['addon', 'install'], ['addon', 'update']):
    scenario = 'fileOnlyPreview' if any(a == '--ref=file-only' for a in args) else 'preview'
    result = dict(fixture[scenario])
    if args[1] == 'install':
        result.pop('previousCommit', None)
        result.pop('added', None)
        result.pop('removed', None)
        result.pop('files', None)
    state['preview'] = result
elif command == ['addon', 'confirm']:
    if args[3] != state['preview']['digest']:
        sys.exit(2)
    old = state['addon']
    state['addon'] = {k: v for k, v in state['preview'].items()
                      if k not in ('previousCommit', 'added', 'removed', 'files', 'risk', 'version', 'keys', 'warnings')}
    state['addon']['enabled'] = old['enabled'] if state['installed'] else False
    state['addon']['agents'] = old['agents'] if state['installed'] else ['claude', 'codex']
    state['addon']['projects'] = old.get('projects', []) if state['installed'] else []
    state['addon']['keysSet'] = old.get('keysSet', []) if state['installed'] else []
    state['addon']['missingKeys'] = old.get('missingKeys', []) if state['installed'] else [k['name'] for k in old['spec']['keys'] if k['required']]
    state['addon']['spec'] = dict(old['spec'], version='2.0')
    state['installed'] = True
    result = state['addon']
elif command == ['addon', 'enable']:
    state['addon']['enabled'] = True
    state['addon']['agents'] = next(a.split('=', 1)[1].split(',') for a in args if a.startswith('--agent='))
    state['addon']['projects'] = [a.split('=', 1)[1] for a in args if a.startswith('--project=')]
    result = state['addon']
elif command == ['addon', 'disable']:
    state['addon']['enabled'] = False
    result = state['addon']
elif command == ['addon', 'remove']:
    state['installed'] = False
    state['addon']['enabled'] = False
    state['addon']['keysSet'] = []
    state['addon']['missingKeys'] = [k['name'] for k in state['addon']['spec']['keys'] if k['required']]
elif args[:3] == ['addon', 'key', 'set']:
    # Consume without persisting or echoing even the synthetic value.
    sys.stdin.read()
    state['lastKeyArgument'] = args[4]
    state['lastKeyOperation'] = 'set'
    state['addon']['keysSet'] = [args[4]]
    state['addon']['missingKeys'] = []
elif args[:3] == ['addon', 'key', 'delete']:
    state['lastKeyArgument'] = args[4]
    state['lastKeyOperation'] = 'delete'
    state['addon']['keysSet'] = []
    state['addon']['missingKeys'] = [args[4]]
state_file.parent.mkdir(parents=True, exist_ok=True)
state_file.write_text(json.dumps(state))
if command != ['addon', 'remove'] and args[:3] not in (['addon', 'key', 'set'], ['addon', 'key', 'delete']):
    print(json.dumps(result))

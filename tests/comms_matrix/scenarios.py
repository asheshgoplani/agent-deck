"""Focused local comms scenarios using production commands and producer inputs.

Remote sibling routing and remote subagent/flap scenarios are not exercised by
this module. Generic remote matrix coverage does not substitute for those cases.
"""
from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
import shlex
from pathlib import Path
import subprocess
import time
import uuid

from runner import BINARY, Rig, check, write_json


def thread_id(identity):
    return '019a0000-0000-7000-8000-' + hashlib.sha256(identity.encode()).hexdigest()[:12]


def tool_turns(rig, identity):
    records, _ = rig.records()
    return records, [row for row in records if row.get('kind') == 'turn' and row.get('from') == identity]


def codex_subagent(rig):
    rig.setup('codex', 'blocked')
    text = rig.emit('codex', 'info', turn='main-before-subagent', text='Main thread result retained.')
    rig.tick()
    main = thread_id(rig.child)
    rig.hook('codex', 'UserPromptSubmit', dict(hook_event_name='UserPromptSubmit', session_id=main,
                                             turn_id='main-still-running', cwd=str(rig.root / 'work'),
                                             prompt='Main thread continues working.'), rig.child)
    before = json.loads(rig.cli('session', 'show', '--json', rig.child).stdout)
    sub = str(uuid.uuid4())
    transcript = rig.root / '.codex/sessions/2026/10/04' / ('rollout-2026-10-04T01-00-00-' + sub + '.jsonl')
    transcript.parent.mkdir(parents=True, exist_ok=True)
    # Producer rollout fixture: source and parent relationship are the actual
    # Codex session_meta shape, not a fabricated agent-deck status record.
    metadata = dict(id=sub, session_id=main, parent_thread_id=main,
                    source={'subagent': {'thread_spawn': {'parent_thread_id': main, 'depth': 1,
                                                        'agent_path': '/matrix/subagent'}}},
                    thread_source='subagent')
    transcript.write_text(json.dumps(dict(type='session_meta', payload=metadata)) + '\n')
    payload = rig.fixture('codex_notify_v1.json')
    subtext = 'Subagent completion must not become the main pane completion.'
    payload.update({'thread-id': sub, 'turn-id': 'subagent-turn', 'cwd': str(rig.root / 'work'),
                    'input-messages': ['subagent task'], 'last-assistant-message': subtext})
    rig.hook('codex', 'agent-turn-complete', payload, rig.child)
    rig.tick()
    after = json.loads(rig.cli('session', 'show', '--json', rig.child).stdout)
    records, turns = tool_turns(rig, rig.child)
    return [check('main_hook_receipt_fresh', before.get('hook_status_fresh', False), True),
            check('main_running_before_subagent', before.get('hook_status'), 'running'),
            check('main_stays_running_after_subagent', after.get('hook_status'), 'running'),
            check('subagent_does_not_create_turn', len(turns), 1),
            check('main_text_preserved', [row.get('text') for row in turns], [text]),
            check('subagent_text_absent', any(row.get('text') == subtext for row in records), False),
            check('main_transcript_identity_present', main in before.get('transcript_ids', []), True),
            check('subagent_does_not_replace_session_identity', after.get('transcript_ids'), before.get('transcript_ids'))], {
                'before': before, 'after': after, 'records': records, 'subagent_payload': payload,
                'subagent_rollout': metadata}


def codex_flapping(rig):
    rig.setup('codex', 'blocked')
    text = rig.emit('codex', 'info', turn='unchanged-turn', text='One unchanged generation result.')
    rig.tick()
    sid = thread_id(rig.child)
    notify = rig.fixture('codex_notify_v1.json')
    notify.update({'thread-id': sid, 'turn-id': 'unchanged-turn', 'cwd': str(rig.root / 'work'),
                   'input-messages': ['<task-notification>background task complete</task-notification>'],
                   'last-assistant-message': text})
    for _ in range(5):
        rig.hook('codex', 'UserPromptSubmit', dict(hook_event_name='UserPromptSubmit', session_id=sid,
                                                  turn_id='unchanged-turn', cwd=str(rig.root / 'work'),
                                                  prompt='Same generation, status replay only.'), rig.child)
        rig.tick()
        rig.hook('codex', 'agent-turn-complete', notify, rig.child)
        rig.tick()
    records, turns = tool_turns(rig, rig.child)
    return [check('flapping_one_turn', len(turns), 1),
            check('flapping_one_text', [row.get('text') for row in turns], [text]),
            check('flapping_unique_keys', len({row['key'] for row in turns}), 1)], {
                'replayed_running_waiting_pairs': 5, 'unchanged_turn_id': 'unchanged-turn', 'records': records}


def conductor_self(rig, tool):
    rig.setup(tool, 'blocked')
    before = rig.capture(rig.parent)
    rig.emit(tool, 'info', turn='conductor-self', identity=rig.parent,
             text='Internal conductor note, not addressed to the user.')
    rig.tick()
    shown = json.loads(rig.cli('session', 'show', '--json', rig.parent).stdout)
    records, turns = tool_turns(rig, rig.parent)
    exported = json.loads(rig.cli('inbox', 'export', '--json').stdout)
    rows = exported if isinstance(exported, list) else exported.get('records', [])
    journal = [row for row in rows if row.get('child_session_id') == rig.parent]
    return [check('self_hook_receipt_fresh', shown.get('hook_status_fresh', False), True),
            check('no_self_addressed_turn', sum(rig.parent in row.get('to', []) for row in turns), 0),
            check('no_unaddressed_conductor_turn', len(turns), 0, [1]),
            check('no_conductor_completion_journal', len(journal), 0),
            check('no_conductor_self_wake_bytes', rig.capture(rig.parent)[len(before):].hex(), '')], {
                'records': records, 'inbox_export': exported, 'session': shown}


def sibling_reply(rig, tool):
    rig.setup(tool, 'blocked')
    conductor = rig.parent
    receiver = rig.child
    # A Claude sibling can ask either harness for an automatic reply.
    sender = rig.add('claude', 'matrix-sibling-sender', conductor, state='blocked')
    if tool == 'codex':
        rig.emit(tool, 'info', turn='receiver-ready', identity=receiver, text='Receiver is ready for sibling task.')
        rig.tick()
        shown = json.loads(rig.cli('session', 'show', '--json', receiver).stdout)
        transcript = Path(shown['transcript_path'])
        # A native rollout records its durable turn-start identity. This is
        # producer input, and is required for the real sender acceptance gate.
        with transcript.open('a') as stream:
            stream.write(json.dumps(dict(type='event_msg', payload=dict(type='task_started', turn_id='receiver-ready'))) + '\n')
    prior_records, _ = rig.records()
    prior_ids = {row['id'] for row in prior_records}
    before_parent = rig.capture(conductor)
    before_receiver = rig.capture(receiver)
    message = 'Sibling task with distinct sender and receiver.'

    def send():
        if tool == 'codex':
            # Run beneath a real pane in the registered sender session.
            # The runner's own environment cannot prove this relationship.
            name = json.loads(rig.cli('session', 'show', '--json', sender).stdout)['tmux_session']
            result = rig.root / 'sibling-send'
            args = [str(rig.root / 'agent-deck-env'), '-p', 'default', 'session', 'send', '--json',
                    '--no-wait', '--timeout', '2s', receiver, message]
            dest = shlex.quote(str(result))
            cmd = (f'AGENTDECK_INSTANCE_ID={shlex.quote(sender)} {shlex.join(args)} '
                   f'>{dest}.out 2>{dest}.err; echo $? >{dest}.exit')
            rig.run(['tmux', '-L', rig.socket, 'new-window', '-d', '-t', name + ':', cmd])
            deadline = time.monotonic() + 15
            while not result.with_suffix('.exit').exists():
                if time.monotonic() >= deadline:
                    raise TimeoutError('sibling send did not finish')
                time.sleep(.02)
            return subprocess.CompletedProcess(args, int(result.with_suffix('.exit').read_text()),
                                               result.with_suffix('.out').read_text(),
                                               result.with_suffix('.err').read_text())
        return rig.cli('session', 'send', '--json', '--no-wait', '--timeout', '2s', receiver, message,
                       env=dict(rig.env, AGENTDECK_INSTANCE_ID=sender), ok=False, timeout=15)

    text = 'Sibling task finished with a useful result.'
    if tool == 'codex':
        # The fake pane only echoes. Model acceptance in the native rollout
        # once the actual Enter arrives, while session send is verifying it.
        with ThreadPoolExecutor(max_workers=1) as pool:
            sending = pool.submit(send)
            while not sending.done():
                typed = rig.capture(receiver)[len(before_receiver):]
                if typed.endswith(b'\r'):
                    with transcript.open('a') as stream:
                        stream.write(json.dumps(dict(type='event_msg', payload=dict(type='task_started', turn_id='sibling-reply'))) + '\n')
                    break
                time.sleep(.01)
            response = sending.result()
        # Notify must echo the submitted prompt. Inventing an envelope here
        # would test whether a caller could redirect someone else's reply.
        prompt = rig.capture(receiver)[len(before_receiver):].decode().rstrip('\r')
        payload = rig.fixture('codex_notify_v1.json')
        payload.update({'thread-id': thread_id(receiver), 'turn-id': 'sibling-reply', 'cwd': str(rig.root / 'work'),
                        'input-messages': [prompt], 'last-assistant-message': text})
        rig.hook(tool, 'agent-turn-complete', payload, receiver)
    else:
        response = send()
        rig.parent = sender
        rig.emit(tool, 'urgent', turn='sibling-reply', identity=receiver, text=text)
        rig.parent = conductor
    rig.tick()
    records, replies = tool_turns(rig, receiver)
    replies = [row for row in replies if row['id'] not in prior_ids]
    sends = [row for row in records if row.get('kind') == 'send' and row.get('from') == sender
             and receiver in row.get('to', [])]
    valid = [row for row in sends if message in row.get('text', '')
             and row.get('th') == hashlib.sha256(row['text'].encode()).hexdigest()[:16]]
    final = [row for row in records if row.get('kind') == 'delivery' and row.get('state') in
             ('injected', 'typed', 'landed', 'failed') and any(row.get('ref') == send.get('id') for send in sends)]
    typed = rig.capture(receiver)[len(before_receiver):]
    checks = [check('sibling_send_text_and_sender_record', len(valid), 1, [0]),
              check('sibling_final_delivery_record', len(final), 1, [0]),
              check('sibling_receiver_pane_contains_task', message.encode() in typed, True),
              check('sibling_one_reply', len(replies), 1),
              check('sibling_reply_text', [row.get('text') for row in replies], [text]),
              check('sibling_reply_to_sender', [row.get('reply_to') for row in replies], [sender]),
              check('sibling_reply_addresses_parent_and_sender', [set(row.get('to', [])) == {conductor, sender} for row in replies], [True]),
              check('sibling_parent_no_wake', rig.capture(conductor)[len(before_parent):].hex(), '')]
    if tool == 'codex':
        checks.append(check('sibling_send_accepted', response.returncode, 0))
        checks.append(check('sibling_actual_envelope', prompt, f'[agent-deck from:{sender}]\n{message}'))
        # A later turn quoting the same envelope has no pending send.
        payload.update({'turn-id': 'copied-envelope', 'last-assistant-message': 'Unrelated answer.'})
        rig.hook(tool, 'agent-turn-complete', payload, receiver)
        rig.tick()
        _, turns = tool_turns(rig, receiver)
        copied = [row for row in turns if row.get('text') == 'Unrelated answer.']
        checks.append(check('copied_envelope_cannot_route',
                            [not row.get('reply_to') and sender not in row.get('to', []) for row in copied], [True]))
    return checks, {'sender': sender, 'receiver': receiver, 'conductor': conductor,
                    'send_receipt': {'code': response.returncode, 'stdout': response.stdout, 'stderr': response.stderr},
                    'receiver_typed_hex': typed.hex(), 'records': records,
                    'reply_fixture_scope': 'producer-boundary reply; actual send delivery asserted separately'}


def pi_child_two_turns(rig):
    """A pi child's second run must ring its parent again: the inbox identity of a
    run is its run id (minted by the extension at agent_start), not the constant
    running-to-waiting flip."""
    rig.setup('pi', 'ready')
    first = rig.emit('pi', 'urgent', turn='pi-turn-1', text='First run finished.\n===AGENTDECK_DONE=== status=ok summary=first')
    rig.tick()
    rig.tick()
    second = rig.emit('pi', 'urgent', turn='pi-turn-2', text='Second run finished.\n===AGENTDECK_DONE=== status=ok summary=second')
    rig.tick()
    rig.tick()
    records, turns = tool_turns(rig, rig.child)
    stats = json.loads(rig.cli('inbox', 'stats', '--json', '--all').stdout)
    wakes = sum(s.get('wakeups_urgent', 0) for s in stats if s.get('parent') == rig.parent)
    return [check('two_turns', [row.get('text') for row in turns], [first, second]),
            check('urgent_woken_twice', wakes, 2)], {'records': records, 'stats': stats}


def ledger_parent_pi_child(rig):
    """A Claude parent listed in [comms] consumers reads a pi child's runs from
    the ledger. Each run reaches it once or twice, never zero times: the ledger
    turn carries the text, and its textless inbox twin is retired when the
    ledger showed the run first. Here the daemon has ingested both before the
    prompt, so each run is shown once, with its text, and never again."""
    title = 'conductor-matrix-parent'
    rig.config.write_text(rig.config.read_text().replace(
        'ledger = true\n', 'ledger = true\nconsumers = ' + json.dumps([title]) + '\n', 1))
    rig.parent = rig.add('claude', title, state='ready')
    rig.child = rig.add('pi', 'matrix-child', rig.parent)
    rig.tick()
    log = (rig.output / 'daemon.log').open('w')
    rig.live = subprocess.Popen([BINARY, '-p', 'default', 'notify-daemon'], env=rig.env, stdout=log, stderr=log)
    log.close()
    rig.processes.append(rig.live)
    rig.tick()
    markers = sorted(str(p.relative_to(rig.root)) for p in rig.root.rglob('comms/consumers/*.json'))
    enrolled = any(p.endswith('/' + rig.parent + '.json') for p in markers)
    # The fleet snapshot names the child too; it is state, not delivery.
    hook_env = dict(rig.hook_envs.get(rig.parent, {}), AGENTDECK_NO_CHILDREN_CONTEXT='1')
    # The parent's own Claude fires its prompt hook from its pane, as Claude
    # does: only a hook proven to come from the launched agent drains (issue
    # #3617). It reports the session id agent-deck launched it with.
    shown_parent = json.loads(rig.cli('session', 'show', rig.parent, '--json').stdout)
    parent_sid = shown_parent.get('claude_session_id')
    if not parent_sid:
        raise AssertionError('ledger-parent-pi-child: the parent has no stored claude_session_id')

    def prompt(words):
        payload = rig.fixture('claude_userpromptsubmit_v1.json')
        payload.update(session_id=parent_sid, cwd=str(rig.root / 'work'), prompt=words)
        out = rig.pane_hook('claude', 'UserPromptSubmit', payload, rig.parent, env=hook_env).stdout
        injected = json.loads(out) if out.strip() else {}
        return injected.get('hookSpecificOutput', {}).get('additionalContext', '')

    def flat(text):
        # A context line quotes the text on one line.
        return ' '.join(text.split())

    def shown(context):
        return sum(rig.child in line or 'matrix-child' in line for line in context.splitlines())

    first = rig.emit('pi', 'urgent', turn='pi-turn-1', text='First run finished.\n===AGENTDECK_DONE=== status=ok summary=first')
    rig.tick()
    rig.tick()
    after_first = prompt('Continue after the first run.')
    second = rig.emit('pi', 'urgent', turn='pi-turn-2', text='Second run finished.\n===AGENTDECK_DONE=== status=ok summary=second')
    rig.tick()
    rig.tick()
    after_second = prompt('Continue after the second run.')
    rig.tick()
    later = prompt('Anything else?')
    records, turns = tool_turns(rig, rig.child)
    stats = json.loads(rig.cli('inbox', 'stats', '--json', '--all').stdout)
    wakes = sum(s.get('wakeups_urgent', 0) for s in stats if s.get('parent') == rig.parent)
    # Each run rings the parent once. The second run lands while the parent is
    # mid-turn (UserPromptSubmit, no Stop), so the idle gate holds that wake
    # back and counts it as gated (#3131); the run still reaches the parent in
    # its next prompt, checked above. A wake that goes missing fails this.
    gated = sum(s.get('wakeups_gated', 0) for s in stats if s.get('parent') == rig.parent)
    contexts = [after_first, after_second]
    return [check('parent_enrolled', enrolled, True),
            check('two_turns', [row.get('text') for row in turns], [first, second]),
            check('run_text_in_its_prompt', [flat(first) in flat(after_first), flat(second) in flat(after_second)], [True, True]),
            check('run_text_shown_once', [flat(after_first).count(flat(first)),
                                          flat(after_second).count(flat(first)) + flat(after_second).count(flat(second))], [1, 1]),
            check('run_shown_once_or_twice', [shown(c) in (1, 2) for c in contexts], [True, True]),
            check('ledger_first_run_shown_once', [shown(c) for c in contexts], [1, 1]),
            check('ledger_turn_ids_in_prompt', [('#' + row['id'].upper()[-6:]) in c for row, c in zip(turns, contexts)], [True, True]),
            check('nothing_repeats_later', shown(later), 0),
            check('urgent_woken_once_then_gated_busy', [wakes, gated], [1, 1])], {
                'records': records, 'stats': stats, 'markers': markers,
                'contexts': {'after_first': after_first, 'after_second': after_second, 'later': later}}


def run_scenarios(output):
    if not Path('/.dockerenv').exists():
        raise RuntimeError('scenarios run only in disposable Docker containers')
    probes = [('codex-subagent-filter', codex_subagent), ('codex-unchanged-generation-flap', codex_flapping),
              ('pi-child-two-turns', pi_child_two_turns), ('ledger-parent-pi-child', ledger_parent_pi_child)]
    for tool in ('claude', 'codex'):
        probes.append((tool + '-conductor-self', lambda rig, tool=tool: conductor_self(rig, tool)))
        probes.append((tool + '-sibling-reply', lambda rig, tool=tool: sibling_reply(rig, tool)))
    results = []
    for name, probe in probes:
        rig = Rig(Path(output) / name)
        try:
            checks, evidence = probe(rig)
            result = dict(scenario=name, location='local', checks=checks, evidence=evidence)
        except Exception as error:
            result = dict(scenario=name, location='local', checks=[dict(name='scenario', status='FAIL',
                          actual=str(error), target='established fixture and public observations')])
        finally:
            rig.close()
        write_json(rig.output / 'result.json', result)
        results.append(result)
        print(name, [(row['name'], row['status']) for row in result['checks']], flush=True)
    write_json(Path(output) / 'coverage.json', {
        'local': ['Codex subagent filtering', 'Codex unchanged generation flapping',
                  'Claude/Codex conductor self', 'Claude/Codex sibling send and reply boundaries',
                  'Pi child: a second run rings the parent again',
                  'Pi child of a ledger parent: each run shown once or twice, with its text'],
        'not_exercised': ['remote variants of these focused scenarios', 'other harness conductor self',
                          'orphan integrator hierarchy', 'plain-shell and Codex-error status-only matrix']})
    write_json(Path(output) / 'scenarios.json', results)
    return results

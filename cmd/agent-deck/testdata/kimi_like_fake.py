# A Kimi stand-in with the frame of Kimi Code 2.11.0. An Enter within 0.2 s of a typed
# key is a line break there; one after a framed paste is not. One after a "\" is too, and
# takes the "\" away. A tall draft scrolls,
# after four rows. A message it has taken stands as "❯ text" in the conversation.
# .fake-kimi holds how many seconds late it draws, and "keep" when an Enter does
# nothing, "cut" when it makes a new line of the last character, or "theirs" when somebody's text is in the box;
# "turn" when a turn runs until .fake/end is there, "starts" when one starts 0.3 s after the text;
# an Enter during a turn is logged as an answer. .fake/got gets one line per
# submitted message, .fake/enters one per Enter.
import json, os, re, select, sys, time, tty
here = os.path.join(os.getcwd(), '.fake')
os.makedirs(here, exist_ok=True)
late, keep = (open(os.path.join(os.getcwd(), '.fake-kimi')).read().split() + [''])[:2]
turn = {'turn': (0, float('inf')), 'starts': (float('inf'),) * 2}.get(keep, (0, 0))
starts, keep_turn, was = keep == 'starts', keep == 'turn', None
late, theirs, cut, keep = float(late), keep == 'theirs', keep == 'cut', keep == 'keep'
tty.setraw(0)
draft, talk, key, due = 'a text of theirs' if theirs else '', [], 0.0, None

def log(name, text):
    with open(os.path.join(here, name), 'a') as f: f.write(json.dumps(text) + '\n')

def working(): return turn[0] <= time.monotonic() < turn[1]

def render():
    cols, rows = os.get_terminal_size(0)
    wide = cols - 8
    held = [l[i:i + wide] for l in draft.split('\n') for i in range(0, max(len(l), 1), wide)] + ['']
    if len(held) > 1 and not held[-1]: held.pop()
    more = len(held) - 4
    held = held[max(more, 0):]
    box = [' ╭' + (f' ↑ {more} more ' if more > 0 else '').center(cols - 4, '─') + '╮'] + [' │ ' + ('> ' if i == 0 else '  ') + l.ljust(wide) + ' │' for i, l in enumerate(held)] + [' ╰' + '─' * (cols - 4) + '╯']
    if turn[1]: box = ['', '  🌔 · Tip: @: mention files' if working() else '  Worked for 1s · done 3:08 AM'] + box
    foot = [' lab thinking  ~/proj', '                         context: 0% (0/256k)']
    top = (['  Welcome to Kimi Code'] + talk)[-(rows - len(box) - 2):]
    sys.stdout.write('\x1b[?2004h\x1b[H\x1b[2J' + '\r\n'.join(top + [''] * (rows - len(top) - len(box) - 2) + box + foot))
    sys.stdout.flush()

render()
while True:
    if keep_turn and os.path.exists(os.path.join(here, 'end')): keep_turn, turn = False, (0, 0.1)
    if was is not working(): was = working(); render()
    if due and time.monotonic() >= due: due = None; render()
    if not select.select([0], [], [], 0.01)[0]: continue
    chunk = os.read(0, 65536).decode('utf-8', 'replace')
    paste = '\x1b[200~' in chunk
    for ch in re.sub(r'\x1b\[[0-9;?]*[A-Za-z~]', '', chunk):
        if ch == '\r' and not paste:
            log('enters', draft)
            if working(): log('got', 'an answer')
            elif keep: pass
            elif cut: draft = draft[:-1] + '\n'
            elif draft.endswith('\\'): draft = draft[:-1] + '\n'
            elif time.monotonic() - key < 0.2: draft += '\n'
            else: log('got', draft); talk += [' ❯ ' + draft, '']; draft = ''
        elif ch in '\r\n': draft += '\n'
        elif ch >= ' ':
            draft += ch
            if starts: starts, turn = False, (time.monotonic() + 0.3, float('inf'))
            if not paste: key = time.monotonic()
    due = due or time.monotonic() + late

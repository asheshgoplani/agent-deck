# A Codex stand-in with the frames of Codex 0.177.1. It takes each key at once and
# answers a message after the first number in .fake-answer, in seconds; with a
# second one it keeps the message in its box that long first. .fake/enters gets one line
# per Enter: what the input box held.
import json, os, re, select, sys, termios, time, tty
here = os.path.join(os.getcwd(), '.fake')
os.makedirs(here, exist_ok=True)
answer, hold = (open(os.path.join(os.getcwd(), '.fake-answer')).read().split() + ['0'])[:2]
answer, hold, held = float(answer), float(hold), 0.0
tty.setraw(0)
draft, talk, began = '', [], 0.0
ESC_RE = re.compile(rb'\x1b\[[0-9;?]*[A-Za-z~]')

def lines(text): return ['%s %s' % ('\x1b[1m›\x1b[0m' if i == 0 else ' ', l) for i, l in enumerate(text.split('\n'))]

def render():
    cols, rows = os.get_terminal_size(0)
    rule = '─' * cols
    box = lines(draft) if draft else ['\x1b[1m›\x1b[0m \x1b[2mAsk Codex to do anything\x1b[0m']
    foot = (['• Waiting for startup', ''] if held else [] if not began else ['• Working (%ds • esc to interrupt)' % (time.monotonic() - began), '']) + [rule] + box + [rule, '  lab default · ~/proj', '  ← for agents · ? for shortcuts']
    top = ['', '  >_ OpenAI Codex (v0.177.1)', '     ~/proj', '', ''] + talk
    top = top[-(rows - len(foot)):]
    screen = top + [''] * (rows - len(foot) - len(top)) + foot
    sys.stdout.write('\x1b[?2004h\x1b[H\x1b[2J' + '\r\n'.join(screen))
    sys.stdout.write('\x1b[%dA\r\x1b[%dC' % (3, 2 + len(draft.split('\n')[-1])))
    sys.stdout.flush()

render()
def take():
    global draft, talk, began
    if draft.strip(): talk += lines(draft) + ['']; began = time.monotonic()
    draft = ''

while True:
    if held and time.monotonic() - held > hold: held = 0.0; take(); render()
    if began and time.monotonic() - began > answer:
        began = 0.0; talk += ['• done', '']; render()
    if not select.select([0], [], [], 0.02)[0]: continue
    chunk = os.read(0, 65536)
    paste = b'\x1b[200~' in chunk
    for ch in ESC_RE.sub(b'', chunk).decode('utf-8', 'replace'):
        if ch == '\r' and not paste:
            with open(os.path.join(here, 'enters'), 'a') as log: log.write(json.dumps(draft) + '\n')
            if hold: held = held or time.monotonic()
            else: take()
        elif ch in '\r\n': draft += '\n'
        elif ch >= ' ': draft += ch
    render()

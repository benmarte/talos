"""Run omp on an OpenAI Codex subscription. Only the final answer goes to Talos."""
import json
import os
import re
import subprocess
import sys


FIELDS = {'input': 'input_tokens', 'output': 'output_tokens',
          'cacheWrite': 'cache_write_tokens', 'cacheRead': 'cache_read_tokens'}


def collect(stream):
    # turn_end and agent_end repeat the messages. Count each assistant turn
    # only at message_end, never the running counters on streaming updates.
    counts = dict.fromkeys(FIELDS, 0)
    tools = 0
    final = None
    terminal = False
    for line in stream:
        # Streaming updates can include a growing copy of the entire response.
        if line.startswith((b'{"type":"message_update",', b'{"type":"tool_execution_update",')):
            continue
        event = json.loads(line)
        kind = event['type']
        if kind == 'tool_execution_start':
            tools += 1
        elif kind == 'agent_end':
            terminal = event.get('isTerminal') is True
        elif kind == 'message_end' and event['message']['role'] == 'assistant':
            final = event['message']
            terminal = False
            usage = final.get('usage') or {}
            for key in FIELDS:
                n = usage.get(key) if isinstance(usage, dict) else None
                if type(n) is not int or n < 0:
                    counts.pop(key, None)  # one missing turn makes this sum unknown
                elif key in counts:
                    counts[key] += n
    if final is None:
        return None, None
    report = {FIELDS[k]: v for k, v in counts.items()}
    report.update(tool_uses=tools, model=final.get('model'))
    if {'input', 'output', 'cacheWrite'} <= counts.keys():
        report['tokens'] = counts['input'] + counts['output'] + counts['cacheWrite']
    answer = None
    if terminal and final.get('stopReason') == 'stop':
        answer = '\n'.join(c['text'] for c in final['content'] if c['type'] == 'text')
    return report, answer


def main():
    model = os.getenv('TALOS_MODEL', '')
    if not re.fullmatch(r'openai-codex/[A-Za-z0-9._-]+', model):
        sys.exit('Expected an OpenAI Codex subscription model')
    path = os.environ.pop('TALOS_USAGE_FILE', None)
    for key in ('OPENAI_API_KEY', 'OPENAI_BASE_URL', 'ANTHROPIC_API_KEY'):
        os.environ.pop(key, None)
    cmd = ['omp', '-p', '--no-session', '--no-extensions', '--offline', '--mode', 'json',
           '--model', model, '--thinking', os.getenv('TALOS_EFFORT') or 'medium']
    with subprocess.Popen(cmd, stdout=subprocess.PIPE) as child:
        try:
            report, answer = collect(child.stdout)
        except (ValueError, KeyError, TypeError, RecursionError):
            # Drain the pipe so the child can exit with its own failure code.
            while child.stdout.read(65536):
                pass
            report = answer = None
    if report and path:
        try:
            with open(path, 'x', encoding='utf-8') as f:
                json.dump(report, f)
        except OSError:
            print('talos-omp: cannot write usage report', file=sys.stderr)
    if child.returncode:
        return child.returncode if child.returncode > 0 else 128 - child.returncode
    if not answer or not answer.strip():
        sys.exit('talos-omp: incomplete or invalid final response')
    sys.stdout.write(answer if answer.endswith('\n') else answer + '\n')
    return 0


if __name__ == '__main__':
    sys.exit(main())

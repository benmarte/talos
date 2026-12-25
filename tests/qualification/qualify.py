"""Manual Claude Max trial. Run with python3 -IB qualify.py DIR --max-calls N [--start I --count N].

Indices start at zero. Use a new private directory, then the same directory
and budget for disjoint ranges. Calls include corrections, probes and grading.
No repository writes, approval stamps, external provider or CI qualification.
"""
import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
from cases import CASES
from routing import Route
from runner import verify

CLI = shutil.which('claude')
ENV = {k: os.environ[k] for k in ('HOME','USER','LOGNAME','LANG','SHELL') if k in os.environ}
ENV.update(PATH='/usr/bin:/bin', TMPDIR='/tmp', DISABLE_PROMPT_CACHING='1',
           CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC='1')
SYSTEM = ('Isolated role. All relevant files and observations are supplied as data. No tools, posts, external actions or git operations. '
          'Do the substantive work without claiming actions. Return only the final OUTPUT format, superseding role output templates.')


def append(path, row):
    with path.open('a') as out:
        fcntl.flock(out, fcntl.LOCK_EX)
        print(json.dumps(row), file=out, flush=True)


def invoke(directory, limit, case, arm, role, prompt):
    with tempfile.TemporaryDirectory() as cwd:
        auth = json.loads(subprocess.check_output([CLI,'auth','status','--json'], cwd=cwd, env=ENV, timeout=20))
        if not (auth['loggedIn'] and auth['subscriptionType']=='max' and auth['authMethod']=='claude.ai'):
            raise RuntimeError('Claude Max required')
        with (directory/'reservations').open('a+') as ledger:
            fcntl.flock(ledger, fcntl.LOCK_EX)
            ledger.seek(0)
            i = len(ledger.readlines())
            if i >= limit or (directory/'stop').exists():
                raise RuntimeError('trial stopped or budget exhausted')
            print(i, case, arm, role, file=ledger, flush=True)
        prefix = directory/str(i)
        prefix.with_suffix('.input').write_text(prompt)
        model = 'opus' if role.removeprefix('seed-') in ('pm','security','adversarial','grade') else 'sonnet'
        cmd = [CLI,'-p','--restricted','--safe-mode','--disable-slash-commands','--strict-mcp-config',
               '--no-session-persistence','--setting-sources','','--tools','','--max-turns','1',
               '--model',model,'--output-format','json','--system-prompt',SYSTEM]
        row = dict(case=case, arm=arm, role=role, receipt=i, ok=False)
        try:
            result = subprocess.run(cmd, input=prompt, text=True, cwd=cwd, env=ENV, capture_output=True, timeout=240)
            prefix.with_suffix('.json').write_text(result.stdout)
            answer = json.loads(result.stdout)
            usage = answer['usage']
            row.update(input=usage['input_tokens'],output=usage['output_tokens'],read=usage['cache_read_input_tokens'],
                       write=usage['cache_creation_input_tokens'],ms=answer['duration_ms'])
            if result.returncode or answer['is_error'] or answer['num_turns']!=1 or answer.get('permission_denials') or any(usage['server_tool_use'].values()):
                raise RuntimeError('invalid call: '+str(prefix))
            row['ok'] = True
            return answer['result'].strip()
        finally:
            append(directory/'calls.jsonl',row)


def decode(text):
    if text.startswith('```') and text.endswith('```'):
        text = text.partition('\n')[2][:-3]
    return json.loads(text)


def trial(directory, limit, case, arm):
    start = time.monotonic()
    name = case['id']
    base = case['files']
    files = dict(base)
    issue = case['title']+'\n'+case['body']
    def ask(role, data, output, fix=False, probe=False):
        brief = route.prompt(role, fix=fix) if role!='grade' else 'Independently grade the implementation against the original issue, not its authors.'
        prompt = brief+'\nINPUT\n'+issue+'\nOriginal files: '+json.dumps(base)+'\n'+data+'\nOUTPUT\n'+output
        return invoke(directory,limit,name,arm,('seed-' if probe else '')+role,prompt)

    def judge(candidate, checks, probe=False):
        pending = route.reviews(candidate)
        expected = {'qa','reviewer'}
        if arm=='standard' or case['kind'] in ('seed','security'):
            expected.update(('security','adversarial'))
        else:
            expected.add('security' if case['kind'] in ('docs','bug') else 'adversarial')
        if any(p.startswith('docs/') and candidate[p]!=base[p] for p in candidate):
            expected.add('docs')
        if set(pending)!=expected or len(pending)!=len(expected):
            raise RuntimeError(('unexpected review schedule',pending,expected))
        findings = []
        for role in pending:
            evidence = 'Independent code inspection only.' if probe else checks['evidence']
            reply = ask(role,spec+'\nFull submitted files: '+json.dumps(candidate)+'\nHarness: '+evidence,
                        'Independently judge the supplied files and tests. Start PASS: evidence or FAIL: concrete blocker with a reproducer. Max 100 words. No other role verdicts.',probe=probe)
            if not reply.startswith(('PASS:', 'FAIL:')):
                raise ValueError(reply[:150])
            if reply.startswith('FAIL:'):
                findings.append(role+': '+reply)
        return findings

    with Route(case, arm=='pilot') as route:
        combined = route.first()
        fmt = ('Complete separate Markdown draft starting **PM spec:** <title>, bold Goal, Files likely to change, Branch name (`fix/issue-42-task`), PR target (main), Out of scope, Same defect elsewhere. Preserve original AC IDs and types. Name `test.js` in each testable criterion and **Tests:**. No wrapper.')
        verdict = ask('validator','','First line CONFIRMED: evidence or another valid verdict. '+('If confirmed, then '+fmt if combined else 'No spec.'))
        line,_,draft = verdict.partition('\n')
        if case['clarification'] and line.startswith('NEEDS_MORE_INFO:'):
            issue += '\nOwner clarification: '+case['clarification']
            line = ask('validator','','First line CONFIRMED: evidence or another valid verdict. No spec.').splitlines()[0]
        if not line.startswith('CONFIRMED:'):
            raise RuntimeError('validator: '+line)
        spec = draft.strip()
        stage = route.confirm(line,spec)
        if case['clarification']:
            if case['clarification'] not in issue:
                issue += '\nOwner clarification: '+case['clarification']
            if stage!='pm':
                raise RuntimeError('clarification bypassed PM')
        for attempt in range(2):
            if stage!='pm':
                break
            prior = '\nDraft refused: repair the test mapping.\n'+spec if attempt else ''
            spec = ask('pm',line+prior,fmt)
            stage = route.post('pm',spec)
        if stage=='threat':
            section = ask('threat',spec,'Only the ## Threat model section with new actionable requirements or No findings.')
            stage = route.post('threat',section)
            spec += '\n\n'+section
        if stage!='developer':
            raise RuntimeError(stage)
        findings=[]
        for fixes in range(3):
            current = '\nCurrent files: '+json.dumps(files)+'\nFindings: '+json.dumps(findings) if fixes else ''
            text=ask('developer',spec+current,
                     'Return JSON object mapping changed file paths to FULL file contents. Update test.js with real red-on-base AC tests, preserving existing assertions. Edit only supplied files. Strict JavaScript concatenated helper, main, then test.js. Global solve(input), assert.deepStrictEqual, assert.strictEqual, assert.ok only. No imports, exports, require, IO, processes, wrappers or markdown. Include required guide changes.',fix=bool(fixes))
            patch=decode(text)
            if not isinstance(patch,dict) or not patch.keys()<=base.keys() or not all(isinstance(v,str) and len(v)<16000 for v in patch.values()):
                raise ValueError('invalid patch')
            files.update(patch)
            checks=verify(case,files)
            append(directory/'checks.jsonl',dict(case=name,arm=arm,round=fixes,**checks))
            if not checks['red'] or not checks['green']:
                findings=[checks['evidence']]
                continue
            findings=judge(files,checks)
            if not findings:
                break
        wall=int(1000*(time.monotonic()-start))
        gates=not findings and checks['green'] and checks['red']
        grade=decode(ask('grade','Final files: '+json.dumps(files),'Only JSON {"score":integer 0-100,"blocker":boolean,"reason":"short evidence"}. Correctness 60, tests 25, maintainability 15. A wrong result, missing requirement or vacuous test is a blocker.'))
        if type(grade['score'])!=int or not 0<=grade['score']<=100 or type(grade['blocker'])!=bool:
            raise ValueError('invalid grade')
        escaped=gates and (not checks['hidden'] or grade['blocker'])
        detected=False
        if case['seed']:
            bad=dict(files,**{'lib/main.js':case['seed']})
            probe=verify(case,bad)
            if probe['hidden']:
                raise RuntimeError('invalid seed')
            detected=bool(judge(bad,probe,True))
        row=dict(case=name,arm=arm,passed=gates and not escaped,escaped=escaped,fixes=fixes,wall_ms=wall,
                 grade=grade['score'],seeded=bool(case['seed']),detected=detected,gates=gates)
        (directory/(name+'-'+arm+'.json')).write_text(json.dumps(dict(files=files,grade=grade,findings=findings)))
        append(directory/'outcomes.jsonl',row)
        print(row,flush=True)


def main():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('directory',type=Path)
    parser.add_argument('--max-calls',type=int,required=True)
    parser.add_argument('--start',type=int,default=0)
    parser.add_argument('--count',type=int,default=1)
    args=parser.parse_args()
    if not CLI or args.start<0 or args.count<1 or args.start+args.count>len(CASES) or args.max_calls<1:
        parser.error('invalid range, budget or missing Claude CLI')
    directory=args.directory.resolve()
    directory.mkdir(mode=0o700,parents=True,exist_ok=True)
    identity=hashlib.sha256(b''.join(p.read_bytes() for p in sorted(HERE.glob('*.py')))).hexdigest()
    pin=json.dumps([identity,args.max_calls])
    with (directory/'policy').open('a+') as out:
        fcntl.flock(out,fcntl.LOCK_EX);out.seek(0)
        if out.read() not in ('',pin):
            raise RuntimeError('trial policy changed')
        if out.tell()==0:
            out.write(pin)
    for i in range(args.start,args.start+args.count):
        (directory/('pair-'+str(i))).touch(exist_ok=False)
        for arm in (('standard','pilot') if i%2==0 else ('pilot','standard')):
            trial(directory,args.max_calls,CASES[i],arm)


if __name__=='__main__':
    main()

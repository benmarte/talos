"""Run advisory quality reviews on demand or at local calendar boundaries."""
import argparse
from collections import Counter
from datetime import date, datetime, time, timedelta
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
import tempfile

sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import talos_events
import talos_quality_service as timer
from talos_quality_report import collect

WEEK = ('mon', 'tue', 'wed', 'thu', 'fri', 'sat', 'sun')


def arguments():
    cli = argparse.ArgumentParser(prog='talos.sh quality', description=__doc__, allow_abbrev=False)
    commands = cli.add_subparsers(dest='command', required=True)
    run = commands.add_parser('run', help='review recent events and save the local report', allow_abbrev=False)
    run.add_argument('--days', type=int, default=7)
    run.add_argument('--dry-run', action='store_true', help='preview only; never dispatch or save a report')
    schedule = commands.add_parser('schedule', help='configure a checkout; defaults to Friday at 17:00', allow_abbrev=False)
    group = schedule.add_mutually_exclusive_group()
    group.add_argument('--weekday', type=str.lower, choices=WEEK)
    group.add_argument('--anchor', type=date.fromisoformat, metavar='YYYY-MM-DD', help='first sprint end date')
    schedule.add_argument('--every-days', type=int, help='sprint length in calendar days (1–365)')
    schedule.add_argument('--at', default='17:00', help='local time HH:MM')
    schedule.add_argument('--install', action='store_true', help='install a daily user timer; otherwise call quality due from your scheduler')
    for cmd in (run, schedule):
        cmd.add_argument('--scorer', help='opt in to model judging with a named project rubric')
        cmd.add_argument('--role', help='stage graded by the rubric')
        cmd.add_argument('--limit', type=int, help='maximum merged PRs to try per review (default 3, max 20)')
    commands.add_parser('due', help='process the latest due window once')
    commands.add_parser('status', help='show schedule and last completed period')
    commands.add_parser('disable', help='disable the schedule and remove its user timer')
    opts = cli.parse_args()
    if opts.command in ('schedule', 'run'):
        if opts.scorer is not None or opts.role is not None or opts.limit is not None:
            if not re.fullmatch('[a-z][a-z0-9-]{0,63}', opts.scorer or '') or not re.fullmatch('[a-z][a-z0-9_-]{0,63}', opts.role or ''):
                cli.error('model judging needs both --scorer SLUG and --role ROLE')
            if opts.limit is None:
                opts.limit = 3
            if not 1 <= opts.limit <= 20:
                cli.error('--limit must be 1–20')
        if opts.command == 'schedule':
            if (opts.anchor is None) != (opts.every_days is None):
                cli.error('use --anchor and --every-days together')
            if not re.fullmatch(r'(?:[01]\d|2[0-3]):[0-5]\d', opts.at):
                cli.error('--at must be a local time HH:MM')
            opts.days = opts.every_days if opts.anchor else 7
        if not 1 <= opts.days <= 365:
            cli.error('review window must be 1–365 days')
    return opts


def boundary(day, clock):
    # Convert each calendar boundary separately so DST does not move the hour.
    local = datetime.combine(day, time.fromisoformat(clock))
    return datetime.fromtimestamp(local.timestamp()).astimezone()


def window(plan, now):
    anchor = date.fromisoformat(plan['anchor'])
    days = plan['days']
    periods = (now.date() - anchor).days // days
    day = anchor + timedelta(days=periods * days)
    if boundary(day, plan['at']) > now:
        day -= timedelta(days=days)
    if day < anchor or (plan.get('completed') and day <= date.fromisoformat(plan['completed'])):
        return None
    return boundary(day - timedelta(days=days), plan['at']), boundary(day, plan['at'])


def save(path, data):
    # Publish complete reports only. A concurrent dashboard never sees a prefix.
    with tempfile.NamedTemporaryFile(mode='w', dir=path.parent, delete=False) as f:
        try:
            json.dump(data, f, allow_nan=False, sort_keys=True)
            f.write('\n')
            f.flush()
            os.replace(f.name, path)
        finally:
            Path(f.name).unlink(missing_ok=True)


def rubric_key(root, plan):
    folder = root / 'scorers' / plan['scorer']
    digest = hashlib.sha256()
    for name in ('scorer.json', 'rubric.md'):
        path = folder / name
        if path.resolve() != path or not path.is_file() or path.stat().st_size > 200000:
            raise ValueError('provide a regular scorer.json and rubric.md in scorers/<slug>/ (max 200000 bytes each)')
        data = path.read_bytes()
        if name == 'scorer.json':
            cfg = json.loads(data)
            if not isinstance(cfg, dict) or not isinstance(cfg.get('roles'), list) or plan['role'] not in cfg['roles']:
                raise ValueError('scorer does not grade this role')
        digest.update(hashlib.sha256(data).digest())
    return digest.hexdigest()


def intent(repo, issue, pr, plan):
    fields = [repo.lower(), issue, pr, plan['role'], plan['scorer'], plan['rubric']]
    return hashlib.sha256(json.dumps(fields).encode()).hexdigest()[:32]


def judge(log, repo, issue, pr, plan, batch):
    # Require the append, not just a successful runner exit. Look only at the
    # appended tail; rotating or truncating the log makes the result uncertain.
    with log.open(encoding='utf-8', errors='replace') as events:
        events.seek(0, os.SEEK_END)
        result = subprocess.run(['bash', str(HERE / 'pipeline-score.sh'), str(issue), '--pr', str(pr),
                                 '--role', plan['role'], '--scorer', plan['scorer'], '--batch-id', batch],
                                stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
        if result.returncode:
            return 'judge-failed'
        if result.stdout.startswith(b'score: skipped reason='):
            reason = result.stdout.split(b'=', 1)[1].split()[:1]
            return reason[0].decode('ascii') if reason and re.fullmatch(rb'[a-z-]{1,64}', reason[0]) else 'judge-failed'
        if os.path.samestat(os.fstat(events.fileno()), log.stat()):
            for row in talos_events.iter_events(events, kinds={'scorer'}):
                if (row.get('quality_batch') == batch and row.get('issue') == issue and row.get('pr') == pr
                        and row.get('scorer') == plan['scorer'] and row.get('stage') == plan['role']
                        and row.get('repo') == repo and isinstance(row.get('pass'), bool)):
                    return 'recorded'
        return 'receipt-missing'


def review(plan, begin, end, output, preview=False):
    log, repo = Path(os.environ['TALOS_QUALITY_LOG']), plan['repo']
    if log.exists() and not log.is_file():
        raise ValueError('events path is not a regular file')
    graded = set() if plan.get('scorer') else None
    report, candidates = collect(str(log), repo, begin, end, exclude=graded)
    report.update(version=1, repo=repo, period_start=begin.isoformat(), period_end=end.isoformat())
    summary = report['judging'] = dict(recorded=0, skipped=0, failed=0, selected=0)
    if plan.get('scorer'):
        claims = output / 'attempts'
        reasons = Counter()
        if not preview:
            private_directory(claims)
        for issue, pr in candidates:
            if (issue, pr, plan['role'], plan['scorer']) in graded:
                continue
            batch = intent(repo, issue, pr, plan)
            claim = claims / batch
            if claim.exists():
                continue
            summary['selected'] += 1
            if not preview:
                # Claim before spending: a crash or missing acknowledgement is
                # not permission to pay twice. Standalone score is the override.
                with claim.open('x') as f:
                    f.write('started\n')
                reason = judge(log, repo, issue, pr, plan, batch)
                save(claim, reason)
                if reason == 'recorded':
                    summary['recorded'] += 1
                else:
                    reasons[reason] += 1
                    summary['skipped' if reason == 'sample' else 'failed'] += 1
                    if reason != 'sample':
                        break
            if summary['selected'] >= plan['limit']:
                break
        summary.update(scorer=plan['scorer'], role=plan['role'], reasons=dict(reasons))
    if preview:
        report['preview'] = True
    else:
        save(output / (end.strftime('%Y%m%dT%H%M%S%z') + '.json'), report)
        save(output / 'latest.json', report)
    return report


def private_directory(path):
    path.mkdir(mode=0o700, exist_ok=True)
    info = path.lstat()
    if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.getuid() or info.st_mode & 0o022:
        raise ValueError('quality state must be an owned directory not writable by others')


def read_plan(settings, home, root):
    if not settings.exists():
        return None
    if home == root or root in home.parents:
        raise ValueError('store TALOS_HOME outside the project before scheduling')
    private_directory(settings.parent)
    info = settings.lstat()
    if not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or info.st_mode & 0o077 or info.st_size > 16384:
        raise ValueError('refusing unsafe schedule; disable and schedule again')
    plan = json.loads(settings.read_bytes())
    if (not isinstance(plan, dict) or not isinstance(plan.get('repo'), str)
            or type(plan.get('days')) is not int or not 1 <= plan['days'] <= 365
            or not all(isinstance(plan.get(k), str) for k in ('at', 'anchor'))
            or not re.fullmatch(r'(?:[01][0-9]|2[0-3]):[0-5][0-9]', plan['at'])):
        raise ValueError('invalid schedule; disable and schedule again')
    if 'scorer' in plan and (not all(isinstance(plan.get(k), str) for k in ('role', 'scorer', 'rubric', 'config'))
                             or not re.fullmatch('[a-z][a-z0-9-]{0,63}', plan['scorer'])
                             or not re.fullmatch('[a-z][a-z0-9_-]{0,63}', plan['role'])
                             or type(plan.get('limit')) is not int or not 1 <= plan['limit'] <= 20):
        raise ValueError('invalid judge authorization; disable and schedule again')
    return plan


def execute(opts, now):
    root = Path(subprocess.check_output(['git', 'rev-parse', '--show-toplevel'], text=True).rstrip('\n')).resolve()
    home = Path(os.environ.get('TALOS_HOME') or Path.home() / '.talos').resolve()
    key = hashlib.sha256(os.fsencode(root)).hexdigest()[:16]
    settings = home / 'quality' / (key + '.json')
    command = opts.command
    if command == 'status':
        plan = read_plan(settings, home, root)
        return dict(schedule=plan, installed=timer.installed(key, str(home)))
    if command == 'disable':
        # A damaged project configuration must not prevent stopping its timer.
        settings.unlink(missing_ok=True)
        timer.remove(key, str(home))
        return dict(schedule=None)
    if command in ('schedule', 'due') and (home == root or root in home.parents):
        raise ValueError('store TALOS_HOME outside the project before scheduling')
    repo = os.environ['TALOS_QUALITY_REPO']
    if not repo or os.environ['TALOS_QUALITY_ENABLED'] != 'true':
        raise ValueError('set vcs.repo and enable events in this repository')
    output = Path(os.environ['TALOS_QUALITY_STATE']) / 'quality'
    if command == 'due':
        plan = read_plan(settings, home, root)
        if plan is None:
            return dict(status='disabled')
        if plan['repo'] != repo:
            raise ValueError('repository changed; review the schedule')
        period = window(plan, now)
        if period is None:
            return dict(status='not-due')
        if plan.get('reserved') == period[1].date().isoformat():
            raise ValueError('previous judge batch interrupted; inspect receipts before a manual review')
    else:
        plan = dict(repo=repo, days=opts.days)
        if opts.scorer:
            plan.update(role=opts.role, scorer=opts.scorer, limit=opts.limit)
    if plan.get('scorer'):
        rubric = rubric_key(root, plan)
        config = hashlib.sha256(Path(os.environ['TALOS_QUALITY_CONFIG']).read_bytes()).hexdigest()
        if command == 'due' and (plan['rubric'], plan['config']) != (rubric, config):
            raise ValueError('rubric or configuration changed; review and schedule again before judging')
        plan.update(rubric=rubric, config=config)
    if command == 'run':
        period = now - timedelta(days=plan['days']), now
        if opts.dry_run:
            return review(plan, *period, output, preview=True)
    private_directory(output)
    with os.fdopen(os.open(output / 'lock', os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600), 'r+') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        if command == 'schedule':
            anchor = opts.anchor
            if not anchor:
                weekday = WEEK.index(opts.weekday or 'fri')
                anchor = now.date() + timedelta(days=(weekday - now.weekday()) % 7)
                if boundary(anchor, opts.at) < now:
                    anchor += timedelta(days=7)
            plan.update(anchor=anchor.isoformat(), at=opts.at)
            home.mkdir(mode=0o700, parents=True, exist_ok=True)
            private_directory(settings.parent)
            if opts.install:
                timer.install(key, str(root), str(home), opts.at)
            elif timer.installed(key, str(home)):
                raise ValueError('timer already installed; update with --install or disable it first')
            save(settings, plan)
            return dict(schedule=plan, installed=opts.install)
        if command == 'due' and read_plan(settings, home, root) != plan:
            return dict(status='schedule-changed')
        if command == 'due':
            # Reserve the period before launching any paid work. Even a crash
            # after the final model call cannot spend a second batch on retry.
            if plan.get('scorer'):
                plan['reserved'] = period[1].date().isoformat()
                save(settings, plan)
        report = review(plan, *period, output)
        if command == 'due' and settings.exists():
            plan.pop('reserved', None)
            plan['completed'] = period[1].date().isoformat()
            save(settings, plan)
        return report


if __name__ == '__main__':
    os.umask(0o077)
    try:
        result = execute(arguments(), datetime.now().astimezone())
        print(json.dumps(result, allow_nan=False, sort_keys=True))
        if result.get('judging', {}).get('failed'):
            sys.exit(1)
    except BlockingIOError:
        sys.exit('quality: another review is active')
    except (ValueError, RuntimeError, OverflowError, OSError, subprocess.CalledProcessError) as exc:
        sys.exit('quality: ' + str(exc))

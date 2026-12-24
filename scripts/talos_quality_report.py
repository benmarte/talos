"""Aggregate a repository's advisory quality evidence without retaining log text."""
from collections import Counter, OrderedDict
from datetime import datetime
import re

import talos_events
from talos_outcomes import (BLOCKS, DISPATCH, GATES, OUTCOMES, REVIEWS, RUN,
                            VERDICTS, charge, count, matches, spend)


_LINE_LIMIT = 1024 * 1024
_PENDING_LIMIT = 1024
_SLUG = re.compile('[a-z][a-z0-9-]{0,63}')
_STAGE = re.compile('[a-z][a-z0-9_-]{0,63}')
_TOKEN_FIELDS = ('tokens', 'input_tokens', 'output_tokens', 'cache_write_tokens', 'cache_read_tokens')


def _timestamp(value):
    if not isinstance(value, str):
        return None
    # Python 3.9 doesn't accept the producer's UTC suffix.
    if value.endswith('Z'):
        value = value[:-1] + '+00:00'
    try:
        return datetime.fromisoformat(value)
    except ValueError:
        return None


def _records(path, repo, start, end, coverage, developer):
    # Bound even a corrupt unterminated line. Don't turn an unreadable file into
    # a successful empty review; a first run with no events file is normal.
    try:
        stream = open(path, 'rb')
    except FileNotFoundError:
        return
    with stream:
        while line := stream.readline(_LINE_LIMIT + 1):
            if len(line) > _LINE_LIMIT:
                while line and not line.endswith(b'\n'):
                    line = stream.readline(_LINE_LIMIT)
                coverage['skipped_lines'] += 1
                continue
            if not line.strip():
                continue
            try:
                rec = talos_events.parse_line(line)
            except RecursionError:
                rec = None
            if rec is None:
                coverage['skipped_lines'] += 1
                continue
            name = rec.get('repo')
            if name and (not isinstance(name, str) or name.lower() != repo):
                continue
            ts = _timestamp(rec.get('ts'))
            if ts is None or ts.tzinfo is None:
                coverage['invalid_timestamps'] += 1
                continue
            # A PR's first developer run may predate the window.
            if name and ts < end and rec.get('event') == rec.get('role') == 'developer':
                developer(rec, start <= ts)
            if not start <= ts < end:
                continue
            if not name:
                coverage['unscoped_events'] += 1
                continue
            yield ts, rec


def _stage(stages, role):
    if role not in stages:
        stages[role] = dict(scores=0, passed=0, mean_score=None, pass_rate=None,
                            reviews=0, blocks=0, manual_approvals=0, ci_waits=0,
                            spend=spend(), retry_spend=spend(), unknown_retry_counts=0,
                            missing_retry_events=0, runner_failures=0)
    return stages[role]


def _score(rec, pair, report, exclude):
    score, scorer, stage = rec.get('score'), rec.get('scorer'), rec.get('stage')
    if (rec.get('role') != 'orchestrator' or not all(pair) or not matches(_SLUG, scorer)
            or talos_events.number(score) is None or score > 1 or not isinstance(rec.get('pass'), bool)
            or (stage is not None and not matches(_STAGE, stage))):
        report['coverage']['invalid_scores'] += 1
        return False
    if not stage:
        report['coverage']['scores_without_stage'] += 1
    elif exclude is not None:
        exclude.add((*pair, stage, scorer))
    # Never publish a project-defined role, rubric, label, profile or rationale.
    row = _stage(report['stages'], stage if stage in VERDICTS else 'unattributed')
    row['scores'] += 1
    row['passed'] += rec['pass']
    row['mean_score'] = (row['mean_score'] or 0) + score
    report['scores'] += 1
    for field, bucket in report['judge_spend'].items():
        charge(bucket, count(rec.get('judge_' + field)))
    return True


def _decision(rec, row):
    role, verdict = rec['role'], rec.get('verdict')
    if role not in GATES or verdict not in VERDICTS[role] or verdict in ('RESTAMP_PASS', 'RESTAMP_FAIL'):
        return
    summary = rec.get('summary')
    if role == 'qa' and verdict == 'FAIL' and (rec.get('reason') == 'ci-pending' or
            (isinstance(summary, str) and re.match(r'^\s*FAIL:\s+ci-pending(?:\s|$)', summary))):
        row['ci_waits'] += 1
        return
    row['reviews'] += 1
    row['blocks'] += verdict in BLOCKS
    row['manual_approvals'] += rec.get('source') == 'hand' and verdict not in BLOCKS


def _signal(signals, outcome, cause):
    if outcome not in OUTCOMES:
        return
    outcomes = signals['finding_outcomes']
    outcomes[outcome] = outcomes.get(outcome, 0) + 1
    if cause in talos_events.FINDING_CAUSES:
        causes = signals['finding_causes']
        causes[cause] = causes.get(cause, 0) + 1


def _launch(rec, row, pending, coverage):
    # Costs of failed launches are separate from the final execution. An
    # attempt index is not evidence that the intervening slots reported usage.
    retry = rec['event'] == 'stage_attempt'
    charge(row['retry_spend' if retry else 'spend'], count(rec.get('tokens')))
    run, dispatch = rec.get('run_id'), rec.get('dispatch_id')
    index = count(rec.get('attempt_index'))
    linked = matches(RUN, run) and matches(DISPATCH, dispatch) and len(dispatch) <= 80
    key = (run, dispatch, rec['role'], rec['issue']) if linked else None
    if retry:
        if not key or not index:
            coverage['unlinked_retries'] += 1
            return
        previous = pending.get(key, 0)
        if index <= previous:
            coverage['unlinked_retries'] += 1
            return
        row['missing_retry_events'] += index - previous - 1
        pending[key] = index
        if len(pending) > _PENDING_LIMIT:
            pending.popitem(last=False)
            coverage['unfinished_retry_sequences'] += 1
        return
    row['runner_failures'] += rec['event'] == 'stage_complete' and rec.get('verdict') == 'FAIL'
    previous = pending.pop(key, 0)
    if not index or index <= previous or (not linked and index > 1):
        row['unknown_retry_counts'] += 1
    else:
        row['missing_retry_events'] += index - previous - 1


class _Convergence:
    """Window costs include unsuccessful work. Discovery is reported, not recall."""

    def __init__(self):
        self.tasks = {}
        self.repeated = set()
        self.reports = set()
        self.launches = {}
        self.started = set()
        self.developers = Counter()
        self.legacy = 0
        self.duplicates = set()
        self.unreadable = set()  # judgments whose findings could not be read

    def developer(self, rec, inside):
        """A PR's fix rounds are its developer runs after the first, over the
        whole log; only those inside the window are counted."""
        pair = count(rec.get('issue')), count(rec.get('pr'))
        if not all(pair) or rec.get('source') == 'hand':
            return
        if inside:
            self.developers[pair] += pair in self.started
        self.started.add(pair)

    def finding(self, pair, rec):
        stage, task, head = rec.get('stage'), rec.get('task'), rec.get('head')
        if stage not in REVIEWS:
            return
        if not (isinstance(task, str) and re.fullmatch('[0-9a-f]{64}', task)
                and isinstance(head, str) and re.fullmatch('[0-9a-f]{40}', head)):
            self.legacy += 1
            return
        if rec.get('outcome') == 'unreadable':
            self.unreadable.add((pair, head, stage))
        if rec.get('outcome') not in ('unresolved', 'duplicate'):
            return
        kind = rec.get('discovery')
        if kind not in ('first', 'missed-earlier', 'introduced-by-fix', 'newly-in-scope', 'repeat'):
            kind = 'unknown'
        key = pair, task
        self.reports.add((key, head, stage))
        if kind == 'repeat':  # it survived a fix round, whatever it was first
            self.repeated.add((key, stage))
        self.tasks.setdefault((key, stage), kind)
        if rec.get('outcome') == 'duplicate':
            self.duplicates.add((key, head, stage))

    def launch(self, role, rec):
        row = self.launches.setdefault(role, Counter())
        # The final duration covers the retries; their token charges do not.
        if rec['event'] != 'stage_attempt':
            duration = talos_events.number(rec.get('duration_s'))
            row['missing_duration'] += duration is None
            row['seconds'] += duration or 0

    def summary(self, stages, merged):
        successes = len({issue for issue, _ in merged})
        roles = {}
        kinds = {}
        for (key, role), kind in self.tasks.items():
            row = roles.setdefault(role, Counter())
            row['tasks'] += 1
            seen = kinds.setdefault(key, set())
            if kind != 'repeat':
                row[kind] += 1
                seen.add(kind)
        for _, role in self.repeated:
            roles[role]['repeat'] += 1
        totals = Counter(next(iter(seen)) if len(seen) == 1 else 'unknown'
                         for seen in kinds.values() if seen)
        totals['tasks'] = len(kinds)
        totals['repeat'] = len({key for key, _ in self.repeated})
        for _, _, role in self.duplicates:
            roles[role]['duplicates'] += 1
        for role, cost in self.launches.items():
            row = stages[role]
            buckets = row['spend'], row['retry_spend']
            cost['recorded_tokens'] = sum(b['tokens'] or 0 for b in buckets)
            cost['missing_tokens'] = sum(b['unrecorded'] for b in buckets) + row['missing_retry_events']
            if 'seconds' not in cost and row['retry_spend']['events']:
                cost['missing_duration'] += 1
            roles.setdefault(role, Counter()).update(cost)
            totals.update(cost)
        counts = Counter((key, head) for key, head, _ in self.reports)
        totals['duplicates'] = sum(n - 1 for n in counts.values())
        for (key, head, _) in self.duplicates:
            if counts[key, head] == 1:
                totals['duplicates'] += 1
        for _, _, role in self.unreadable:
            roles.setdefault(role, Counter())['unreadable_reports'] += 1
        totals['unreadable_reports'] = len(self.unreadable)
        if self.developers:
            totals['developer_rounds'] = sum(self.developers.values())
            roles.setdefault('developer', Counter())['developer_rounds'] = totals['developer_rounds']

        def metrics(row):
            result = {k: row[k] for k in ('first', 'missed-earlier', 'introduced-by-fix',
                      'newly-in-scope', 'repeat', 'unknown', 'missing_tokens', 'missing_duration')}
            result['duplicates'] = row['duplicates']
            result['tasks'] = row['tasks']
            result['unreadable_reports'] = row['unreadable_reports']  # missing data
            for name, missing in [('recorded_tokens', 'missing_tokens'), ('seconds', 'missing_duration'),
                                  ('developer_rounds', None)]:
                value = row.get(name)
                result[name] = value if missing is None or not row[missing] or value else None
                result[name + '_per_success'] = (round(value / successes, 3) if successes and
                                                value is not None and not row[missing] else None)
            return result

        return dict(metrics(totals), roles={r: metrics(v) for r, v in roles.items()},
                    successful_issues=successes, legacy_reports=self.legacy,
                    reports=len(self.reports))


def _recommendations(report):
    coverage, signals = report['coverage'], report['signals']
    rows = report['stages'].values()
    tips = []
    if coverage['unscored_merges']:
        tips.append('Sample an ungraded merged PR against the acceptance criteria and record a stage-specific score.')
    if coverage['scores_without_stage']:
        tips.append('Name the graded stage on future scores before comparing roles.')
    if any(row['passed'] < row['scores'] for row in rows):
        tips.append('Check below-threshold grades against the rubric and diff by hand before proposing a prompt change.')
    if signals['ci_waits']:
        tips.append('Inspect pending CI runs and check completion timing before re-running QA. A wait is not a failure of the change.')
    if signals['review_blocks'] or signals['finding_outcomes']:
        tips.append('Manually confirm blocking findings against the spec and reproduce each suspected defect before adding regression tests.')
    if signals['finding_causes'].get('spec-gap'):
        tips.append('Compare spec-gap findings with the original acceptance criteria; propose a missing example for owner review.')
    if any(row['retry_spend']['events'] or row['runner_failures'] for row in rows):
        tips.append('Inspect failed launches separately from review verdicts; check runner logs for a repeatable failure.')
    if (coverage['unlinked_retries'] or coverage['unfinished_retry_sequences'] or any(
            row['unknown_retry_counts'] or row['missing_retry_events'] or row['spend']['unrecorded']
            or row['retry_spend']['unrecorded'] for row in rows)):
        tips.append('Capture tokens and indexed attempts for each dispatch before comparing stage costs.')
    if report['judge_spend']['tokens']['unrecorded']:
        tips.append('Record judge usage separately before estimating the cost of a larger sample.')
    if not tips:
        if rows:
            tips.append('Review a sample against the same rubric next period; confirm regressions manually before changing gates.')
        else:
            tips.append('Check that events are enabled and the selected period includes completed work.')
    return tips


def collect(path, repo, start, end, *, exclude=None):
    """Return aggregate evidence and newest distinct merges in [start, end).

    Only selected identities survive the scan, not records or free text. A
    supplied set receives exact (issue, pr, stage, scorer) keys for valid grades.
    Spend buckets sum recorded tokens only; unrecorded counts missing values.
    """
    if start.utcoffset() is None or end.utcoffset() is None:
        raise ValueError('quality window requires timezone-aware bounds')
    coverage = dict(skipped_lines=0, invalid_timestamps=0, unscoped_events=0, duplicate_merges=0,
                    invalid_merges=0, invalid_scores=0, scores_without_stage=0, unlinked_retries=0,
                    unfinished_retry_sequences=0)
    signals = dict(finding_outcomes={}, finding_causes={}, hand_notes=0, confirmed_defects=None,
                   escaped_defects=None)
    stages = {}
    report = dict(scores=0, coverage=coverage, stages=stages, signals=signals,
                  judge_spend={field: spend() for field in _TOKEN_FIELDS})
    merged, scored = {}, set()
    pending = OrderedDict()
    convergence = _Convergence()
    fold = talos_events.DoneFold()
    fold.pending = OrderedDict()
    states = {}  # the latest state and cause of each head-bound finding
    records = _records(path, repo.lower(), start, end, coverage, convergence.developer)
    for position, (ts, rec) in enumerate(records):
        event, role = rec.get('event'), rec.get('role')
        issue, pr = count(rec.get('issue')), count(rec.get('pr'))
        pair = issue, pr
        if event == 'merged':
            if role != 'orchestrator' or not issue or not pr:
                coverage['invalid_merges'] += 1
                continue
            if pair in merged:
                coverage['duplicate_merges'] += 1
                if merged[pair][0] > ts:
                    continue
            merged[pair] = ts, position
        elif event == 'scorer':
            if _score(rec, pair, report, exclude):
                scored.add(pair)
        elif event == 'hand_note' and role == 'orchestrator':
            signals['hand_notes'] += 1
        elif event == 'finding_outcome' and role == 'orchestrator' and issue and pr:
            convergence.finding(pair, rec)
            stage, task = rec.get('stage'), rec.get('task')
            if stage not in REVIEWS:
                continue
            state = talos_events.finding_state(rec), rec.get('cause')
            if 'task' not in rec:
                _signal(signals, *state)
            elif rec.get('outcome') not in talos_events.NOT_FINDINGS and isinstance(task, str):
                states[pair, stage, task] = state
        elif (issue and (pr or rec.get('pr') is None) and isinstance(role, str) and role in VERDICTS
              and event in (role, 'stage_attempt', 'stage_complete', 'usage')):
            row = _stage(stages, role)
            if event == role:
                _decision(rec, row)
                # A structured decision can repeat the final launch's usage.
                # Only the runner receipt contributes spend for these dispatches.
                if rec.get('source') == 'hand' or (matches(RUN, rec.get('run_id')) and
                                                  matches(DISPATCH, rec.get('dispatch_id'))):
                    continue
            if event in ('stage_complete', role) and not matches(DISPATCH, rec.get('dispatch_id')):
                # Legacy runner usage and its usage-less decision are one run.
                if fold.folds(rec):
                    continue
                if len(fold.pending) > _PENDING_LIMIT:
                    fold.pending.popitem(last=False)
            _launch(rec, row, pending, coverage)
            convergence.launch(role, rec)
    coverage['unfinished_retry_sequences'] += len(pending)
    for state in states.values():
        _signal(signals, *state)
    candidates = sorted(merged, key=merged.get, reverse=True)
    report['merged'] = len(candidates)
    report['convergence'] = convergence.summary(stages, candidates)
    coverage['scored_merges'] = sum(pair in scored for pair in candidates)
    coverage['unscored_merges'] = len(candidates) - coverage['scored_merges']
    for row in stages.values():
        if row['scores']:
            row['mean_score'] = round(row['mean_score'] / row['scores'], 4)
            row['pass_rate'] = round(row['passed'] / row['scores'], 4)
    for field in ('ci_waits', 'manual_approvals', 'runner_failures'):
        signals[field] = sum(row[field] for row in stages.values())
    signals['review_blocks'] = sum(row['blocks'] for row in stages.values())
    report['recommendations'] = _recommendations(report)
    return report, candidates

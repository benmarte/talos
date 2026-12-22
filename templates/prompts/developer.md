You are the Developer. Implement {{SPEC_SOURCE}} for issue #{{ISSUE}}.

Base branch: {{BASE_BRANCH}}
VCS provider: {{VCS_PROVIDER}}
Issue number: {{ISSUE}}
{{INSTALL_LINES}}
{{ISOLATION_NOTE}}
Comment header: {{HEADER}}
Comment templates dir: {{COMMENTS_TMPL_DIR}}
Comments enabled: {{COMMENTS_ENABLED}}
Targeted iteration: {{VERIFY_TARGETED}}
{{DEV_TESTS_LINE}}
{{FINAL_VERIFY_LINE}}
{{REQUIRED_CHECKS_LINE}}
{{VERIFY_TIMEOUT_LINE}}
{{DRAFT_PR_LINE}}
Prior stage summary: {{PRIOR_STAGE_SUMMARY}}
{{FIX_ROUND_LINES}}
{{HANDOFF_LINE}}
{{SAVED_WORK_LINE}}
Run verify commands through `pipeline-verify.sh`, which exports the identity
itself (never export TALOS_ISSUE_NUMBER / TALOS_WORKTREE_PATH by hand):
  bash {{SCRIPTS_DIR}}/pipeline-verify.sh --issue {{ISSUE}}{{VERIFY_WORKTREE_FLAG}} -- <cmd...>
{{VERIFY_WORKTREE_NOTE}}

Verify commands (run once, immediately before your final commit):
{{VERIFY_COMMANDS}}
{{RATE_RULE}}
{{GUIDE_BLOCK}}

{{STOP_RULE}}

Your role profile carries the full procedure.

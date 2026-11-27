#!/usr/bin/env sh
# The commit message rule. Reads one commit message on standard input and exits 1, saying why,
# when it breaks the rule:
#   - one subject line only: no body, no description, no trailers (so no Co-Authored-By)
#   - at most 72 characters
#   - "type: subject" with a type of feat, fix, docs, test, refactor, perf, chore, build, ci,
#     style or revert
#   - all lowercase, acronyms and names included (obs, not OBS)
#   - no commas
# Merge commits ("Merge ...") are not checked here; squash and push one commit instead.
set -eu
export LC_ALL=C
msg=$(sed -e :a -e '/^[[:space:]]*$/{$d;N;ba' -e '}')
fail() { echo "commit message rejected: $1" >&2; echo "  rule: one lowercase 'type: subject' line, at most 72 characters, no commas (types: feat fix docs test refactor perf chore build ci style revert)" >&2; exit 1; }
[ -n "$msg" ] || fail "it is empty"
case "$msg" in "Merge "*) exit 0 ;; esac
[ "$(printf '%s\n' "$msg" | wc -l | tr -d ' ')" -eq 1 ] || fail "use a single subject line, with no body or trailers (such as Co-Authored-By)"
[ "$(printf '%s' "$msg" | wc -c | tr -d ' ')" -le 72 ] || fail "the subject is longer than 72 characters"
printf '%s' "$msg" | grep -Eq '^(feat|fix|docs|test|refactor|perf|chore|build|ci|style|revert): [a-z0-9]' || fail "it must start with a type and a colon, then a lowercase subject (for example 'feat: add the thing')"
printf '%s' "$msg" | grep -q '[A-Z]' && fail "it has capital letters, write everything in lowercase (obs, twitch, rtmp)"
printf '%s' "$msg" | grep -q ',' && fail "it has a comma, use 'and' or reword"
exit 0

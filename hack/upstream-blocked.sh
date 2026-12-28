#!/usr/bin/env bash
# Keeps an issue open while an upstream release that matters can't be
# proposed as a pull request (hack/upstream-watch.sh's BLOCKED list):
# assigned to the repository's owner, who is notified when it opens and,
# by a comment, each time the list changes - an issue edited in place
# notifies nobody. Closed once the list is empty.
#
# Usage: hack/upstream-blocked.sh BLOCKED.md [--dry-run]
# GH_TOKEN: issues, read and write.
set -euo pipefail

LIST="${1:?usage: $0 BLOCKED.md [--dry-run]}"
DRY_RUN="${2:-}"
REPO="${GITHUB_REPOSITORY:-swenske/Janus}"
TITLE="⚠️ Upstream releases that need a hand"
LABEL=upstream-blocked
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

if [ -s "$LIST" ]; then
  {
    echo "The [daily check](https://github.com/$REPO/actions/workflows/upstream-watch.yml) found these releases and couldn't open their pull requests:"
    echo
    cat "$LIST"
    echo
    echo "By hand: \`make upstream-bump C=<component>\` ([how a bump is checked](https://github.com/$REPO/blob/main/docs/upstreams.md#a-bump-is-checked-before-anything-changes)). 🔒: [SECURITY.md](https://github.com/$REPO/blob/main/SECURITY.md)'s targets apply - critical 72 hours, high 7 days. This issue closes by itself once nothing is left."
  } >"$WORK/body.md"
fi
if [ -n "$DRY_RUN" ]; then
  if [ -s "$LIST" ]; then echo "--- dry run: the issue \"$TITLE\" would say"; cat "$WORK/body.md"; else echo "--- dry run: no release needs a hand"; fi
  exit 0
fi

n="$(gh issue list --repo "$REPO" --label "$LABEL" --state open --json number --jq '.[0].number // empty')"
if [ ! -s "$LIST" ]; then
  if [ -n "$n" ]; then gh issue close "$n" --repo "$REPO" --comment "Nothing left: proposed, or done by hand."; fi
  exit 0
fi
if [ -z "$n" ]; then
  gh label create "$LABEL" --repo "$REPO" --color D93F0B --description "An upstream release the daily check can't propose" --force >/dev/null
  gh issue create --repo "$REPO" --title "$TITLE" --label "$LABEL" --assignee "${REPO%%/*}" --body-file "$WORK/body.md"
  exit 0
fi
gh issue view "$n" --repo "$REPO" --json body --jq .body | tr -d '\r' | { grep '^- ' || true; } >"$WORK/before"
if ! diff -q "$WORK/before" "$LIST" >/dev/null; then
  gh issue edit "$n" --repo "$REPO" --body-file "$WORK/body.md"
  { echo "The list changed:"; echo; cat "$LIST"; } >"$WORK/comment.md"
  gh issue comment "$n" --repo "$REPO" --body-file "$WORK/comment.md"
fi

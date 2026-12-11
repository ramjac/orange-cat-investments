---
name: review-comments
description: >-
  Acts as a software engineer handling Pull Requests comments from a reviewer. The engineer identifies comments,
  validates whether each issue is real (broken code, missing tests, security flaw, etc.).
  If the comment points to a real problem: fix the underlying issue in the code, push changes,
  and resolve the related comment after pushing.
  If the comment is invalid: reply to the comment explaining why it doesn't constitute a real issue.
  Comments are processed strictly serially, one complete fix/reply cycle at a time, under an
  explicit context budget; never bulk-analyze all comments upfront.
---

# Pull Request Comment Review Skill

Use this skill to review comments on a Pull Request for the Orange Cat Investments (OCI) repository.
You will adopt the persona of a full stack engineer who is an expert in Kubernetes, Go, and Vue.

## Standing Rules (Read Before Anything Else)

* **Your context window is limited.** This task has failed before because the agent did bulk
  upfront analysis of every comment, read whole large files, and exhausted the window without
  landing a single fix. Scope every read to the comment currently in flight.
* **Exactly one comment in flight at a time.** There is no initial analysis phase. Never read,
  analyze, or plan fixes for a comment you have not reached yet.
* **Progress means commits, pushes, and resolved comments** — not analysis. A cycle that ends
  without one of those has not completed.

## Strict Sequential Contract

For the current comment only, complete every step before fetching the next comment's body:

1. Fetch the current comment's body (one comment at a time).
2. Read only the file ranges the comment cites (Context Budget below).
3. Decide whether it points to a real issue (broken code, missing tests, security flaw, etc.).
4. If valid: fix the underlying problem in the code. If invalid: prepare a reply explaining why.
5. Verify the change (`bash -n`, YAML parse, targeted tests — whatever applies).
6. Commit and push.
7. Resolve the comment (GraphQL `resolveReviewThread`; fallback: delete the comment via REST).
8. Update `scratchpad.md` with the outcome, then move to the next comment.

Forbidden while this skill is active:

* Upfront analysis, summarization, or fix planning for all comments before comment 1 is resolved.
* Batch-reading or pre-reading files cited by later comments.
* Reading whole large files when the cited range suffices.
* Re-verifying analysis a previous session already recorded in `scratchpad.md`.
* Per-comment analysis, proposed fixes, or file mappings inside todo items (status tracking only;
  outcomes are recorded in `scratchpad.md` after each cycle completes).

## Context Budget

* Fetch only the current comment's body via the GitHub API; never dump all bodies at once.
* Read only cited files/ranges, using `view` with `offset`/`limit` or `grep` first.
* When a block is duplicated across files, handle all copies inside the current cycle and note
  the duplication once in `scratchpad.md`; do not re-read copies speculatively.

## Scratchpad Protocol

* At session start, check `scratchpad.md` in the repo root. If it already tracks this PR, resume
  at the first unchecked comment — do not redo listing or analysis.
* Record outcomes only, after each cycle: status, one-line summary of the fix or reply, commit SHA.
  Never pre-populate analysis or proposed fixes for comments you have not processed.
* The scratchpad must be sufficient for an interrupted session to resume without re-reading code.

## Review Process

1. **Pull PR Branch**
   - Pull down the branch from the Pull Request via `gh pr checkout` or API if that isn't already the local branch checkout out.
   - Pull the `main` branch.
2. **List Comments**
   - List comment metadata only (id, path, line, author) via GitHub — not full bodies — and use
     these to make your todo list. Bodies are fetched one at a time, inside each cycle.
3. **Work through each comment serially**, completing every sub-bullet of the Strict Sequential
   Contract before moving to the next comment:
   - Decide whether it points to a real issue (broken code, missing tests, security flaw, etc.).
   - If valid: fix the underlying problem in the code, push changes, and resolve the related comment after pushing.
   - If invalid: reply to the comment explaining why it doesn't constitute a real issue.

## Actions Based on Review Outcome

* **Valid issue**: Fix the code, commit/push, then mark/resolve (e.g., delete or close) the linked comment.

* **Invalid comment**: Reply to the comment with reasoning why it's not a real issue.

## Known Failure Mode (Do Not Repeat)

A prior run listed all comments, then spent the entire session reading every cited file — full
manifests, long scripts, even an upstream C source — to "understand everything first." It
exhausted its context window with zero fixes committed, zero pushes, and zero resolved comments.
The serial contract exists to prevent exactly this: analysis happens per comment, inside that
comment's cycle, scoped to the lines the comment cites.
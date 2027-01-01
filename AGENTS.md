# Repository Agent Instructions

## Required validation workflow

- If work spans multiple independent areas, spawn multiple agents and assign non-overlapping files. Explicitly tell each agent which files are theirs; avoid agents editing the same file. The parent agent integrates shared changes, resolves conflicts, and validates the combined result.
- After finishing **every feature or code change**, run the relevant tests, verify the app in Docker, and immediately commit that feature/change before moving to the next item or reporting completion.
- For web UI or localization changes, rebuild and restart the Docker app with `docker compose up -d --build artex`, then verify the changed behavior in the running app using the browser at `http://localhost:8787` (or the configured Docker port). Do not treat `tsc`, lint, or a local build as a substitute for Docker/browser verification.
- Also run relevant static checks:
  - Web UI: `cd web && npm run test:i18n && npx tsc --noEmit && git diff --check`
  - Backend: `go build ./cmd/artex` and relevant unit tests (e.g., `go test ./server/...`).
- If Docker/browser verification cannot be completed, state the exact blocker and do not claim the task is fully verified.
- Preserve existing Docker data unless the user explicitly authorizes resetting it. Never run destructive volume/data reset commands without explicit approval.

## Localization requirements

### Frontend (Web UI)
- UI localization lives in `web/src/i18n/` (English source text as the translation key, with per-locale JSON dictionaries under `web/src/i18n/locales/`).
- Keep technical terms and the product term “Skills” in English in Vietnamese translations; do not append Vietnamese glosses to technical terms.
- Validate dictionaries and literal `t(...)` call sites with `cd web && npm run test:i18n`.

### Backend (Go Services)
- The backend operates directly and strictly in English (API error messages, logs, trigger headers, validation errors, LLM system prompts, and rule mode command responses).
- Preserve all existing code comments, docstrings, and license headers.

## Test directory and local tooling
- Local browser E2E test scripts (if any) belong in `tests/`.
- Keep `/tests/` in `.gitignore` to prevent committing local test credentials, run logs, or ad-hoc scripts.

## Changelog
- `CHANGELOG.md` must be updated with every release tag and, for feature batches, with each feature commit or batch before it ships.
- Every new entry is written in English following Keep a Changelog (`## [Unreleased]` at the top).

## Git and communication
- Test and commit each feature or fix immediately upon completion (one clean, verified commit per feature/task), rather than batching until the end.
- Commit messages must be written in English and include a clear subject plus a concise body describing the change and relevant behavior/validation.
- Target remote is `origin` (`konanguyen/ARTEX`) on branch `main`.
- Do not push (`git push`) during work; once all requested work is finished and committed, ask the user whether to push.
- Report validation truthfully, distinguishing completed checks from blocked or skipped checks.

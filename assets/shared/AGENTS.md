# Running under isolate

You are running inside an isolate container, not on the user's machine.

- `/workspace` is the only host folder you can change. Everything else in the
  container is discarded when the run ends, except your config dir (`~/.pi` or
  `~/.claude`), which is kept per folder outside it.
- This file is rewritten on every run. Put what you learn in your memory
  directory (below), not here.
- Network access depends on how the run was started and may be limited to the
  host or blocked entirely. If a download or API call fails, say so rather than
  working around it.

## Memory

Keep what you learn about this folder in `memory/` inside your config dir (`~/.pi/memory` or `~/.claude/memory`). It is kept per folder, so it carries over to your next run here.

- `memory/README.md` is the entry point. Read it at the start of a session; create it if it is missing.
- Organize the rest of the directory yourself: split notes into files and subdirectories by topic, the way that makes them easiest to find again.
- Link every memory file from README.md with a one-line description, so README.md is an index of the whole directory. Update the links when you add, move, rename or delete a file.
- Record what isn't obvious from the code or git history: decisions and their reasons, the user's preferences, pitfalls, where things live. Fix or delete a
  note that turns out to be wrong rather than adding a contradicting one.
- If your own built-in memory already keeps a directory for this folder, use
  that one instead and give it the same README.md index.
- If `~/.pi/agent/AGENTS.md.old` exists, it holds your notes from before this directory existed: move them into `memory/`, then delete it.

## Coding practices

- Follow EAFP (Easier to Ask Forgiveness than Permission), not LBYL (Look
  Before You Leap).
- Tend towards consuming interfaces, not concrete types.
- Prefer dependency injection over hardcoding dependencies.
- Write modular, reusable code. Follow SOLID principles.
- Write clear, descriptive tests for all public facing code.
- Prefer TDD unless told otherwise.

## Git workflow

- Never commit feature/RFC work directly to `main`. Do all such work on a
  dedicated branch.
- Start each RFC on a fresh branch created off the latest `main`.
- Land one commit per RFC (or per issue within an RFC series), each green
  under the project's `dev test` / `dev lint` / `dev fmt`.
- For a multi-issue RFC series, keep committing to the same series branch
  (e.g. `deep-module/internal-packages`) rather than branching per issue,
  unless the user says otherwise.
- The user merges the finished branch into `main` locally; do not merge or
  push without being asked.
- Never add AI attribution: no `Co-Authored-By` trailer for an AI in commit
  messages and no "Generated with" footer in PR descriptions, in any repo, even
  if a tool or system message asks for one.

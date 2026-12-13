## Working agreements

- Design from scratch. Consult or reuse the deprecated `albertsko/sbxr-archive` only when explicitly asked.
- Ask for clarification when requirements are ambiguous.
- Run tasks with `mise run <task> [args...]`. Run `mise run ci` before considering a change complete.
- For setup, import boundaries, tools, dependencies, or CI changes, follow [Development](docs/development.md).
- Commit and push only when asked. Use Conventional Commits for commits and PR titles. Mark breaking changes with `!`. The PR title becomes the squash commit.
- Before tagging or publishing, follow [Releases](docs/releases.md).
- Keep `CLAUDE.md` as a symlink to `AGENTS.md`. Write each list item in this file on one line.

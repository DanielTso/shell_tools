# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

@AGENTS.md

The rest of this file is how the owner, Daniel, works on this repo with Claude Code.

## Model routing

Route work by role automatically. Do not ask Daniel to switch models.

| Work | Who | Model |
|---|---|---|
| Talking with Daniel, handing out work, running the gate, merging | Main session | Opus, set in `.claude/settings.json` |
| Briefs, scope, architecture, plans, design changes | `designer` agent | Fable, high |
| Product code, tests, fixing findings | `builder` agent | Sonnet, high |
| Review of code that stops processes, writes PATH or the registry, or runs installers | `reviewer` agent | Opus, high |

- The agent files in `.claude/agents/` set the model and effort. Do not pass a `model` when starting
  these agents, because that would override the file.
- Agents cannot talk to Daniel. Ask Daniel any open question first, and put the answers in the brief.
- Do small things directly: questions, one-line fixes, typos, running a command.
- Daniel's word wins. If Daniel names a model or says to skip a step, do that.

## Order of work

1. `designer` writes the design, and Daniel approves it.
2. `builder` implements it, one builder per tool. Parallel builders each get their own worktree.
3. `reviewer` checks risky code, and `builder` fixes the findings.
4. Daniel tries the tool in Windows Terminal before it counts as done.

Commit to `main` locally. Never push without Daniel's explicit approval.

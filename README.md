# prr

AI-powered pull request reviewer in your terminal. Review diffs, navigate findings, comment, and submit — without leaving the CLI.

Built with Go and [Bubble Tea](https://github.com/charmbracelet/bubbletea). Diffs styled by [delta](https://github.com/dandavison/delta).

![prr demo](docs/demo/demo.gif)

## Prerequisites

- [gh](https://cli.github.com/) (GitHub CLI, authenticated)
- [delta](https://github.com/dandavison/delta) (git-delta); on Linux prr offers to install it. Not needed with `--chroma`
- A model provider: the [`claude` CLI](#claude-code-no-api-key) signed in, or one of the others under [Providers](#providers)
- [Go 1.27+](https://go.dev/dl/), only to build prr yourself

## Install

```bash
curl -fsSL https://andreujuanc.github.io/prr/install.sh | sh
```

The installer ([`site/install.sh`](site/install.sh), served by the project's
[site](https://andreujuanc.github.io/prr/)) runs the same checks as the manual steps below,
but against the release key it fetches from GitHub at that release's tag instead of the one
in your clone. It installs into `~/.local/bin` (`PRR_INSTALL_DIR` overrides; `PRR_VERSION`
picks a release, v1.16.0 or later) and stops at the first failed check. Needs curl and
openssl ≥ 3.

Release binaries are built for Linux (amd64 and arm64) only. On other platforms, use
[`go install`](#build-it-yourself).

**Or by hand**, from the latest release (every merge to `master` is one), checked as
`prr update` checks it: the signature of `SHA256SUMS` against the release key in a clone of
this repository, then the checksum. Needs git, curl and openssl ≥ 3.

```bash
git clone https://github.com/andreujuanc/prr ~/src/prr
src=~/src/prr
arch=$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
gh=https://github.com/andreujuanc/prr/releases
tag=$(curl -fsS -o /dev/null -w '%{redirect_url}' "$gh/latest" | sed 's|.*/tag/||'); echo "$tag"
cd "$(mktemp -d)"
for f in "prr-linux-$arch" SHA256SUMS SHA256SUMS.sig; do curl -fsSLO "$gh/download/$tag/$f"; done
{ printf 'prr release %s\n' "$tag"; cat SHA256SUMS; } > signed
openssl pkeyutl -verify -pubin -inkey "$src/internal/update/release-key.pub" -rawin -in signed -sigfile SHA256SUMS.sig
sha256sum --check --ignore-missing SHA256SUMS
mkdir -p ~/.local/bin && install -m 0755 "prr-linux-$arch" ~/.local/bin/prr && prr --version
```

Run it line by line: stop if `openssl` does not say `Signature Verified Successfully` or
`sha256sum` does not say `OK`. (During a [key rotation](#the-release-key)
`release-key.pub` holds two keys and openssl reads only the first: split the file and try
each, as the installer does.) Releases before v1.16.0 are not signed: neither the installer
nor `prr update` installs them.

### Build it yourself

Via Go (any platform Go supports):

```bash
go install github.com/andreujuanc/prr/cmd/prr@latest
```

Or from source:

```bash
git clone https://github.com/andreujuanc/prr.git
cd prr
go build -o prr ./cmd/prr
```

Such builds report version `dev` (`prr --version`), so prr does not offer updates for them;
`prr update --force` replaces one with the latest release (Linux only).

## Updating

Every merge to `master` is released automatically (`v<VERSION>.<n>`, e.g. `v1.16.3`, see
[Releases](#releases-maintainers)).

```bash
prr update --check   # is there a newer release?
prr update           # install it
prr update --force   # also replace a dev build, or reinstall the same version
```

`prr update` works on Linux only and never downgrades. It replaces the running binary, so
run it with permission to write there. An update is installed only when the release's
`SHA256SUMS.sig` is a valid signature of its `SHA256SUMS` and tag, made with the release key
(prr has its public half built in), and the binary's SHA-256 is the one listed. Only the
release workflow on `master` can sign, so a release published any other way is refused.

When a newer release exists, the TUI's header says so once a PR is open, on the right:
`v1.16.2 → v1.16.3 available: prr update`. It asks GitHub in the background at most every
6 hours, cached in `$XDG_STATE_HOME/prr/update-check.json` (default `~/.local/state`).
Dev builds never check, and `PRR_UPDATE_CHECK=off` turns the check off; `prr update` still
works.

## Setup

Run `prr config` once to choose your models:

```bash
prr config
```

It walks you through picking the **strong** model (deep review, recheck, synthesis) and the **fast** model (discovery and the AOI, areas of interest, pre-scan), and the reasoning effort for Claude Code and Copilot CLI models. If a chosen provider needs credentials it asks for them: an API key for Gemini or OpenAI (checked against the provider before it is accepted), or the GitHub device sign-in for Copilot. It then shows what it will write and saves `~/.config/prr/config.json` only when you pick **Save**. Run it again at any time: your current choices are preselected, and with a working setup you can also just add or replace a provider credential.

prr never writes a config on its own. If no model is configured, or the config is invalid (a model that is unknown or no longer offered, an unknown provider, missing credentials, a provider CLI that isn't installed), `prr`, `prr review` and `prr audit` say what is wrong and tell you to run `prr config`. In a terminal they offer to open the selector right away, where you can save the choice or use it for this run only. Without a terminal (CI) they exit with an error instead; set `PRR_REVIEW_MODEL` and `PRR_AOI_MODEL` there (see [Headless review](#headless-review)). A config in the old single-provider format still loads; it is converted in memory and rewritten in the new format only when you save from `prr config`.

A saved config looks like this:

```json
{
  "strong_model": "claude-code/claude-opus-5-5",
  "fast_model": "claude-code/claude-haiku-5-5",
  "fast_effort": "low"
}
```

| Field | Default | Meaning |
|-------|---------|---------|
| `strong_model` | none, required | Deep review, recheck, synthesis (`provider/model-id`) |
| `fast_model` | none, required | Discovery, AOI pre-scan (`provider/model-id`) |
| `strong_effort`, `fast_effort` | see [below](#reasoning-effort-per-model-slot) | Reasoning effort per slot |
| `post_min_severity` | post everything | Posting threshold for `prr review --post` / `--ci`, see [Headless review](#headless-review) |
| `parallel_reviews` | `3` | Concurrent review calls (TUI and `prr review`) |
| `providers.<name>.api_key` | | API key (not needed for `claude-code`, `copilot-cli`, `opencode`) |
| `providers.<name>.base_url` | | Endpoint override (model IDs outside the list below are then accepted) |
| `providers.<name>.max_turns` | per phase | Tool-loop cap, see [below](#capping-the-tool-loop) |
| `providers.copilot-cli.max_ai_credits` | no cap | AI-credit cap per Copilot CLI call (min 30), see [below](#github-copilot-cli-no-api-key) |
| `theme` | | UI theme, set from the TUI (`T`) |
| `pipes` | | See [Pipe Targets](#pipe-targets) |

Picking a model with `m` in the TUI also saves it here. `PRR_REVIEW_MODEL` and `PRR_AOI_MODEL` (each a bare model ID or a `provider/model-id` ref) override the strong and fast slot for one run and are never saved; with both set to `claude-code`, `copilot-cli` (or `opencode`) models, prr needs no config file at all. `PRR_REVIEW_EFFORT` and `PRR_AOI_EFFORT` do the same for `strong_effort` and `fast_effort`, `PRR_COPILOT_MAX_AI_CREDITS` for `providers.copilot-cli.max_ai_credits`, and `PRR_POST_MIN_SEVERITY` for `post_min_severity`. `PRR_AOI_API_KEY` can supply the fast slot's API key.

### Providers

| Provider | Auth | Models |
|----------|------|--------|
| `claude-code` | the `claude` CLI, signed in | `claude-fable-5-2`, `claude-opus-5-5`, `claude-sonnet-5-5`, `claude-haiku-5-5` (fast slot only) |
| `copilot-cli` | the `copilot` CLI: `COPILOT_GITHUB_TOKEN` / `GH_TOKEN` / `GITHUB_TOKEN` | `gpt-6.2-sol`, `gpt-6.1-sol`, `claude-sonnet-5`, and any other model ID your Copilot plan or org offers |
| `gemini` | `api_key` | `gemini-3.1-pro-preview`, `gemini-3.5-flash`, `gemini-3.1-flash-lite` |
| `openai` | `api_key` | `gpt-5.5`, `gpt-5.5-pro`, `gpt-5.5-instant`, `gpt-5.4`, `gpt-5.3-codex`; `gpt-5.4-mini` and `gpt-5.4-nano` (fast slot only) |
| `github-copilot` | `prr config` (GitHub device sign-in) | `claude-opus-4.6`, `claude-sonnet-4.6`, `gemini-3.1-pro-preview`, `gpt-5.4`, `gpt-5-mini`, `gpt-4.1`, `grok-code-fast-1` |
| `opencode` | the `opencode` CLI (`opencode providers`) | opencode's free models, and Copilot models through opencode's sign-in |

`prr config` lists every model whose provider is usable or can be set up there (providers that still need credentials are marked); `claude-code`, `copilot-cli` and `opencode` models appear only when their CLI is installed. The TUI picker (`m`) lists only providers that already have credentials.

### Claude Code (no API key)

If you have the [`claude` CLI](https://docs.claude.com/claude-code) installed and signed in, prr detects it and needs no API key in `config.json`. Auth is handled by Claude Code itself (subscription, OAuth, or `ANTHROPIC_API_KEY`), which is useful in environments where you can't easily set an Anthropic API key (e.g. Claude Enterprise). The model ID is passed to `claude -p --model` as is.

The provider runs `claude -p` per request in the repository root with a curated read-only toolset (`Read`, `Grep`, `Glob`, plus specific read-only `git` and `gh` subcommands) and `--permission-mode dontAsk`: any other tool call is denied rather than prompted for, so it does not edit files, clone, push or wait on a permission prompt. Allow rules in your own Claude Code settings still apply.

#### Reasoning effort per model slot

Effort (`--effort` for `claude-code`, `--reasoning-effort` for `copilot-cli`) is set per slot, because the two lanes want different depths from the same model:

```json
{
  "strong_model": "claude-code/claude-opus-5-5",
  "strong_effort": "medium",
  "fast_model": "claude-code/claude-opus-5-5",
  "fast_effort": "low"
}
```

Values: `low`, `medium`, `high`, `xhigh`, `max` (`copilot-cli` also takes `none` and `minimal`); `prr config` asks for them when a slot uses `claude-code` or `copilot-cli`. `PRR_REVIEW_EFFORT` / `PRR_AOI_EFFORT` set them for one run without a config file. Both optional — unset leaves the strong slot on prr's per-model default (`medium` for Opus, `low` for Sonnet, the CLI's own default otherwise) and the fast slot on `low`, which a 4-rep AOI benchmark found tied with `medium` on coverage while being cheaper and ~25% quicker. `PRR_CLAUDE_EFFORT` overrides both for `claude-code`.

Effort is the most direct token lever after call count: on Opus 5, low→xhigh moved cost $0.47→$1.05 and wall-clock 282s→564s while must-find recall stayed saturated — only severity accuracy improved (46%→83%).

#### Capping the tool loop

Claude Code runs its own agentic loop per request, and prr issues tens of requests for a large PR — so an uncapped loop is the least predictable part of a review's cost. prr passes `--max-turns` with a per-phase default (30 for deep review and recheck, 8 for the pre-scan). Override it per provider:

```json
{
  "providers": {
    "claude-code": { "use_cli": true, "max_turns": 45 }
  }
}
```

Use `-1` for no cap (the CLI's own behaviour). If a run reports calls that stopped at the cap, those findings came from a cut-short investigation — raise the value. `prr review` prints a per-phase breakdown of calls and tokens (and writes it to the JSON report's `usage` key) so you can see where a review's budget went, split into the fast lane (discovery, classification, pre-scan) and the strong lane (deep review, recheck, synthesis).

### GitHub Copilot CLI (no API key)

The `copilot-cli` provider runs the [GitHub Copilot CLI](https://docs.github.com/copilot/how-tos/copilot-cli) (`npm i -g @github/copilot`, binary `copilot`) once per request, like `claude-code` runs `claude`. It needs no key in `config.json`: the CLI authenticates itself from `COPILOT_GITHUB_TOKEN`, `GH_TOKEN` or `GITHUB_TOKEN` (or `copilot login`). In GitHub Actions the job token with `permissions: copilot-requests: write` bills the organization; see [Automatic reviews on every PR](#automatic-reviews-on-every-pr-github-org-ruleset).

Refs are `copilot-cli/<model-id>`; any model ID your Copilot plan or org policy offers is accepted, the listed ones are only suggestions. Each call runs `copilot` non-interactively in the repository with the prompt on stdin, JSON output, and a read-only toolset (`view`, `grep`, `glob`, and `bash` limited to read-only `git` subcommands; file writes denied, GitHub tokens removed from the shell's environment), without the built-in MCP servers, custom instructions or auto-update. Effort is `--reasoning-effort` (`none`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`; which ones a model supports is up to the model), set per slot as below. `providers.copilot-cli.max_ai_credits` (or `PRR_COPILOT_MAX_AI_CREDITS`) caps each call with `--max-ai-credits` (minimum 30). prr records the tokens and the AI credits each call reports and prints them after a review.

## Usage

```bash
prr 42           # Review PR #42
prr              # Pick from open PRs
prr --debug      # Enable debug logging
prr --chroma     # Experimental built-in diff renderer (no delta needed)
prr review 42    # Headless review, see below
prr audit        # Whole-project audit, see below
prr config       # Choose models and set up provider credentials
prr update       # Install the latest release, see Updating
prr --version    # Print the version
```

Run prr inside a clone of the repository the PR belongs to.

## Modes

prr has three modes. The interactive TUI is the primary one; the headless modes are for CI integration and scheduled audits.

**Interactive TUI** (`prr <PR#>`) — three-pane terminal UI to read diffs, navigate findings, and post review comments without leaving the CLI. See [Features](#features) and [Keybindings](#keybindings).

**Headless review** (`prr review <PR#>`) — runs the full multi-pass review pipeline against a single PR and emits a JSON report. Designed for CI: no TUI and no prompts. See [Headless review](#headless-review).

**Project audit** (`prr audit`) — scans the entire codebase (or a recent slice) for latent issues across configurable categories. Not tied to a PR. See [Project audit](#project-audit).

### Headless review

Runs the same review pipeline as the TUI's `a` key, but headlessly and with JSON export. Typical use: a CI step that uploads the JSON as an artifact or posts findings to a dashboard. It uses the models saved by `prr config`. Without a TTY and without a usable config it exits non-zero with the reason; in CI, set `PRR_REVIEW_MODEL` and `PRR_AOI_MODEL`, which override the config for that run (a config file is then needed only for an API key). In a terminal with no usable config, it offers the model selector first.

```bash
prr review 42 --output=review.json --bug-priors --quiet
```

| Flag | Action |
|------|--------|
| `--output=<path>` | Export report to JSON file |
| `--no-cache` | Ignore cached deep-review results |
| `--no-synthesis` | Skip the synthesis pass (only emit raw findings) |
| `--review-mode=<mode>` | `full` (default) reviews every file; `aoi-only` skips files without AOIs |
| `--bug-priors` | Inject recent fix-shaped commits as known-failure priors |
| `--min-severity=<lvl>` | Drop deep-review findings below `<lvl>` (`critical`, `high`, `medium`, `low`, `nit`) before recheck |
| `--post` | Post the findings to the PR as one GitHub review (a comment, not an approval or rejection) |
| `--yes`, `-y` | Don't ask before `--post` (required without a TTY) |
| `--post-min-severity=<lvl>` | Post findings below `<lvl>` as a collapsed list in the review body instead of inline comments (env `PRR_POST_MIN_SEVERITY`, config `post_min_severity`; default: all inline) |
| `--since=<sha>` | Incremental review: only the PR changes made since commit `<sha>` (which must be an ancestor of the PR head; base-branch merges are left out), with findings limited to those lines. Exits 0 with `nothing new to review since <sha>` when there are none. Runs without the per-PR cache |
| `--ci` | Required-check mode for GitHub Actions: implies `--post --yes`, plain log output, reviews the whole PR once and then each push incrementally, fails closed. See [Automatic reviews on every PR](#automatic-reviews-on-every-pr-github-org-ruleset) |
| `--quiet`, `-q` | Suppress terminal output (use with `--output`) |
| `--debug` | Print LLM tool calls, prompts, and responses to stderr (`PRR_DEBUG_VERBOSE=1` for full prompts) |

The JSON output has these top-level keys: `pr_number`, `pr_title`, `files_reviewed`, `usage` (calls and tokens per phase), `review` (the synthesised result — verdict, summary, findings, missing tests, questions for author, and a per-file `coverage` block), and `deep_findings` (raw AOI-derived findings). The full schema lives in [`internal/state/models.go`](internal/state/models.go).

To review every PR of an organization automatically, as a required check, see [Automatic reviews on every PR](#automatic-reviews-on-every-pr-github-org-ruleset).

### Automatic reviews on every PR (GitHub org ruleset)

`prr review --ci` is built to run as a **required check** on the pull requests of every repository in an organization, from one central workflow, using GitHub Copilot billed to the organization through the job's own token. No per-repo files, no secrets, no personal tokens.

**How it works**

1. Put the workflow below in one repository of the org (e.g. `your-org/prr-review`, file `.github/workflows/prr.yml`). If that repository is private or internal, allow it to be used by the others: its *Settings → Actions → General → Access → Accessible from repositories in the organization*.
2. In the org's *Settings → Rules → Rulesets*, create a branch ruleset targeting the default branch of the repositories to review. Target them by a [custom property](https://docs.github.com/organizations/managing-organization-settings/managing-custom-properties-for-repositories-in-your-organization) (e.g. `prr=true`) so opting a repo in or out is one property change.
3. Enable **Require workflows to pass before merging** and add the central workflow. GitHub now runs it on every PR of every targeted repo, and the PR cannot merge until it passes.
4. Also enable **Require a pull request before merging → Require conversation resolution before merging** in the same ruleset: each inline prr comment (findings at or above `--post-min-severity`) then has to be resolved before merge, while the findings listed in the review body below the threshold don't block.
5. Start with the ruleset's enforcement set to **Evaluate** (reports, doesn't block), check a few runs and their AI-credit usage, then switch to **Active**. Put org admins (or a team) on the ruleset's **bypass list** for fork PRs and emergencies.

Ruleset workflows ignore the `types`, `paths` and `branches` filters of `on: pull_request`: they always run on `opened`, `synchronize` and `reopened`. Don't use `concurrency` with `cancel-in-progress`: a cancelled run is a failed required check. prr already avoids duplicate work (below).

**Prerequisites**

- GitHub Enterprise Cloud organization (required workflows in rulesets and org-billed Copilot for Actions).
- Copilot policy **Allow use of Copilot CLI billed to the organization** enabled for the org.
- The models you pick enabled in the org's Copilot **model policies** (prr accepts any model ID your org offers under `copilot-cli/`).

**The central workflow**

```yaml
name: prr review
on: pull_request

permissions:
  contents: read
  pull-requests: write   # post the review
  copilot-requests: write # Copilot CLI billed to the org via the job token

jobs:
  review:
    runs-on: ubuntu-latest
    timeout-minutes: 60
    steps:
      - uses: actions/checkout@v5
        with:
          fetch-depth: 0
          ref: ${{ github.event.pull_request.head.sha }}

      - name: Install prr
        env:
          PRR_VERSION: vX.Y.Z # pin a release that has --ci
        run: |
          curl -fsSL https://andreujuanc.github.io/prr/install.sh | sh
          echo "$HOME/.local/bin" >> "$GITHUB_PATH"

      - name: Install GitHub Copilot CLI
        run: npm install -g @github/copilot@1.0.121

      - name: Review
        env:
          GH_TOKEN: ${{ github.token }}
          PRR_REVIEW_MODEL: copilot-cli/gpt-6.2-sol
          PRR_AOI_MODEL: copilot-cli/gpt-6.2-sol
          PRR_REVIEW_EFFORT: medium
          PRR_AOI_EFFORT: low
          PRR_POST_MIN_SEVERITY: medium
          # PRR_COPILOT_MAX_AI_CREDITS: "60" # optional per-call cap (min 30)
        run: prr review ${{ github.event.pull_request.number }} --ci
```

The checkout must be the PR head commit (`ref: …head.sha`): the default checkout is a merge commit, and `--ci` refuses to review a checkout that isn't the PR head.

**Behaviour**

- **Full review first, then incremental.** Every review prr posts ends with a hidden marker, `<!-- prr-review head=<sha> -->`. A PR without one gets a full review. On each later push, prr reviews only what changed since the commit in the latest marker (`incremental review of <old>..<new>`), and the posted review starts with ``Incremental review of `<old>..<new>` (N files)``. If the head is the commit already reviewed (e.g. a re-run), the check passes without a new review (`already reviewed`). Only markers in reviews by `github-actions[bot]` count (override with `PRR_CI_REVIEWER`): a marker pasted by anyone else is ignored, so it can't be used to skip or shrink the review.
- **What "changed" means.** Lines that are part of the PR diff (what a full review covers) *and* changed since the last reviewed commit. Code brought in by merging the base branch into the PR is not reviewed, nor are files only touched by that merge. Deleted files have nothing to comment on; a renamed file counts only for the lines edited in it; deleting lines counts as a change next to the gap. Each file's diff is cut down to the hunks holding the new lines, and findings on any other line are dropped. The model also sees prr's earlier inline findings so it doesn't post them again.
- **Nothing new** (the push only merged the base branch, renamed or deleted files, or touched files prr doesn't review): the check passes without posting (`nothing new to review since <sha>`). The marker stays on the older commit, so the next push is diffed from it and still covers everything.
- **Rebase or force-push.** When the last reviewed commit is no longer in the PR's history (or not in the checkout: keep `fetch-depth: 0`), prr reviews the whole PR again and logs why.
- **Earlier comments.** Inline comments on lines that later change become *outdated* on GitHub, but they are still open conversations: with conversation resolution required, they still have to be resolved before merge.
- **Drafts** are skipped (`skipped: draft PR`, check passes). Caveat: after *Ready for review* that green check stays until the next push, so a PR can be marked ready and merged without a prr review; keep code-owner/human review required.
- **Fork PRs fail** the check: the Actions token of a fork PR can neither use Copilot nor post reviews. An admin on the bypass list can merge them.
- **Fail closed.** Any failure — gh/API error, a model call or the synthesis failing, posting failing — fails the check, and nothing partial is posted. Re-run the job to retry.
- **Head moved.** If a new commit is pushed while a review runs, nothing is posted and the run passes (`head moved; newer run will review`): the run for the new commit reviews it.
- A clean PR still gets a short "No findings" review (an incremental one: "No new findings"), so the marker moves to the reviewed head.
- Reviews are posted as `github-actions[bot]`, as a comment (never an approval or a change request).

**Cost**

Each prr model call is one Copilot CLI session, billed in AI credits; the job log ends with the run's credits per lane (`[credits]`). The CLI adds its own system prompt and tool definitions to every call (~20k tokens); after the first call of a run most of that is served from the prompt cache (~10% of the input price), and prr keeps it small and identical across calls (read-only tools only, no MCP servers, no repo instructions). An incremental review costs roughly in proportion to the change it reviews (only the changed files reach the pre-scan, deep review and recheck), plus a fixed overhead per run for discovery (project context, runtime model, PR brief) and synthesis; a push with nothing new makes no model call. The main levers: incremental reviews (the default), skip drafts, a cheaper fast model or a lower `PRR_AOI_EFFORT` for the pre-scan, `PRR_REVIEW_EFFORT` for deep review, and `PRR_COPILOT_MAX_AI_CREDITS` as a per-call safety cap (the CLI minimum is 30; a call that hits it fails the check).

### Project audit

Runs a full-project pass without a PR. Useful for periodic codebase health checks, onboarding audits, or measuring the impact of a refactor. It picks its models like `prr review`: from `prr config`, or `PRR_REVIEW_MODEL` / `PRR_AOI_MODEL`.

```bash
prr audit --focus=security,correctness --audit-recent=30
```

| Flag | Action |
|------|--------|
| `--focus=<cats>` | Comma-separated categories to focus on (default: all) |
| `--exclude=<globs>` | Additional exclude patterns |
| `--include=<globs>` | Force-include patterns (override exclusions) |
| `--max-reviews=<n>` | Cap on Phase 3 review calls |
| `--concurrency=<n>` | Per-phase parallelism cap (default 5) |
| `--output=<path>` | Export report (`.json` or `.md`) |
| `--no-cache` | Ignore cached results, re-audit everything |
| `--no-synthesis` | Skip Phase 4 executive summary |
| `--file=<path>` | Restrict audit to a single file (relative to repo root) |
| `--audit-recent=<n>` | Restrict audit to files touched in the last N commits |
| `--sibling-cluster` | Enable Phase 2.5 sibling-outlier detection (experimental) |
| `--bug-priors` | Inject recent fix-shaped commits as known-failure priors |
| `--min-severity=<lvl>` | Drop deep-review findings below `<lvl>` (`critical`, `high`, `medium`, `low`, `nit`) before recheck |
| `--quiet`, `-q` | Suppress terminal output (use with `--output`) |
| `--debug` | Print LLM tool calls, prompts, and responses to stderr (`PRR_DEBUG_VERBOSE=1` for full prompts) |

**Available categories:** `authentication`, `authorization`, `input-validation`, `data-integrity`, `cryptography`, `error-handling`, `concurrency`, `external-io`, `financial`, `configuration`, `api-design`, `resource-management`, `testing`, `test-coverage`, `correctness`, `design`, `performance`, `readability`, `cross-cutting`, `observability`, `web-security`, `malicious-code`, `ai-slop`.

**Cache invalidation.** The deep-review and recheck cache keys hash the prompts, the runtime model, and (when `--bug-priors` is enabled) the bug-priors content. Prompt edits and new fix-shaped commits automatically invalidate stale entries on the next run; no manual cache flush needed.

## Features

**Three-pane layout** — file tree, diff viewer, and AI panel side by side.

**AI-powered review** — Multi-pass batch review with structured findings. The AI reads diffs, uses tools (grep, git blame, read file), and produces a prioritized list of issues with severity ratings and a recommended verdict.

**Inline findings** — AI review findings render as severity-colored boxes directly in the diff view, positioned below their target lines. Toggle with `F`. Findings are sorted by severity (critical first) and support file-level, right-side, and left-side placement.

**GitHub Actions status** — The file tree shows an "Actions" entry with a live status dot (green/red/yellow). Select it to see workflow runs, jobs, and steps in the diff pane. Active runs poll every 15 seconds automatically.

**Publish findings** — Post individual findings as GitHub line comments (`c`), submit all findings as a batch GitHub Review (`C`), or post as a general PR comment (`g`). Confirmation modals prevent accidental submissions.

**Pipe to external tools** — Send findings to external processes (linters, ticket systems, Slack bots) configured in your config file. Pipe targets receive structured JSON, markdown, or plain text via stdin.

**Review workflow** — Track file review status, navigate between unreviewed files, and submit the AI's summary to GitHub as your review with its approve/comment/request-changes verdict (`Ctrl+S`).

**Inline comments** — Position cursor on any diff line and press `c` to leave a review comment directly on the PR.

**Chat** — Ask follow-up questions about any file or the PR as a whole. The AI has access to the full codebase via tools.

**Fix with OpenCode** — Press `f` on a finding to have [opencode](https://opencode.ai) fix it in the background. Running fixes show in the AI panel's Tasks tab. Needs the `opencode` CLI.

**Git blame** — Press `b` in the diff to show who last touched each line.

**Model switching** — Press `m` to switch the strong and fast models on the fly. Choice is persisted to config.

**Themes** — Press `T` to pick a theme, previewed live and persisted to config.

**Smart caching** — Per-file review findings are cached. Re-running a review only re-analyzes changed files. Stale reviews are detected and flagged.

**Refresh from origin** — Press `o` to pull the latest changes without restarting.

## Keybindings

### Global

| Key | Action |
|-----|--------|
| `Tab` / `Shift+Tab` | Cycle panes |
| `Ctrl+A` | Toggle AI panel |
| `Ctrl+B` | Toggle file panel |
| `a` | AI review (file or full PR) |
| `A` | Force re-review (ignore cache) |
| `Ctrl+S` | Submit the review (AI verdict and summary) to GitHub |
| `m` | Switch model |
| `T` | Switch theme |
| `F1` | Help, for where you are (works everywhere, also while typing) |
| `?` | Help (not on the Chat tab, where it is typed) |
| `F2` | Mouse capture off / on: off lets the terminal select and copy text |
| `q` / `Ctrl+C` | Quit (`q` not in the AI panel) |

`a`, `A`, `m` and `T` work outside the AI panel.

Mouse: a click focuses the pane under the pointer (on a file list row it also opens that file or folder), the wheel scrolls the pane under the pointer (over the file list it moves the cursor, as `j` / `k` do). Long help and error windows scroll with `j` / `k`, `PgDn` / `PgUp` or the wheel; `Esc` closes them. Errors flashed in the footer (in red) stay up until `Esc` or a few seconds pass.

### File List

| Key | Action |
|-----|--------|
| `j` / `k` | Navigate files |
| `PgDn` / `PgUp` | Page down / up |
| `Home` / `End` | First / last row |
| `Enter` | Open file in the diff / expand directory |
| `l` / `h` | Expand directory / go to parent |
| `Space` | Toggle reviewed status |
| `r` | Hide/show reviewed files |
| `n` / `p` | Next / previous unreviewed |
| `o` | Refresh PR from origin |

### Diff

| Key | Action |
|-----|--------|
| `j` / `k` | Move cursor |
| `G` / `g` | Jump to bottom / top |
| `Ctrl+D` / `Ctrl+U` | Half-page down / up (also `d` / `u`) |
| `PgDn` / `PgUp` | Page down / up (also `Ctrl+F` / `f` for down) |
| `+` / `-` | More / less context lines |
| `Space` | Toggle reviewed status |
| `n` / `p` | Next / previous unreviewed |
| `]` / `[` | Next / previous hunk |
| `}` / `{` | Next / previous finding (in this file while inline findings are shown, then in the next file) |
| `c` | Comment on line (`Ctrl+S` posts, `Esc` cancels) |
| `F` | Toggle inline findings |
| `b` | Toggle git blame |
| `Esc` | Back to the review panel (after jumping to a finding) |

In the Actions view: `j` / `k` move, `Enter` expands a run, `r` refreshes.

### AI Panel

The AI panel has Review, Tasks and Chat tabs. `]` / `[` cycle them once there is a review or a task; on the Chat tab they cycle while the input is empty and are typed as text once you have started a message. Sending a chat message switches to Chat. `PgDn` / `PgUp` scroll.

**Review tab**

| Key | Action |
|-----|--------|
| `j` / `k` | Navigate findings |
| `l` / `h` | Expand / collapse finding |
| `Enter` | Jump to finding in diff |
| `Space` | Toggle finding resolved |
| `c` | Post finding as line comment |
| `C` | Submit all findings as GitHub Review |
| `g` | Post finding as PR comment |
| `f` | Fix with OpenCode |
| `\|` | Pipe finding to first configured target |
| `x` | Open action menu (all publish/pipe options) |

**Tasks tab**

| Key | Action |
|-----|--------|
| `j` / `k` | Navigate tasks |
| `Enter` | Show task output in the diff pane (`Esc` there returns) |
| `d` | Cancel running task (asks first) |
| `x` | Remove finished task |
| `Ctrl+O` | Answer a waiting OpenCode permission or question (the footer shows when one waits) |

**Chat tab**

| Key | Action |
|-----|--------|
| `Enter` | Send message |
| `Esc` | Stop the answer being streamed |
| `Ctrl+K` | Clear chat history (press twice) |
| `]` / `[` | Next / previous tab (when the input is empty) |

## Custom Instructions

Add project-specific review instructions that get included in every AI review:

```
.prr/instructions.md          # preferred
.github/prr-instructions.md   # alternative
```

Example:

```markdown
- This project uses the repository pattern; data access should go through repository interfaces
- Error handling must use wrapped errors with fmt.Errorf("context: %w", err)
- All public functions need doc comments
```

## Model Configuration

Per-model tuning is built in. To override it, create `~/.config/prr/models.json` (prr never creates it); an entry replaces the built-in one for that model ID:

```json
{
  "gemini-3.1-pro-preview": {
    "max_output_tokens": 65536,
    "temperature": 0.1,
    "thinking_budget": { "review": 32768, "chat": 2048, "fast": 1024 },
    "aoi_context_lines": 10
  }
}
```

`thinking_budget` is per use: `review` (deep review, recheck, synthesis), `chat`, and `fast` (discovery, AOI pre-scan); `0` disables thinking. `aoi_context_lines` is the diff context the AOI pre-scan sees (default 3). The models you can pick are listed under [Providers](#providers).

## Pipe Targets

Configure external processes to receive findings via stdin. Add a `pipes` array to `~/.config/prr/config.json`:

```json
{
  "pipes": [
    {
      "name": "Create JIRA ticket",
      "command": "jira-create",
      "args": ["--project", "BACKEND"],
      "format": "json"
    },
    {
      "name": "Notify Slack",
      "command": "slack-notify",
      "args": ["--channel", "#code-review"],
      "format": "markdown"
    }
  ]
}
```

Supported formats:
- `json` — structured payload with file, line, severity, category, title, detail, suggestion, repo_root
- `markdown` — formatted heading, metadata, and detail sections
- `text` — compact plain text summary

Pipe targets appear in the action menu (`x`) and can be triggered directly with number keys (`1`, `2`, ...) when the menu is open.

## Files Excluded from AI Review

prr automatically skips files that aren't useful for code review:

- **Binary files** — images, fonts, archives, compiled artifacts
- **Generated files** — lock files, `.min.js`, `.pb.go`, `.gen.go`
- **Large diffs** — files with diffs exceeding 100KB
- **Vendored code** — `vendor/`, `node_modules/`

Excluded files still appear in the file tree (dimmed with a tag) but aren't sent to the AI.

## State

Review state lives in the repository's git directory, under `pr-tui/`: per PR at `.git/pr-tui/<pr_number>.json` in a normal clone. This includes review status per file, cached AI findings, and chat history. Each finished review and audit also saves a JSON snapshot under `pr-tui/reviews/` and `pr-tui/audits/` there. In a linked worktree (`git worktree add`) the git directory is that worktree's own (`git rev-parse --git-dir`, under `.git/worktrees/`), so state is not shared between worktrees and is removed with the worktree. State is never committed.

## Troubleshooting

If prr misbehaves — hangs during a phase, returns empty findings, or
crashes — the steps below collect the data needed to diagnose it.

### Debug log

Every run writes to `~/.cache/prr/debug.log`. It captures cache misses,
batch retries, parse failures with response prefixes, AOI routing, and
any warnings emitted by the pipeline. The file is append-only across
runs, so timestamps matter.

```bash
# Last 200 lines of the most recent activity
tail -200 ~/.cache/prr/debug.log
```

For verbose output, pass `--debug` on the command line. Extra detail
from the agent loop (per-round LLM calls, tool calls, tool results)
goes to the same file.

### Capturing a hang without killing the process

If prr appears stuck in a phase, send `SIGUSR1` to dump every
goroutine's stack to a file. The process keeps running and the file is
readable while it's open. You can dump as many times as you like —
each dump gets its own timestamp.

```bash
# In another terminal:
kill -USR1 $(pgrep -f 'prr')

# Find the latest dump:
ls -ltr ~/.cache/prr/goroutines-*.txt | tail -1
```

The dump shows which goroutine is doing what. The ones to look at:

- A goroutine in `parseSSEStream` → `http2pipe.Read` is actively
  receiving from the model.
- A goroutine in `http2ClientConn.roundTrip` with no body read going
  means we sent the request and never got a response — likely an
  upstream silent hang. For Gemini, `ResponseHeaderTimeout` (20s
  default) should turn this into a fast retry.
- Multiple goroutines parked in `sync.WaitGroup.Wait` are the
  orchestration layer waiting on those workers above.

### Parse failures

When the AI's response can't be parsed as JSON, the log records the
first 500 chars of the response so you can see what the model
actually said. Look for lines like:

```
Warning: failed to parse batch JSON: invalid character 'm' looking for beginning of value — response prefix: "my analysis ..."
```

This tells you whether the model went conversational, hit a refusal,
returned markdown without code fences, or something else — the fix
depends on which.

### What to share when reporting an issue

1. `~/.cache/prr/debug.log` (or just the last few hundred lines around
   the failure).
2. The most recent `~/.cache/prr/goroutines-*.txt` if the run hung.
3. The exact command you ran (`prr 42 --no-cache`, etc.).
4. Your model selection (`claude-code/claude-opus-5-5`, etc.) — visible in the
   first lines of debug.log.

That set is enough to reconstruct what happened without needing your
repo content.

## Roadmap

Ideas we want to build but haven't yet.

- **Incremental re-review on push.** When a branch that's already been reviewed gets a new commit, prr re-uses the prior run's findings: marks which ones the new commit resolved, which still stand, and only spends model time on what actually changed plus any newly introduced issues. Needs per-branch finding persistence and stable IDs that survive line shifts.

## Releases (maintainers)

Every merge to `master` that changes more than docs is released automatically by
`.github/workflows/release.yml`. After the tests (`ci.yml`), three jobs run, each on its own
runner:

- **build** numbers the release, builds static `prr-linux-amd64` and `prr-linux-arm64` with
  the version built in (Go from `go.mod`'s `toolchain` line) and writes `SHA256SUMS`. It has
  no secrets.
- **sign** is the only job that gets the signing key. It never sees the Go toolchain or the
  binaries: it takes `SHA256SUMS` alone and signs it (`SHA256SUMS.sig`,
  `.github/sign-release.sh`).
- **publish** checks the binaries against the signed `SHA256SUMS` and the signature against
  `release-key.pub`, attests the build's provenance and publishes GitHub release
  `v<VERSION>.<n>`. It has the write token but not the key.

`VERSION` holds MAJOR.MINOR (`1.16`), and each release takes the next patch number. To
start `v1.17.0`, raise `VERSION` in a PR.

The site (`site/`: the page and `install.sh`) is published to GitHub Pages by
`.github/workflows/pages.yml` when a push to `master` changes it. Once: Settings → Pages →
Source: **GitHub Actions**.

### The release key

Releases are signed with an Ed25519 key. Its public half is
`internal/update/release-key.pub`, built into prr. Its private half exists only as the
secret `RELEASE_SIGNING_KEY` of the repository's `release` environment, which only `master`
may use, and which only the `sign` job reads. Workflows on other branches, PRs included,
never see it. Each signature is checked against `release-key.pub` before the release is
published.

Set it up once, on your own machine:

1. `openssl genpkey -algorithm ed25519 -out prr-release.pem && chmod 600 prr-release.pem`
2. `openssl pkey -in prr-release.pem -pubout` prints the public key: it goes into
   `internal/update/release-key.pub`, in a PR.
3. On GitHub, go to Settings → Environments → **New environment** `release`. Under
   **Deployment branches and tags**, choose **Selected branches and tags** and add `master`.
   Under **Environment secrets**, add `RELEASE_SIGNING_KEY` with the whole contents of
   `prr-release.pem`. It must be an environment secret, not a repository secret: workflows
   on any branch can read repository secrets.
4. Keep `prr-release.pem` in your password manager, then delete the file.

`release-key.pub` may hold several keys: prr and the installer accept a release signed by
any of them.

**Planned rotation** (the old key is still safe): make a new key and add its public half to
`release-key.pub` next to the old one, while releases are still signed with the old key.
Once that release has been out long enough for users to `prr update` to it, swap the secret
for the new key. Later, remove the old public key. Copies of prr that skipped the two-key
releases trust only the old key and refuse the new signatures: reinstall those
([Install](#install)).

**Lost or leaked key**: do not keep the old key trusted. Make a new one, replace the old
public key in `release-key.pub` with the new one (remove the old one: a leaked key left
there would still be accepted), swap the secret, and cut a release. Then tell users that
every prr installed before that release must be reinstalled with the installer or by hand
([Install](#install)): `prr update` refuses the new signature, and the key built into those
copies would still accept a release signed with the leaked one.

## License

MIT

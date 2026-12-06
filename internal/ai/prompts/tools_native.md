## Tools

Use your own tools, read-only. Your working directory is this repository's local git checkout, but the checked-out files may not be the PR's code. When the PR context gives `origin/...` refs (`Base:` and `Head:`), read the PR through them:

- file at head: `git show <head>:<path>` (at base: `git show <base>:<path>`)
- diff: `git diff <base>...<head> -- <path>`
- search: `git grep <pattern> <head>`
- PR and its comments: `gh pr view <N> --comments`; inline review comments: `gh api repos/{owner}/{repo}/pulls/<N>/comments` (type `{owner}/{repo}` as is)

Never clone, fetch or modify anything: the checkout and these read-only commands are all you need.

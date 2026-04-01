# prfileschanged

`prfileschanged` is a small Go command line tool for turning a GitHub pull request into a reviewable directory tree on disk.

It is designed for large PRs where reading changes file-by-file in GitHub is awkward. The tool checks out the PR, compares it to the PR base branch, and writes files under `./prfileschanged/` that describe the change set.

## What It Does

Given:

```bash
prfileschanged gh pr checkout 1119
```

The tool will:

1. Run `gh pr checkout 1119`
2. Compare the checked out PR against its GitHub base branch
3. Create a `prfileschanged/` directory in the current repo
4. Write change artifacts that mirror the PR's "Files changed" view

Artifact rules:

- Added files are written with their checked out content
- Modified files are written as `<path>.diff`
- Deleted files are written as empty `<path>.deleted` files
- Pure renames are written as empty `<path>.renamed` files
- Renames with content changes are written as `<path>.diff`
- Binary modified files are written as `<path>.diff.bin`

If `gh pr checkout` reports a non-fast-forward checkout, `prfileschanged` can prompt to retry with `--force`. You can also pass `--force` explicitly at the end of the checkout command.

## Install

With Go installed:

```bash
go install github.com/chrisberkhout/prfileschanged@latest
```

This installs the `prfileschanged` binary into your Go bin directory.

## Requirements

- Go 1.23 or newer to build/install
- `git`
- [GitHub CLI](https://cli.github.com/) (`gh`)
- A local clone of the repo you want to inspect

## Usage

Show help:

```bash
prfileschanged help
```

Check out a PR and generate change artifacts:

```bash
prfileschanged gh pr checkout 1119
```

Overwrite an existing `./prfileschanged` output directory without prompting:

```bash
prfileschanged --overwrite gh pr checkout 1119
```

Force the underlying `gh pr checkout` immediately:

```bash
prfileschanged gh pr checkout 1119 --force
```

Show the tool version:

```bash
prfileschanged version
```

## Development

Run tests:

```bash
make test
```

Generate coverage reports:

```bash
make coverage
```

This writes:

- `coverage.out` as the raw Go coverage profile
- `coverage.txt` as the function-level coverage summary
- `coverage.html` as the HTML coverage report

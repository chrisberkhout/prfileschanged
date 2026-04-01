package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRunGeneratesArtifactsForPRChanges(t *testing.T) {
	repo := setupOfflinePRRepo(t)
	installFakeGH(t, repo, false)

	t.Chdir(repo.WorkTree)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	err := run([]string{"gh", "pr", "checkout", "1119"}, strings.NewReader(""), &stdout, &stderr)
	if err != nil {
		t.Fatalf("run returned error: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	}

	mergeBase := strings.TrimSpace(runGit(t, repo.WorkTree, "merge-base", "HEAD", "origin/main"))
	outputRoot := filepath.Join(repo.WorkTree, outputDirName)

	assertFileContent(t, filepath.Join(outputRoot, "dir", "added.txt"), []byte("added file\n"))
	assertEmptyFile(t, filepath.Join(outputRoot, "deleted.txt.deleted"))
	assertEmptyFile(t, filepath.Join(outputRoot, "renamed.txt.renamed"))

	modifiedDiff := runGitBytes(t, repo.WorkTree, "diff", "--find-renames", mergeBase, "HEAD", "--", "modified.txt")
	assertFileContent(t, filepath.Join(outputRoot, "modified.txt.diff"), modifiedDiff)

	renameModifiedDiff := runGitBytes(t, repo.WorkTree, "diff", "--find-renames", mergeBase, "HEAD", "--", "rename-mod-old.txt", "renamed-mod.txt")
	assertFileContent(t, filepath.Join(outputRoot, "renamed-mod.txt.diff"), renameModifiedDiff)

	binaryDiff := runGitBytes(t, repo.WorkTree, "diff", "--binary", "--summary", "--find-renames", mergeBase, "HEAD", "--", "bin.dat")
	assertFileContent(t, filepath.Join(outputRoot, "bin.dat.diff.bin"), binaryDiff)

	expectedLines := []string{
		"Wrote a version of PR changes into " + outputRoot,
		"Added            as <path>:           1",
		"Modified         as <path>.diff:      2",
		"Binary modified  as <path>.diff.bin:  1",
		"Deleted          as <path>.deleted:   1",
		"Renamed          as <path>.renamed:   1",
	}
	for _, line := range expectedLines {
		if !strings.Contains(stdout.String(), line) {
			t.Fatalf("expected summary line %q in stdout.\ngot:\n%s", line, stdout.String())
		}
	}
}

func TestRunRetriesCheckoutWithForceAfterPrompt(t *testing.T) {
	repo := setupOfflinePRRepo(t)
	logPath := installFakeGH(t, repo, true)

	oldInteractive := isInteractiveFn
	isInteractiveFn = func(io.Reader) bool { return true }
	defer func() {
		isInteractiveFn = oldInteractive
	}()

	t.Chdir(repo.WorkTree)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	err := run([]string{"gh", "pr", "checkout", "1119"}, strings.NewReader("y\n"), &stdout, &stderr)
	if err != nil {
		t.Fatalf("run returned error: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	}

	logData, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read gh log: %v", err)
	}
	logText := string(logData)
	if !strings.Contains(logText, "pr checkout 1119\n") {
		t.Fatalf("expected initial checkout attempt in log, got:\n%s", logText)
	}
	if !strings.Contains(logText, "pr checkout 1119 --force\n") {
		t.Fatalf("expected forced checkout retry in log, got:\n%s", logText)
	}
	if !strings.Contains(stdout.String(), "Retry with --force?") {
		t.Fatalf("expected force retry prompt in stdout, got:\n%s", stdout.String())
	}
}

func TestRunUsesExplicitCheckoutForce(t *testing.T) {
	repo := setupOfflinePRRepo(t)
	logPath := installFakeGH(t, repo, true)

	t.Chdir(repo.WorkTree)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	err := run([]string{"gh", "pr", "checkout", "1119", "--force"}, strings.NewReader(""), &stdout, &stderr)
	if err != nil {
		t.Fatalf("run returned error: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	}

	logData, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read gh log: %v", err)
	}
	logLines := splitNonEmptyLines(string(logData))
	var checkoutLines []string
	for _, line := range logLines {
		if strings.HasPrefix(line, "pr checkout") {
			checkoutLines = append(checkoutLines, line)
		}
	}
	if len(checkoutLines) != 1 {
		t.Fatalf("expected exactly one checkout invocation, got %d:\n%s", len(checkoutLines), strings.Join(checkoutLines, "\n"))
	}
	if checkoutLines[0] != "pr checkout 1119 --force" {
		t.Fatalf("expected forced checkout invocation, got %q", checkoutLines[0])
	}
	if strings.Contains(stdout.String(), "Retry with --force?") {
		t.Fatalf("did not expect retry prompt when --force was supplied:\n%s", stdout.String())
	}
}

func TestRunFailsWhenGHAreMissing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PATH empty semantics differ on Windows")
	}

	repo := setupOfflinePRRepo(t)
	t.Chdir(repo.WorkTree)
	t.Setenv("PATH", "")

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	err := run([]string{"gh", "pr", "checkout", "1119"}, strings.NewReader(""), &stdout, &stderr)
	if err == nil {
		t.Fatal("expected missing gh error")
	}
	if !strings.Contains(err.Error(), "GitHub CLI `gh` is not available in PATH") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRunFailsWhenGitIsMissing(t *testing.T) {
	repo := setupOfflinePRRepo(t)
	ghBinDir := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(ghBinDir, 0o755); err != nil {
		t.Fatalf("mkdir gh bin dir: %v", err)
	}
	writeFile(t, filepath.Join(ghBinDir, "gh"), []byte("#!/bin/sh\nexit 0\n"))
	if err := os.Chmod(filepath.Join(ghBinDir, "gh"), 0o755); err != nil {
		t.Fatalf("chmod gh stub: %v", err)
	}

	t.Chdir(repo.WorkTree)
	t.Setenv("PATH", ghBinDir)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	err := run([]string{"gh", "pr", "checkout", "1119"}, strings.NewReader(""), &stdout, &stderr)
	if err == nil {
		t.Fatal("expected missing git error")
	}
	if !strings.Contains(err.Error(), "git is not available in PATH") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRunFailsOutsideGitRepo(t *testing.T) {
	dir := t.TempDir()
	installFakeGH(t, offlineRepo{}, false)

	t.Chdir(dir)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	err := run([]string{"gh", "pr", "checkout", "1119"}, strings.NewReader(""), &stdout, &stderr)
	if err == nil {
		t.Fatal("expected non-repo error")
	}
	if !strings.Contains(err.Error(), "current directory is not a git repository") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPrepareOutputDirPromptsAndClearsOnYes(t *testing.T) {
	outputDir := filepath.Join(t.TempDir(), outputDirName)
	writeFile(t, filepath.Join(outputDir, "stale.txt"), []byte("stale\n"))

	oldInteractive := isInteractiveFn
	isInteractiveFn = func(io.Reader) bool { return true }
	defer func() {
		isInteractiveFn = oldInteractive
	}()

	var stdout bytes.Buffer
	err := prepareOutputDir(outputDir, false, strings.NewReader("y\n"), &stdout)
	if err != nil {
		t.Fatalf("prepareOutputDir returned error: %v", err)
	}
	if !strings.Contains(stdout.String(), "Clear it?") {
		t.Fatalf("expected clear prompt, got %q", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(outputDir, "stale.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected stale file to be removed, stat err=%v", err)
	}
}

func TestPrepareOutputDirPromptsAndAbortsOnNo(t *testing.T) {
	outputDir := filepath.Join(t.TempDir(), outputDirName)
	writeFile(t, filepath.Join(outputDir, "stale.txt"), []byte("stale\n"))

	oldInteractive := isInteractiveFn
	isInteractiveFn = func(io.Reader) bool { return true }
	defer func() {
		isInteractiveFn = oldInteractive
	}()

	var stdout bytes.Buffer
	err := prepareOutputDir(outputDir, false, strings.NewReader("n\n"), &stdout)
	if err == nil {
		t.Fatal("expected abort error")
	}
	if err.Error() != "aborted" {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(outputDir, "stale.txt")); statErr != nil {
		t.Fatalf("expected stale file to remain, stat err=%v", statErr)
	}
}

func TestPrepareOutputDirRequiresOverwriteWhenNonInteractive(t *testing.T) {
	outputDir := filepath.Join(t.TempDir(), outputDirName)
	writeFile(t, filepath.Join(outputDir, "stale.txt"), []byte("stale\n"))

	oldInteractive := isInteractiveFn
	isInteractiveFn = func(io.Reader) bool { return false }
	defer func() {
		isInteractiveFn = oldInteractive
	}()

	var stdout bytes.Buffer
	err := prepareOutputDir(outputDir, false, strings.NewReader(""), &stdout)
	if err == nil {
		t.Fatal("expected overwrite guidance error")
	}
	if !strings.Contains(err.Error(), "rerun with --overwrite") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPrintSummaryOmitsBinaryLineAndNarrowsColumns(t *testing.T) {
	var stdout bytes.Buffer

	printSummary(&stdout, "/tmp/example/prfileschanged", artifactSummary{
		Added:    18,
		Modified: 29,
		Deleted:  4,
		Renamed:  0,
	})

	expected := strings.Join([]string{
		"Wrote a version of PR changes into /tmp/example/prfileschanged",
		"",
		"Added    as <path>:           18",
		"Modified as <path>.diff:      29",
		"Deleted  as <path>.deleted:    4",
		"Renamed  as <path>.renamed:    0",
		"",
	}, "\n")
	if stdout.String() != expected {
		t.Fatalf("unexpected summary output.\nwant:\n%s\ngot:\n%s", expected, stdout.String())
	}
}

type offlineRepo struct {
	OriginBare string
	SeedRepo   string
	WorkTree   string
	BaseSHA    string
}

func setupOfflinePRRepo(t *testing.T) offlineRepo {
	t.Helper()

	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	seed := filepath.Join(root, "seed")
	work := filepath.Join(root, "work")

	runCmdOrFail(t, root, "git", "init", "--bare", origin)
	runCmdOrFail(t, root, "git", "clone", origin, seed)

	runCmdOrFail(t, seed, "git", "checkout", "-b", "main")
	writeFile(t, filepath.Join(seed, "modified.txt"), []byte("before\n"))
	writeFile(t, filepath.Join(seed, "deleted.txt"), []byte("delete me\n"))
	writeFile(t, filepath.Join(seed, "rename-old.txt"), []byte("rename only\n"))
	writeFile(t, filepath.Join(seed, "rename-mod-old.txt"), []byte("rename and change\n"))
	writeFile(t, filepath.Join(seed, "bin.dat"), []byte{0x00, 0x01, 0x02, 0x03})
	runCmdOrFail(t, seed, "git", "add", ".")
	runCmdOrFail(t, seed, "git", "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "base")
	baseSHA := strings.TrimSpace(runGit(t, seed, "rev-parse", "HEAD"))
	runCmdOrFail(t, seed, "git", "push", "-u", "origin", "main")
	runCmdOrFail(t, root, "git", "--git-dir", origin, "symbolic-ref", "HEAD", "refs/heads/main")

	runCmdOrFail(t, seed, "git", "checkout", "-b", "feature/pr1119")
	writeFile(t, filepath.Join(seed, "modified.txt"), []byte("after\n"))
	writeFile(t, filepath.Join(seed, "dir", "added.txt"), []byte("added file\n"))
	if err := os.Remove(filepath.Join(seed, "deleted.txt")); err != nil {
		t.Fatalf("remove deleted.txt: %v", err)
	}
	if err := os.Rename(filepath.Join(seed, "rename-old.txt"), filepath.Join(seed, "renamed.txt")); err != nil {
		t.Fatalf("rename pure file: %v", err)
	}
	if err := os.Rename(filepath.Join(seed, "rename-mod-old.txt"), filepath.Join(seed, "renamed-mod.txt")); err != nil {
		t.Fatalf("rename modified file: %v", err)
	}
	writeFile(t, filepath.Join(seed, "renamed-mod.txt"), []byte("rename and change\nwith extra line\n"))
	writeFile(t, filepath.Join(seed, "bin.dat"), []byte{0x00, 0x01, 0x02, 0x04})
	runCmdOrFail(t, seed, "git", "add", "-A")
	runCmdOrFail(t, seed, "git", "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "feature")
	runCmdOrFail(t, seed, "git", "push", "-u", "origin", "feature/pr1119")

	runCmdOrFail(t, root, "git", "clone", "--branch", "main", origin, work)
	runCmdOrFail(t, work, "git", "remote", "set-url", "origin", "git@github.com:offline-owner/origin.git")
	runCmdOrFail(t, work, "git", "config", "url."+origin+".insteadOf", "git@github.com:offline-owner/origin.git")

	return offlineRepo{
		OriginBare: origin,
		SeedRepo:   seed,
		WorkTree:   work,
		BaseSHA:    baseSHA,
	}
}

func installFakeGH(t *testing.T, repo offlineRepo, requireForce bool) string {
	t.Helper()

	binDir := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir fake bin: %v", err)
	}
	logPath := filepath.Join(t.TempDir(), "gh.log")
	forceValue := "0"
	if requireForce {
		forceValue = "1"
	}

	script := fmt.Sprintf(`#!/bin/sh
set -eu
printf '%%s\n' "$*" >> %q

if [ "$#" -ge 2 ] && [ "$1" = "pr" ] && [ "$2" = "checkout" ]; then
  if [ "${4-}" != "--force" ] && [ %s = "1" ]; then
    echo "non-fast-forward update" >&2
    exit 1
  fi
  git checkout -q -B feature/pr1119 origin/feature/pr1119
  exit 0
fi

if [ "$#" -ge 4 ] && [ "$1" = "pr" ] && [ "$2" = "view" ]; then
  printf '{"baseRefName":"main","baseRefOid":"%s"}\n'
  exit 0
fi

if [ "$#" -ge 3 ] && [ "$1" = "repo" ] && [ "$2" = "view" ]; then
  printf '{"name":"origin","owner":{"login":"offline-owner"}}\n'
  exit 0
fi

echo "unexpected gh invocation: $*" >&2
exit 1
`, logPath, forceValue, repo.BaseSHA)

	scriptPath := filepath.Join(binDir, "gh")
	writeFile(t, scriptPath, []byte(script))
	if err := os.Chmod(scriptPath, 0o755); err != nil {
		t.Fatalf("chmod fake gh: %v", err)
	}

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return string(runGitBytes(t, dir, args...))
}

func runGitBytes(t *testing.T, dir string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, string(out))
	}
	return out
}

func runCmdOrFail(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s failed: %v\n%s", name, strings.Join(args, " "), err, string(out))
	}
}

func writeFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func assertFileContent(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("unexpected content for %s\nwant:\n%s\ngot:\n%s", path, string(want), string(got))
	}
}

func assertEmptyFile(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if info.Size() != 0 {
		t.Fatalf("expected %s to be empty, size=%d", path, info.Size())
	}
}

func splitNonEmptyLines(s string) []string {
	raw := strings.Split(s, "\n")
	lines := make([]string, 0, len(raw))
	for _, line := range raw {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	outputDirName = "prfileschanged"
	version       = "0.1.0"
)

var checkoutPattern = regexp.MustCompile(`^gh\s+pr\s+checkout\s+(\d+)(?:\s+(--force))?$`)
var isInteractiveFn = isInteractive

type prInfo struct {
	BaseRefName string `json:"baseRefName"`
	BaseRefOID  string `json:"baseRefOid"`
}

type gitHubRepo struct {
	Name  string `json:"name"`
	Owner struct {
		Login string `json:"login"`
	} `json:"owner"`
}

type remote struct {
	Name  string
	Owner string
	Repo  string
}

type change struct {
	Status  string
	OldPath string
	NewPath string
}

type artifactSummary struct {
	Added      int
	Modified   int
	BinaryDiff int
	Deleted    int
	Renamed    int
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	force := false
	if len(args) > 0 && args[0] == "--overwrite" {
		force = true
		args = args[1:]
	}

	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		printUsage(stdout)
		return nil
	}

	if args[0] == "version" || args[0] == "--version" {
		fmt.Fprintln(stdout, version)
		return nil
	}

	command := strings.Join(args, " ")
	match := checkoutPattern.FindStringSubmatch(command)
	if match == nil {
		printUsage(stderr)
		return errors.New("unsupported command")
	}

	prNumber, err := strconv.Atoi(match[1])
	if err != nil {
		return fmt.Errorf("invalid pull request number %q", match[1])
	}
	checkoutForce := match[2] == "--force"

	if _, err := exec.LookPath("gh"); err != nil {
		return errors.New("GitHub CLI `gh` is not available in PATH")
	}
	if _, err := exec.LookPath("git"); err != nil {
		return errors.New("git is not available in PATH")
	}

	repoRoot, err := gitOutput(".", "rev-parse", "--show-toplevel")
	if err != nil {
		return errors.New("current directory is not a git repository")
	}

	outputDir := filepath.Join(repoRoot, outputDirName)
	if err := prepareOutputDir(outputDir, force, stdin, stdout); err != nil {
		return err
	}

	fmt.Fprintf(stdout, "Checking out PR %d with gh...\n", prNumber)
	if err := checkoutPR(repoRoot, prNumber, checkoutForce, stdin, stdout, stderr); err != nil {
		return err
	}

	info, err := loadPRInfo(repoRoot, prNumber)
	if err != nil {
		return err
	}

	repoInfo, err := loadRepoInfo(repoRoot)
	if err != nil {
		return err
	}

	baseRemote, err := findBaseRemote(repoRoot, repoInfo.Owner.Login, repoInfo.Name)
	if err != nil {
		return err
	}

	fmt.Fprintf(stdout, "Fetching %s/%s from remote %s...\n", repoInfo.Name, info.BaseRefName, baseRemote.Name)
	if _, err := runCmd(repoRoot, nil, stderr, "git", "fetch", "--quiet", baseRemote.Name, info.BaseRefName); err != nil {
		return fmt.Errorf("failed to fetch base branch %s from remote %s: %w", info.BaseRefName, baseRemote.Name, err)
	}

	mergeBase, err := gitOutput(repoRoot, "merge-base", "HEAD", fmt.Sprintf("%s/%s", baseRemote.Name, info.BaseRefName))
	if err != nil {
		return fmt.Errorf("failed to calculate merge base for PR diff: %w", err)
	}

	changes, err := listChanges(repoRoot, mergeBase)
	if err != nil {
		return err
	}

	for _, ch := range changes {
		if err := writeChange(repoRoot, outputDir, mergeBase, ch); err != nil {
			return err
		}
	}

	printSummary(stdout, outputDir, summarizeArtifacts(changes))
	return nil
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `Usage:
  prfileschanged [--overwrite] gh pr checkout <number>
  prfileschanged [--overwrite] gh pr checkout <number> --force
  prfileschanged version

Description:
  The special command "prfileschanged gh pr checkout <number>" runs
  "gh pr checkout <number>", compares the checked out PR against its GitHub
  base branch, and writes review artifacts into ./%s. If checkout fails with
  a non-fast-forward warning, the tool can retry with "gh pr checkout <number>
  --force" after confirmation.

Output rules:
  Added files:      written with their full checked-out contents
  Modified files:   written as <path>.diff
  Deleted files:    written as empty <path>.deleted files
  Pure renames:     written as empty <new-path>.renamed files
  Rename + changes: written as <new-path>.diff
  Binary changes:   written as <path>.diff.bin with git's binary diff summary

Flags:
  --overwrite   remove an existing ./%s directory without prompting
`, outputDirName, outputDirName)
}

func summarizeArtifacts(changes []change) artifactSummary {
	var summary artifactSummary
	for _, ch := range changes {
		switch ch.Status {
		case "added", "added-binary":
			summary.Added++
		case "modified", "rename-modified":
			summary.Modified++
		case "modified-binary", "rename-binary":
			summary.BinaryDiff++
		case "deleted":
			summary.Deleted++
		case "rename":
			summary.Renamed++
		}
	}
	return summary
}

func printSummary(w io.Writer, outputDir string, summary artifactSummary) {
	type line struct {
		label  string
		format string
		count  int
	}

	lines := []line{
		{label: "Added", format: "as <path>", count: summary.Added},
		{label: "Modified", format: "as <path>.diff", count: summary.Modified},
	}
	if summary.BinaryDiff > 0 {
		lines = append(lines, line{
			label:  "Binary modified",
			format: "as <path>.diff.bin",
			count:  summary.BinaryDiff,
		})
	}
	lines = append(lines,
		line{label: "Deleted", format: "as <path>.deleted", count: summary.Deleted},
		line{label: "Renamed", format: "as <path>.renamed", count: summary.Renamed},
	)

	labelWidth := 0
	for _, line := range lines {
		if len(line.label) > labelWidth {
			labelWidth = len(line.label)
		}
	}

	prefixes := make([]string, 0, len(lines))
	prefixWidth := 0
	countWidth := 1
	for _, line := range lines {
		labelGap := 1
		if summary.BinaryDiff > 0 {
			labelGap = 2
		}
		padding := strings.Repeat(" ", labelWidth-len(line.label)+labelGap)
		prefix := line.label + padding + line.format + ":"
		prefixes = append(prefixes, prefix)
		if len(prefix) > prefixWidth {
			prefixWidth = len(prefix)
		}
		if width := len(strconv.Itoa(line.count)); width > countWidth {
			countWidth = width
		}
	}

	fmt.Fprintf(w, "Wrote a version of PR changes into %s\n\n", outputDir)
	gapWidth := 3
	if summary.BinaryDiff > 0 {
		gapWidth = 2
	}
	for i, line := range lines {
		gap := prefixWidth - len(prefixes[i]) + gapWidth
		fmt.Fprintf(w, "%s%s%*d\n", prefixes[i], strings.Repeat(" ", gap), countWidth, line.count)
	}
}

func checkoutPR(repoRoot string, prNumber int, checkoutForce bool, stdin io.Reader, stdout, stderr io.Writer) error {
	args := []string{"pr", "checkout", strconv.Itoa(prNumber)}
	if checkoutForce {
		args = append(args, "--force")
	}
	_, err := runCmd(repoRoot, stdout, stderr, "gh", args...)
	if err == nil {
		return nil
	}
	if checkoutForce || !isNonFastForwardCheckoutError(err) {
		if checkoutForce {
			return fmt.Errorf("`gh pr checkout %d --force` failed: %w", prNumber, err)
		}
		return fmt.Errorf("`gh pr checkout %d` failed: %w", prNumber, err)
	}

	if !isInteractiveFn(stdin) {
		return fmt.Errorf("`gh pr checkout %d` needs --force to proceed; rerun as `prfileschanged gh pr checkout %d --force`", prNumber, prNumber)
	}

	fmt.Fprint(stdout, "gh reported a non-fast-forward checkout. Retry with --force? [y/N]: ")
	reader := bufio.NewReader(stdin)
	answer, readErr := reader.ReadString('\n')
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return readErr
	}
	answer = strings.TrimSpace(strings.ToLower(answer))
	if answer != "y" && answer != "yes" {
		return errors.New("aborted")
	}

	_, err = runCmd(repoRoot, stdout, stderr, "gh", "pr", "checkout", strconv.Itoa(prNumber), "--force")
	if err != nil {
		return fmt.Errorf("`gh pr checkout %d --force` failed: %w", prNumber, err)
	}
	return nil
}

func isNonFastForwardCheckoutError(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "non-fast-forward") ||
		strings.Contains(msg, "not possible to fast-forward") ||
		strings.Contains(msg, "cannot fast-forward")
}

func prepareOutputDir(outputDir string, force bool, stdin io.Reader, stdout io.Writer) error {
	info, err := os.Stat(outputDir)
	if err != nil {
		if os.IsNotExist(err) {
			return os.MkdirAll(outputDir, 0o755)
		}
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s exists and is not a directory", outputDir)
	}

	if !force {
		if !isInteractiveFn(stdin) {
			return fmt.Errorf("%s already exists; rerun with --overwrite to replace it", outputDir)
		}
		fmt.Fprintf(stdout, "%s already exists. Clear it? [y/N]: ", outputDir)
		reader := bufio.NewReader(stdin)
		answer, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		answer = strings.TrimSpace(strings.ToLower(answer))
		if answer != "y" && answer != "yes" {
			return errors.New("aborted")
		}
	}

	if err := os.RemoveAll(outputDir); err != nil {
		return err
	}
	return os.MkdirAll(outputDir, 0o755)
}

func isInteractive(r io.Reader) bool {
	file, ok := r.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()
	if err != nil {
		return false
	}
	return (info.Mode() & os.ModeCharDevice) != 0
}

func loadPRInfo(repoRoot string, prNumber int) (*prInfo, error) {
	var info prInfo
	out, err := ghJSON(repoRoot, &info, "pr", "view", strconv.Itoa(prNumber), "--json", "baseRefName,baseRefOid")
	if err != nil {
		return nil, fmt.Errorf("failed to query PR metadata with gh: %w", err)
	}
	if info.BaseRefName == "" {
		return nil, fmt.Errorf("gh returned incomplete PR metadata: %s", strings.TrimSpace(out))
	}
	return &info, nil
}

func loadRepoInfo(repoRoot string) (*gitHubRepo, error) {
	var info gitHubRepo
	out, err := ghJSON(repoRoot, &info, "repo", "view", "--json", "name,owner")
	if err != nil {
		return nil, fmt.Errorf("failed to query repository metadata with gh: %w", err)
	}
	if info.Name == "" || info.Owner.Login == "" {
		return nil, fmt.Errorf("gh returned incomplete repository metadata: %s", strings.TrimSpace(out))
	}
	return &info, nil
}

func findBaseRemote(repoRoot, owner, repo string) (*remote, error) {
	remotes, err := listRemotes(repoRoot)
	if err != nil {
		return nil, err
	}
	for _, r := range remotes {
		if strings.EqualFold(r.Owner, owner) && strings.EqualFold(r.Repo, repo) {
			return &r, nil
		}
	}
	for _, r := range remotes {
		if r.Name == "origin" {
			return &r, nil
		}
	}
	return nil, fmt.Errorf("could not find a git remote for GitHub repo %s/%s", owner, repo)
}

func listRemotes(repoRoot string) ([]remote, error) {
	out, err := gitOutput(repoRoot, "remote", "-v")
	if err != nil {
		return nil, fmt.Errorf("failed to list git remotes: %w", err)
	}
	lines := strings.Split(out, "\n")
	seen := map[string]remote{}
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := fields[0]
		r := remote{Name: name}
		if owner, repo, ok := parseGitHubRemote(fields[1]); ok {
			r.Owner = owner
			r.Repo = repo
		}
		seen[name] = r
	}
	remotes := make([]remote, 0, len(seen))
	for _, r := range seen {
		remotes = append(remotes, r)
	}
	return remotes, nil
}

func parseGitHubRemote(raw string) (string, string, bool) {
	s := strings.TrimSuffix(raw, ".git")
	switch {
	case strings.HasPrefix(s, "git@github.com:"):
		parts := strings.Split(strings.TrimPrefix(s, "git@github.com:"), "/")
		if len(parts) != 2 {
			return "", "", false
		}
		return parts[0], parts[1], true
	case strings.HasPrefix(s, "https://github.com/"):
		parts := strings.Split(strings.TrimPrefix(s, "https://github.com/"), "/")
		if len(parts) != 2 {
			return "", "", false
		}
		return parts[0], parts[1], true
	case strings.HasPrefix(s, "ssh://git@github.com/"):
		parts := strings.Split(strings.TrimPrefix(s, "ssh://git@github.com/"), "/")
		if len(parts) != 2 {
			return "", "", false
		}
		return parts[0], parts[1], true
	default:
		return "", "", false
	}
}

func listChanges(repoRoot, mergeBase string) ([]change, error) {
	out, err := gitBinaryOutput(repoRoot, "diff", "--find-renames", "--name-status", "-z", mergeBase, "HEAD")
	if err != nil {
		return nil, fmt.Errorf("failed to list PR changes: %w", err)
	}
	if len(out) == 0 {
		return nil, nil
	}

	parts := bytes.Split(out, []byte{0})
	var changes []change
	for i := 0; i < len(parts)-1; {
		header := string(parts[i])
		i++
		if header == "" {
			continue
		}

		fields := strings.SplitN(header, "\t", 2)
		if len(fields) == 0 {
			return nil, fmt.Errorf("unexpected git name-status record %q", header)
		}

		code := fields[0]
		ch := change{}
		switch {
		case strings.HasPrefix(code, "R"):
			if i >= len(parts)-1 {
				return nil, fmt.Errorf("rename record missing old path for %q", header)
			}
			ch.OldPath = string(parts[i])
			i++
			if i >= len(parts)-1 {
				return nil, fmt.Errorf("rename record missing new path for %q", header)
			}
			ch.NewPath = string(parts[i])
			i++
			if code == "R100" {
				ch.Status = "rename"
			} else {
				ch.Status = "rename-modified"
			}
		case code == "A":
			if i >= len(parts)-1 {
				return nil, fmt.Errorf("add record missing path for %q", header)
			}
			ch.Status = "added"
			ch.NewPath = string(parts[i])
			i++
		case code == "D":
			if i >= len(parts)-1 {
				return nil, fmt.Errorf("delete record missing path for %q", header)
			}
			ch.Status = "deleted"
			ch.OldPath = string(parts[i])
			ch.NewPath = ch.OldPath
			i++
		case code == "M":
			if i >= len(parts)-1 {
				return nil, fmt.Errorf("modify record missing path for %q", header)
			}
			ch.Status = "modified"
			ch.OldPath = string(parts[i])
			ch.NewPath = ch.OldPath
			i++
		default:
			return nil, fmt.Errorf("unsupported git change code %q", code)
		}

		isBinary, err := isBinaryChange(repoRoot, mergeBase, ch)
		if err != nil {
			return nil, err
		}
		if isBinary {
			switch ch.Status {
			case "added":
				ch.Status = "added-binary"
			case "modified":
				ch.Status = "modified-binary"
			case "rename-modified":
				ch.Status = "rename-binary"
			}
		}
		changes = append(changes, ch)
	}

	return changes, nil
}

func isBinaryChange(repoRoot, mergeBase string, ch change) (bool, error) {
	args := []string{"diff", "--find-renames", "--numstat", "-z", mergeBase, "HEAD", "--"}
	switch ch.Status {
	case "rename", "rename-modified", "rename-binary":
		args = append(args, ch.OldPath, ch.NewPath)
	case "deleted":
		args = append(args, ch.OldPath)
	default:
		args = append(args, ch.NewPath)
	}

	out, err := gitBinaryOutput(repoRoot, args...)
	if err != nil {
		return false, fmt.Errorf("failed to inspect diff type for %s: %w", ch.NewPath, err)
	}
	headerEnd := bytes.IndexByte(out, '\t')
	if headerEnd < 0 {
		return false, nil
	}
	return out[0] == '-' || bytes.HasPrefix(out, []byte("-\t-")), nil
}

func writeChange(repoRoot, outputDir, mergeBase string, ch change) error {
	switch ch.Status {
	case "added":
		content, err := gitBinaryOutput(repoRoot, "show", "HEAD:"+ch.NewPath)
		if err != nil {
			return fmt.Errorf("failed to read added file %s: %w", ch.NewPath, err)
		}
		return writeArtifact(outputDir, ch.NewPath, content)
	case "deleted":
		return writeArtifact(outputDir, ch.OldPath+".deleted", nil)
	case "rename":
		return writeArtifact(outputDir, ch.NewPath+".renamed", nil)
	case "modified", "rename-modified":
		args := []string{"diff", "--find-renames", mergeBase, "HEAD", "--"}
		if ch.Status == "rename-modified" {
			args = append(args, ch.OldPath, ch.NewPath)
		} else {
			args = append(args, ch.NewPath)
		}
		diff, err := gitBinaryOutput(repoRoot, args...)
		if err != nil {
			return fmt.Errorf("failed to build diff for %s: %w", ch.NewPath, err)
		}
		return writeArtifact(outputDir, ch.NewPath+".diff", diff)
	case "added-binary":
		content, err := gitBinaryOutput(repoRoot, "show", "HEAD:"+ch.NewPath)
		if err != nil {
			return fmt.Errorf("failed to read added binary file %s: %w", ch.NewPath, err)
		}
		return writeArtifact(outputDir, ch.NewPath, content)
	case "modified-binary", "rename-binary":
		paths := []string{ch.NewPath}
		if ch.Status == "rename-binary" {
			paths = []string{ch.OldPath, ch.NewPath}
		}
		summary, err := binaryDiffSummary(repoRoot, mergeBase, paths...)
		if err != nil {
			return err
		}
		return writeArtifact(outputDir, ch.NewPath+".diff.bin", []byte(summary))
	default:
		return fmt.Errorf("unsupported change status for %s: %s", ch.NewPath, ch.Status)
	}
}

func binaryDiffSummary(repoRoot, mergeBase string, paths ...string) (string, error) {
	args := []string{"diff", "--binary", "--summary", "--find-renames", mergeBase, "HEAD", "--"}
	args = append(args, paths...)
	out, err := gitBinaryOutput(repoRoot, args...)
	if err != nil {
		return "", fmt.Errorf("failed to build binary diff summary for %s: %w", strings.Join(paths, ", "), err)
	}
	return string(out), nil
}

func writeArtifact(outputDir, relativePath string, content []byte) error {
	target := filepath.Join(outputDir, filepath.FromSlash(relativePath))
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	return os.WriteFile(target, content, 0o644)
}

func ghJSON(repoRoot string, dest any, args ...string) (string, error) {
	out, err := commandOutput(repoRoot, "gh", args...)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal([]byte(out), dest); err != nil {
		return out, err
	}
	return out, nil
}

func gitOutput(repoRoot string, args ...string) (string, error) {
	out, err := commandOutput(repoRoot, "git", args...)
	return strings.TrimSpace(out), err
}

func gitBinaryOutput(repoRoot string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = repoRoot
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, errors.New(msg)
	}
	return stdout.Bytes(), nil
}

func commandOutput(repoRoot, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = repoRoot
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New(msg)
	}
	return stdout.String(), nil
}

func runCmd(repoRoot string, stdout, stderr io.Writer, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = repoRoot
	var out bytes.Buffer
	var errBuf bytes.Buffer
	cmd.Stdout = io.MultiWriter(&out, discardIfNil(stdout))
	cmd.Stderr = io.MultiWriter(&errBuf, discardIfNil(stderr))
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.String(), errors.New(msg)
	}
	return out.String(), nil
}

func discardIfNil(w io.Writer) io.Writer {
	if w == nil {
		return io.Discard
	}
	return w
}

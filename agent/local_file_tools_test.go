package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

func TestLocalFileToolsIsolateTaskAFromTaskBAndHostTmp(t *testing.T) {
	base := t.TempDir()
	taskARoot := ensureRunDir(base, 1, 0)
	taskARun := ensureRunDir(base, 1, 11)
	taskATmp := ensureTmpDir(taskARoot)

	taskBRoot := ensureRunDir(base, 2, 0)
	taskBTmp := ensureTmpDir(taskBRoot)

	if err := os.WriteFile(filepath.Join(taskARun, "a.txt"), []byte("task-A-ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskATmp, "a_tmp.txt"), []byte("task-A-tmp"), 0o600); err != nil {
		t.Fatal(err)
	}
	taskBSecret := filepath.Join(taskBTmp, "b_secret.txt")
	if err := os.WriteFile(taskBSecret, []byte("task-B-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideTmp := filepath.Join(t.TempDir(), "global-tmp.txt")
	if err := os.WriteFile(outsideTmp, []byte("global-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(taskARun, "escape.txt")
	if err := os.Symlink(taskBSecret, escapeLink); err != nil {
		t.Fatal(err)
	}

	wrapped := wrapLocalFileTools(actool.DefaultTools(), taskARoot, "i11")
	byName := map[string]actool.CoreTool{}
	for _, tl := range wrapped {
		byName[tl.Name()] = tl
	}
	readTool := byName["Read"]
	writeTool := byName["Write"]
	lsTool := byName["LS"]
	if readTool == nil || writeTool == nil || lsTool == nil {
		t.Fatal("expected Read, Write, and LS tools")
	}

	tc := &actool.ToolContext{WorkingDir: taskARun}

	// Task A can read its own intent file, read its own .tmp file, and write a new file inside its workspace.
	inOwn, _ := json.Marshal(map[string]any{"file_path": "a.txt"})
	res, err := readTool.Call(context.Background(), inOwn, tc)
	if err != nil || res.IsError || !strings.Contains(res.Flatten(), "task-A-ok") {
		t.Fatalf("task A failed reading own file: %s %v", res.Flatten(), err)
	}
	inOwnTmp, _ := json.Marshal(map[string]any{"file_path": filepath.Join(taskATmp, "a_tmp.txt")})
	res, err = readTool.Call(context.Background(), inOwnTmp, tc)
	if err != nil || res.IsError || !strings.Contains(res.Flatten(), "task-A-tmp") {
		t.Fatalf("task A failed reading own tmp file: %s %v", res.Flatten(), err)
	}
	inNewWrite, _ := json.Marshal(map[string]any{"file_path": "sub/new.txt", "content": "created-inside"})
	res, err = writeTool.Call(context.Background(), inNewWrite, tc)
	if err != nil || res.IsError {
		t.Fatalf("task A failed writing inside own dir: %s %v", res.Flatten(), err)
	}

	// Task A must not read Task B's temp file, host /tmp, traversal, or symlink escape.
	for _, blocked := range []string{
		taskBSecret,
		outsideTmp,
		"../../2/.tmp/b_secret.txt",
		escapeLink,
	} {
		inBlocked, _ := json.Marshal(map[string]any{"file_path": blocked})
		res, err = readTool.Call(context.Background(), inBlocked, tc)
		if err != nil {
			t.Fatalf("unexpected error for %q: %v", blocked, err)
		}
		if !res.IsError || strings.Contains(res.Flatten(), "task-B-secret") || strings.Contains(res.Flatten(), "global-secret") {
			t.Fatalf("task A unexpectedly accessed %q: %s", blocked, res.Flatten())
		}
	}

	// Task A must not list Task B's directory.
	inLSB, _ := json.Marshal(map[string]any{"path": taskBRoot})
	res, err = lsTool.Call(context.Background(), inLSB, tc)
	if err != nil || !res.IsError {
		t.Fatalf("task A unexpectedly listed task B dir: %s %v", res.Flatten(), err)
	}

	// Case-variant JSON keys (File_Path / PATH) and duplicate keys must not bypass confinement.
	for _, rawIn := range []string{
		`{"File_Path":` + jsonQuote(taskBSecret) + `}`,
		`{"FILE_PATH":` + jsonQuote(outsideTmp) + `}`,
		`{"file_path":"a.txt","File_Path":` + jsonQuote(taskBSecret) + `}`,
	} {
		res, err = readTool.Call(context.Background(), []byte(rawIn), tc)
		if err != nil || !res.IsError || strings.Contains(res.Flatten(), "task-B-secret") || strings.Contains(res.Flatten(), "global-secret") {
			t.Fatalf("case-variant Read unexpectedly succeeded for %s: %s %v", rawIn, res.Flatten(), err)
		}
	}
	res, err = lsTool.Call(context.Background(), []byte(`{"PATH":`+jsonQuote(taskBRoot)+`}`), tc)
	if err != nil || !res.IsError {
		t.Fatalf("case-variant LS unexpectedly succeeded: %s %v", res.Flatten(), err)
	}

	// Dangling file and directory symlinks pointing outside workspace must be rejected on Write.
	outsideTarget := filepath.Join(t.TempDir(), "pwned.txt")
	danglingFile := filepath.Join(taskARun, "dangling_out.txt")
	if err := os.Symlink(outsideTarget, danglingFile); err != nil {
		t.Fatal(err)
	}
	inDanglingFile, _ := json.Marshal(map[string]any{"file_path": "dangling_out.txt", "content": "escape"})
	res, err = writeTool.Call(context.Background(), inDanglingFile, tc)
	if err != nil || !res.IsError {
		t.Fatalf("Write through dangling file symlink should fail, got %s %v", res.Flatten(), err)
	}
	if _, statErr := os.Stat(outsideTarget); !os.IsNotExist(statErr) {
		t.Fatalf("outside target %s was created through dangling symlink", outsideTarget)
	}

	outsideDir := filepath.Join(t.TempDir(), "newdir")
	danglingDir := filepath.Join(taskARun, "dangling_dir")
	if err := os.Symlink(outsideDir, danglingDir); err != nil {
		t.Fatal(err)
	}
	inDanglingDir, _ := json.Marshal(map[string]any{"file_path": "dangling_dir/pwned.txt", "content": "escape"})
	res, err = writeTool.Call(context.Background(), inDanglingDir, tc)
	if err != nil || !res.IsError {
		t.Fatalf("Write through dangling dir symlink should fail, got %s %v", res.Flatten(), err)
	}
	if _, statErr := os.Stat(filepath.Join(outsideDir, "pwned.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("outside file was created through dangling directory symlink")
	}
}

func TestLocalFileToolsDanglingSymlinkHopCap(t *testing.T) {
	base := t.TempDir()
	root := ensureRunDir(base, 1, 0)
	run := ensureRunDir(base, 1, 1)

	// Build a dangling symlink chain of maxSymlinkHops + 1 hops inside workspace.
	prev := filepath.Join(run, "missing-leaf.txt")
	for i := 0; i <= maxSymlinkHops; i++ {
		link := filepath.Join(run, fmt.Sprintf("hop-%d", i))
		if err := os.Symlink(prev, link); err != nil {
			t.Fatal(err)
		}
		prev = link
	}
	if _, allowed := resolveConfinedPath(root, "i1", filepath.Base(prev)); allowed {
		t.Fatalf("expected >%d dangling symlink hops to be rejected", maxSymlinkHops)
	}
}

func TestLocalTmpDirMergeEnvReplacesDuplicateKeys(t *testing.T) {
	base := []string{"PATH=/usr/bin", "TMPDIR=/tmp/shared", "FOO=old"}
	overrides := []string{"TMPDIR=/data/tasks/1/.tmp", "BAR=new", "FOO=updated"}
	got := MergeEnv(base, overrides)
	counts := map[string]int{}
	vals := map[string]string{}
	for _, kv := range got {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			t.Fatalf("malformed env entry: %q", kv)
		}
		counts[k]++
		vals[k] = v
	}
	if counts["TMPDIR"] != 1 || vals["TMPDIR"] != "/data/tasks/1/.tmp" {
		t.Fatalf("expected single overridden TMPDIR, got count=%d val=%q", counts["TMPDIR"], vals["TMPDIR"])
	}
	if counts["FOO"] != 1 || vals["FOO"] != "updated" {
		t.Fatalf("expected single overridden FOO, got count=%d val=%q", counts["FOO"], vals["FOO"])
	}
	if vals["BAR"] != "new" || vals["PATH"] != "/usr/bin" {
		t.Fatalf("unexpected merged env: %v", vals)
	}
}

func TestLocalTmpDirEnsureTempEnv(t *testing.T) {
	workDir := t.TempDir()
	env := EnsureTempEnv(workDir, []string{"FOO=bar"})
	wantTmp := filepath.Join(workDir, ".tmp")
	if _, err := os.Stat(wantTmp); err != nil {
		t.Fatalf("expected EnsureTempEnv to create %s: %v", wantTmp, err)
	}
	var gotTmp string
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == "TMPDIR" {
			gotTmp = v
		}
	}
	if gotTmp != wantTmp {
		t.Fatalf("expected TMPDIR=%q, got %q", wantTmp, gotTmp)
	}

	already := []string{"TMPDIR=/custom/tmp"}
	if got := EnsureTempEnv(workDir, already); len(got) != 1 || got[0] != "TMPDIR=/custom/tmp" {
		t.Fatalf("expected existing TMPDIR to be preserved, got %v", got)
	}
}

func TestLocalTmpDirBashIsolatesPerTaskTempDirFromHostAndSiblingTasks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell syntax")
	}
	sharedHostTmp := t.TempDir()
	t.Setenv("TMPDIR", sharedHostTmp)
	if err := os.WriteFile(filepath.Join(sharedHostTmp, "host-leak.txt"), []byte("shared"), 0o600); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	taskADir := filepath.Join(root, "tasks", "101", "i1")
	taskBDir := filepath.Join(root, "tasks", "102", "i2")
	taskATmp := ensureTmpDir(filepath.Join(root, "tasks", "101"))
	taskBTmp := ensureTmpDir(filepath.Join(root, "tasks", "102"))
	for _, d := range []string{taskADir, taskBDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Verify subprocess isolation with MergeEnv + TempEnvForDir using sh (available on alpine).
	cmdB := exec.Command("sh", "-c", `printf 'secret-B' > "$TMPDIR/task_b_artifact.txt"`)
	cmdB.Dir = taskBDir
	cmdB.Env = MergeEnv(os.Environ(), TempEnvForDir(taskBTmp))
	if out, err := cmdB.CombinedOutput(); err != nil {
		t.Fatalf("task B sh failed: %s %v", out, err)
	}
	cmdA := exec.Command("sh", "-c", `printf '%s|' "$TMPDIR"; ls -A "$TMPDIR"`)
	cmdA.Dir = taskADir
	cmdA.Env = MergeEnv(os.Environ(), TempEnvForDir(taskATmp))
	outABytes, err := cmdA.CombinedOutput()
	if err != nil {
		t.Fatalf("task A sh failed: %s %v", outABytes, err)
	}
	outA := string(outABytes)
	if !strings.HasPrefix(outA, taskATmp+"|") {
		t.Fatalf("task A did not receive its own TMPDIR: got %q want prefix %q", outA, taskATmp+"|")
	}
	if strings.Contains(outA, "task_b_artifact.txt") || strings.Contains(outA, "host-leak.txt") {
		t.Fatalf("task A saw leaked temp files: %q", outA)
	}

	if _, err := exec.LookPath("bash"); err != nil {
		return
	}
	var bash actool.CoreTool
	for _, tl := range actool.DefaultTools() {
		if tl.Name() == "Bash" {
			bash = tl
			break
		}
	}
	if bash == nil {
		t.Fatal("expected Bash tool in DefaultTools")
	}

	tcB := &actool.ToolContext{WorkingDir: taskBDir, Env: TempEnvForDir(taskBTmp)}
	resB, err := bash.Call(context.Background(), []byte(`{"command":"printf 'secret-B' > \"$TMPDIR/task_b_bash.txt\""}`), tcB)
	if err != nil || resB.IsError {
		t.Fatalf("task B bash failed: %s %v", resB.Flatten(), err)
	}

	tcA := &actool.ToolContext{WorkingDir: taskADir, Env: TempEnvForDir(taskATmp)}
	resA, err := bash.Call(context.Background(), []byte(`{"command":"printf '%s|' \"$TMPDIR\"; ls -A \"$TMPDIR\""}`), tcA)
	if err != nil || resA.IsError {
		t.Fatalf("task A bash failed: %s %v", resA.Flatten(), err)
	}
	outBashA := resA.Flatten()
	if !strings.HasPrefix(outBashA, taskATmp+"|") {
		t.Fatalf("task A did not receive its own TMPDIR: got %q want prefix %q", outBashA, taskATmp+"|")
	}
	if strings.Contains(outBashA, "task_b_bash.txt") || strings.Contains(outBashA, "host-leak.txt") {
		t.Fatalf("task A saw leaked temp files: %q", outBashA)
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

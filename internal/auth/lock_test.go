package auth

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/mondaycom/mcli/internal/config"
)

func TestLockAcrossProcesses(t *testing.T) {
	if dir := os.Getenv("MCLI_TEST_LOCK_DIR"); dir != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		unlock, err := Lock(ctx, config.BackendFile, dir)
		if err != nil {
			_, _ = os.Stdout.WriteString("lock-blocked")
			return
		}
		unlock()
		_, _ = os.Stdout.WriteString("lock-acquired")
		return
	}
	dir := t.TempDir()
	run := func(want string) {
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestLockAcrossProcesses$")
		child.Env = append(os.Environ(), "MCLI_TEST_LOCK_DIR="+dir)
		output, err := child.CombinedOutput()
		if err != nil || !strings.Contains(string(output), want) {
			t.Fatalf("child lock: %v %s", err, output)
		}
	}
	unlock, err := Lock(t.Context(), config.BackendFile, dir)
	if err != nil {
		t.Fatal(err)
	}
	run("lock-blocked")
	unlock()
	run("lock-acquired")
}

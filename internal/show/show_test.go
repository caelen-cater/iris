//go:build !windows

package show

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestOpen(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	t.Setenv("PATH", dir)
	if err := Play("/x", nil); err == nil || !strings.Contains(err.Error(), "isn't installed") {
		t.Error(err)
	}
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nfor a; do echo \"[$a]\" >> '"+log+"'; done\necho \"$EXTRA\" >> '"+log+"'\n[ \"$1\" != /broken ]\n"), 0o755)
	// Nothing in a name can run
	file := "/films/A $(touch " + dir + "/ran); `x` 'B' [1].mkv"
	if err := Play(file, []string{"EXTRA=yes", "PATH=/bin"}); err != nil {
		t.Fatal(err)
	}
	if err := Folder(file, nil); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	s := string(b)
	if !strings.HasPrefix(s, "["+file+"]\nyes\n") || !strings.Contains(s, "[/films") {
		t.Error(s)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Error("ran part of the name")
	}
	if Play("/broken", nil) == nil {
		t.Error("said it worked")
	}
	// Players that stay open don't hold Iris up
	os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nexec sleep 8\n"), 0o755)
	start := time.Now()
	if err := Play("/x", nil); err != nil || time.Since(start) > 5*time.Second {
		t.Error(err, time.Since(start))
	}
}

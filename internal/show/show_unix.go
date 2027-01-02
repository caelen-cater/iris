//go:build !windows

package show

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
)

// Play opens a file in whatever plays videos here
func Play(path string, env []string) error {
	if runtime.GOOS == "darwin" {
		return start(env, "open", path)
	}
	return start(env, "xdg-open", path)
}

// Folder opens the folder a file is in
func Folder(path string, env []string) error {
	if runtime.GOOS == "darwin" {
		return start(env, "open", "-R", path)
	}
	return start(env, "xdg-open", filepath.Dir(path))
}

// Keep it open after Iris or the terminal closes
func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

package show

import (
	"os/exec"
	"syscall"
)

// Play opens a file in whatever plays videos here
func Play(path string, env []string) error {
	return start(env, "rundll32", "url.dll,FileProtocolHandler", path)
}

// Folder opens the folder a file is in
func Folder(path string, env []string) error { return start(env, "explorer", "/select,", path) }

// Keep it open after Iris or the terminal closes
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

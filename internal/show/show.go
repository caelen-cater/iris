package show

import (
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"time"
)

// Title is what to call showing a file in its folder here
func Title() string {
	switch runtime.GOOS {
	case "darwin":
		return "Show in Finder"
	case "windows":
		return "Show in File Explorer"
	}
	return "Show in folder"
}

// Start a program without a shell, so names can't run as commands
func start(env []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Env = env
	detach(cmd)
	err := cmd.Start()
	if errors.Is(err, exec.ErrNotFound) {
		return fmt.Errorf("%s isn't installed, so nothing can be opened from here", name)
	}
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		// Explorer says it failed even when it worked
		if err != nil && name != "explorer" {
			return errors.New("nothing here could open it")
		}
	case <-time.After(2 * time.Second):
	}
	return nil
}

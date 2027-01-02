package service

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const label = "dev.caelen.iris"

var errUnsupported = errors.New("the worker can only be installed on macOS and Linux, run `iris worker` instead")

func Installed() bool {
	p, err := file()
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

func file() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "LaunchAgents", label+".plist"), nil
	case "linux":
		d := os.Getenv("XDG_CONFIG_HOME")
		if d == "" {
			d = filepath.Join(home, ".config")
		}
		return filepath.Join(d, "systemd", "user", "iris.service"), nil
	}
	return "", errUnsupported
}

func Install() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	p, err := file()
	if err != nil {
		return err
	}
	env := map[string]string{}
	for _, k := range []string{"IRIS_CONFIG", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "SSH_AUTH_SOCK", "PATH"} {
		if v := os.Getenv(k); v != "" {
			env[k] = v
		}
	}
	body := unit(exe, env)
	if runtime.GOOS == "darwin" {
		body = plist(exe, env)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	had := Installed()
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		return err
	}
	err = load(p)
	// It would look like it's on otherwise
	if err != nil && !had {
		os.Remove(p)
	}
	return err
}

func load(p string) error {
	if runtime.GOOS == "darwin" {
		run("launchctl", "bootout", domain()+"/"+label) // Ignore if not loaded
		return run("launchctl", "bootstrap", domain(), p)
	}
	if err := run("systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	if err := run("systemctl", "--user", "enable", "iris"); err != nil {
		return err
	}
	return run("systemctl", "--user", "restart", "iris")
}

func Uninstall() error {
	p, err := file()
	if err != nil {
		return err
	}
	if !Installed() {
		return errors.New("the worker isn't installed")
	}
	if runtime.GOOS == "darwin" {
		err = run("launchctl", "bootout", domain()+"/"+label)
	} else {
		err = run("systemctl", "--user", "disable", "--now", "iris")
	}
	return errors.Join(err, os.Remove(p))
}

func domain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

func run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %s", name, args[0], strings.TrimSpace(string(out)+" "+err.Error()))
	}
	return nil
}

func plist(exe string, env map[string]string) string {
	esc := func(s string) string {
		var b bytes.Buffer
		xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	var vars strings.Builder
	for k, v := range env {
		fmt.Fprintf(&vars, "\t\t<key>%s</key><string>%s</string>\n", k, esc(v))
	}
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>` + label + `</string>
	<key>ProgramArguments</key>
	<array><string>` + esc(exe) + `</string><string>worker</string></array>
	<key>EnvironmentVariables</key>
	<dict>
` + vars.String() + `	</dict>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
</dict>
</plist>
`
}

func unit(exe string, env map[string]string) string {
	q := func(s string) string {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(s) + `"`
	}
	var vars strings.Builder
	for k, v := range env {
		fmt.Fprintf(&vars, "Environment=%s\n", q(k+"="+v))
	}
	return "[Unit]\nDescription=Iris queue worker\n\n[Service]\nExecStart=" + q(exe) + " worker\n" +
		vars.String() + "Restart=on-failure\nRestartSec=10\n\n[Install]\nWantedBy=default.target\n"
}

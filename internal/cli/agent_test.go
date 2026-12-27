package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/caelen-cater/iris/internal/netx"
)

func TestNamesItself(t *testing.T) {
	t.Setenv("IRIS_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	defer netx.SetVersion("dev")
	var out bytes.Buffer
	Main("9.8.7", []string{"config", "path"}, &out, &out)
	if got := netx.UserAgent(); got != "Iris/9.8.7" {
		t.Error(got)
	}
}

// Every request has to go through a function that sets the name
func TestNoRequestForgetsTheName(t *testing.T) {
	files, _ := filepath.Glob("../*/*.go")
	made, named := regexp.MustCompile(`http\.NewRequest`), regexp.MustCompile(`"User-Agent", netx\.UserAgent\(\)`)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if len(made.FindAll(b, -1)) != len(named.FindAll(b, -1)) && !regexp.MustCompile(`_test\.go$`).MatchString(f) {
			t.Errorf("%s has a request without a name", f)
		}
		if regexp.MustCompile(`Mozilla|Chrome/`).Match(b) && filepath.Base(f) != "agent_test.go" {
			t.Errorf("%s pretends to be a browser", f)
		}
	}
}

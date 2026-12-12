package service

import (
	"encoding/xml"
	"io"
	"strings"
	"testing"
)

func TestFiles(t *testing.T) {
	exe := `/Users/a b/R&D <x>/iris`
	env := map[string]string{"IRIS_CONFIG": `/x/100% "real"/c.toml`}
	p := plist(exe, env)
	d := xml.NewDecoder(strings.NewReader(p))
	var text []string
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if c, ok := tok.(xml.CharData); ok && strings.TrimSpace(string(c)) != "" {
			text = append(text, string(c))
		}
	}
	all := strings.Join(text, "|")
	if !strings.Contains(all, "ProgramArguments|"+exe+"|worker|") || !strings.Contains(all, "IRIS_CONFIG|"+env["IRIS_CONFIG"]) {
		t.Error(all)
	}
	u := unit(exe, env)
	if !strings.Contains(u, `ExecStart="`+exe+`" worker`) || !strings.Contains(u, `Environment="IRIS_CONFIG=/x/100%% \"real\"/c.toml"`) {
		t.Error(u)
	}
}

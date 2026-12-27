package netx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRefused(t *testing.T) {
	code := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
	defer s.Close()
	for c, want := range map[int]string{
		403: "blocked by 127.0.0.1 (403 Forbidden)", 429: "blocked by 127.0.0.1 (429 Too Many Requests)",
		404: "it's gone from 127.0.0.1 (404 Not Found)", 502: "127.0.0.1 returned 502 Bad Gateway",
	} {
		code = c
		res, err := http.Get(s.URL + "/SECRET")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if got := Refuse(res).Error(); got != want || strings.Contains(got, "SECRET") {
			t.Errorf("%d: %s", c, got)
		}
	}
}

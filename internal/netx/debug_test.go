package netx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDebug(t *testing.T) {
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/SECRET/file" {
			http.Redirect(w, r, s.URL+"/moved/SECRET?key=SECRET", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Write([]byte("12345"))
	}))
	defer s.Close()
	h, err := Client("")
	if err != nil {
		t.Fatal(err)
	}
	get := func(url string) {
		req, _ := http.NewRequest("GET", url, nil)
		req.Header.Set("Authorization", "Bearer SECRET")
		if res, err := h.Do(req); err == nil {
			res.Body.Close()
		}
	}
	get(s.URL + "/SECRET/file")

	var got []string
	Debug(func(s string) { got = append(got, s) })
	defer Debug(nil)
	get(s.URL + "/SECRET/file")
	get("http://user:SECRET@127.0.0.1:1/SECRET?key=SECRET")
	all := strings.Join(got, "\n")
	if len(got) != 3 || strings.Contains(all, "SECRET") {
		t.Fatalf("got %d lines:\n%s", len(got), all)
	}
	for i, want := range []string{"302 Found", "200 OK, video/mp4, 5 bytes", "127.0.0.1:1 failed"} {
		if !strings.Contains(got[i], want) {
			t.Errorf("line %d is %q, want %q", i, got[i], want)
		}
	}
}

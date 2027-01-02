package library

import (
	"strings"
	"testing"
)

func TestTitled(t *testing.T) {
	var ix Index
	for _, p := range []string{
		"Night of the Living Dead (1968) [10331].mkv", "Night of the Living Dead (1990) [19185].mkv", "Charade (1963) [4808].mp4",
		"Show [1] Two [7]/Season 1/Show [1] Two - S01E01 - Night - S09E09 - x [7].mkv", "Show [1] Two [7]/Season 1/Show [1] Two - S01E02 - B [7].mkv",
		"1917 (2019) [530915].mkv", "Other (2000) [1917].mkv", "Newer (2020) [n0mdex77].mkv",
	} {
		e, ok := ParseName(p)
		if !ok {
			t.Fatal(p)
		}
		ix = append(ix, e)
	}
	for want, n := range map[string]int{
		"night of the living dead": 2, "Night of the Living Dead (1968)": 1, "Night of the Living Dead 1990": 1, "10331": 1,
		"CHARADE!": 1, "show [1] two": 2, "7": 2, "1917": 1, "newer": 1, "n0mdex77": 1,
	} {
		got, err := ix.Titled(want)
		if err != nil || len(got) != n {
			t.Errorf("%s: %+v %v", want, got, err)
		}
	}
	for want, say := range map[string]string{"living dead": "did you mean: Night of the Living Dead (1968), Night of the Living Dead (1990)", "nope": `called "nope"`, "!": "called"} {
		if got, err := ix.Titled(want); err == nil || !strings.HasSuffix(err.Error(), say) && !strings.Contains(err.Error(), say) || len(got) > 0 {
			t.Errorf("%s: %v %v", want, got, err)
		}
	}
}

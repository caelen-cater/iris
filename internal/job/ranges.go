package job

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Read specs like 2-8, 1,3,5 or 1-10,~4 where ~ excludes
func Select(what, spec string, have []int) ([]int, error) {
	in, out := map[int]bool{}, map[int]bool{}
	for part := range strings.SplitSeq(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		keep, drop, hasDrop := strings.Cut(part, "~")
		if keep != "" {
			if err := span(what, keep, in); err != nil {
				return nil, err
			}
		}
		if hasDrop {
			if err := span(what, drop, out); err != nil {
				return nil, err
			}
		}
	}
	if len(in) == 0 {
		for _, n := range have {
			if n > 0 { // Skip specials
				in[n] = true
			}
		}
	}
	var got []int
	for n := range in {
		if out[n] {
			continue
		}
		if !slices.Contains(have, n) {
			return nil, fmt.Errorf("%s %d doesn't exist", what, n)
		}
		got = append(got, n)
	}
	if len(got) == 0 {
		return nil, fmt.Errorf("no %ss match %q", what, spec)
	}
	slices.Sort(got)
	return got, nil
}

func span(what, s string, into map[int]bool) error {
	a, b, ranged := strings.Cut(s, "-")
	lo, err := strconv.Atoi(strings.TrimSpace(a))
	hi := lo
	if err == nil && ranged {
		hi, err = strconv.Atoi(strings.TrimSpace(b))
	}
	if err != nil || lo < 0 || hi < lo || hi > 9999 {
		return fmt.Errorf("%q isn't a %s or a range like 2-8", strings.TrimSpace(s), what)
	}
	for n := lo; n <= hi; n++ {
		into[n] = true
	}
	return nil
}

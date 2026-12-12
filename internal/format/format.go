package format

import (
	"fmt"
	"strconv"
	"time"
)

func Size(n int64) string {
	f, u := float64(n), 0
	for f >= 1024 && u < 4 {
		f, u = f/1024, u+1
	}
	if u == 0 {
		return strconv.FormatInt(n, 10) + "B"
	}
	return fmt.Sprintf("%.1f%ciB", f, "KMGT"[u-1])
}

func Span(sec int64) string { return (time.Duration(sec) * time.Second).String() }

//go:build linux || darwin

package doctor

import (
	"os"
	"syscall"
)

func free(dir string) (int64, bool) {
	var s syscall.Statfs_t
	if syscall.Statfs(dir, &s) != nil {
		return 0, false
	}
	return int64(s.Bavail) * int64(s.Bsize), true
}

func sameDrive(a, b string) bool {
	id := func(p string) any {
		if st, err := os.Stat(p); err == nil {
			if s, ok := st.Sys().(*syscall.Stat_t); ok {
				return s.Dev
			}
		}
		return nil
	}
	return id(a) == id(b)
}

//go:build !linux && !darwin

package doctor

import (
	"path/filepath"
	"strings"
)

func free(string) (int64, bool) { return 0, false }

func sameDrive(a, b string) bool {
	return strings.EqualFold(filepath.VolumeName(a), filepath.VolumeName(b))
}

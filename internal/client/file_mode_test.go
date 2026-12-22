package client

import (
	"os"
	"runtime"
)

// unixModeIs reports whether a file's permission bits are exactly mode.
// Windows keeps its access rules in a separate list that these bits do not
// show, so there the answer is always yes.
func unixModeIs(info os.FileInfo, mode os.FileMode) bool {
	return runtime.GOOS == "windows" || info.Mode().Perm() == mode
}

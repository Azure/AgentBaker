package generalize

import "io/fs"

// fileUID returns -1: generalize captures only Linux images.
func fileUID(fs.FileInfo) int64 { return -1 }

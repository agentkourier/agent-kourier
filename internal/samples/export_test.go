package samples

import "io/fs"

// LoadFS is loadFS of the built-in samples, for the tests of a broken sample set.
func LoadFS(fsys fs.FS) ([]Sample, error) { return loadFS(fsys, options{}) }

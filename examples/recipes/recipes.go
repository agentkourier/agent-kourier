// Package recipes carries the recipes of this directory in the binary: the Binding, AgentBackend and ChatConnection
// files under each recipe's kourier directory, embedded from the files themselves, so the binary and the examples are one
// copy. A test holds the embedded recipes to the directories here, both ways.
//
// Only each recipe's kourier/*.yaml is embedded. A recipe's agent, README and evals are not, and docs-agent/agent is a
// Go module of its own, which the pattern does not reach.
package recipes

import (
	"embed"
	"io/fs"
	"path"

	"github.com/agentkourier/agent-kourier/internal/config"
)

//go:embed */kourier/*.yaml
var files embed.FS

// Recipe is one recipe: the directory's name, and the files of its kourier directory.
type Recipe struct {
	// Name is the recipe's directory under examples/recipes, such as webhook-github.
	Name string
	// Files are the files of the recipe's kourier directory, sorted by name. A file's Name is its bare name, such as
	// binding.yaml, as config.LoadFiles reads it.
	Files []config.File
}

// All returns every recipe, sorted by name. Each call returns a copy of its own, which the caller may change.
//
// The files are fixed when the binary is built, and reading them cannot fail at run time: the package's test reads the
// same embedded files through All and holds them to the directories here. Were a read to fail, All would return nil.
func All() []Recipe {
	out, err := read(files)
	if err != nil {
		return nil
	}
	return out
}

// Lookup returns the recipe called name, a copy of its own, and whether there is one.
func Lookup(name string) (Recipe, bool) {
	for _, r := range All() {
		if r.Name == name {
			return r, true
		}
	}
	return Recipe{}, false
}

// read returns the recipes of fsys: one for each directory at its top, with the files of that directory's kourier
// directory. fs.ReadDir sorts by name, so the recipes and their files come out sorted. fs.ReadFile gives each file's
// bytes in a slice of their own.
func read(fsys fs.FS) ([]Recipe, error) {
	dirs, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	out := make([]Recipe, 0, len(dirs))
	for _, d := range dirs {
		dir := path.Join(d.Name(), "kourier")
		entries, err := fs.ReadDir(fsys, dir)
		if err != nil {
			return nil, err
		}
		r := Recipe{Name: d.Name(), Files: make([]config.File, 0, len(entries))}
		for _, e := range entries {
			data, err := fs.ReadFile(fsys, path.Join(dir, e.Name()))
			if err != nil {
				return nil, err
			}
			r.Files = append(r.Files, config.File{Name: e.Name(), Data: data})
		}
		out = append(out, r)
	}
	return out, nil
}

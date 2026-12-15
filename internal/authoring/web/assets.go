package web

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
)

// assetFiles are the page's files, served as they are: written by hand, with no build step.
//
//go:embed assets
var assetFiles embed.FS

// asset is one file of the page, with the type it is served as.
type asset struct {
	data        []byte
	contentType string
}

// assetType is the type a file of the page called name is served as, by its extension, and false for an extension the page does not
// serve: New fails on a file of one.
func assetType(name string) (string, bool) {
	switch path.Ext(name) {
	case ".html":
		return "text/html; charset=utf-8", true
	case ".js":
		return "text/javascript; charset=utf-8", true
	case ".css":
		return "text/css; charset=utf-8", true
	case ".svg":
		return "image/svg+xml", true
	case ".woff2":
		return "font/woff2", true
	case ".txt":
		return "text/plain; charset=utf-8", true
	}
	return "", false
}

// loadAssets reads the page's files into the paths they are served at: "/" and the path of each file under assets. Only those paths
// are served, so that no directory is listed and no path leads out of the page's files.
func loadAssets(files fs.FS) (map[string]asset, error) {
	out := map[string]asset{}
	err := fs.WalkDir(files, "assets", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		ct, ok := assetType(name)
		if !ok {
			return fmt.Errorf("the page's file %s has no type it is served as", name)
		}
		data, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		out["/"+name[len("assets/"):]] = asset{data: data, contentType: ct}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the page's files: %w", err)
	}
	index, ok := out["/index.html"]
	if !ok {
		return nil, errors.New("read the page's files: there is no index.html")
	}
	out["/"] = index
	return out, nil
}

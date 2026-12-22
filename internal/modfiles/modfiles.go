// Package modfiles walks an installed mod folder for the CLI and GUI file views.
package modfiles

import (
	"io/fs"
	"os"
	"path/filepath"
)

// MaxEntries caps a listing so a huge or damaged directory cannot hang output.
const MaxEntries = 2000

// File is one entry inside a mod's installed folder.
type File struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	IsDir bool   `json:"is_dir"`
}

// Collect walks root and returns its entries relative to root.
func Collect(root string) ([]File, error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}

	if !info.IsDir() {
		return []File{}, nil
	}

	files := make([]File, 0, 64)

	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}

			return nil
		}

		if len(files) >= MaxEntries {
			return fs.SkipAll
		}

		if path == root {
			return nil
		}

		relative, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}

		relative = filepath.ToSlash(relative)

		if entry.IsDir() {
			files = append(files, File{Path: relative, Name: entry.Name(), IsDir: true})
			return nil
		}

		var size int64
		if fileInfo, statErr := entry.Info(); statErr == nil {
			size = fileInfo.Size()
		}

		files = append(files, File{Path: relative, Name: entry.Name(), Size: size})

		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}

	return files, nil
}

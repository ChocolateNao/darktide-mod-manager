package modfiles

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCollectListsNestedEntries(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "sub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "top.txt"), []byte("abc"), 0o644))
	require.NoError(
		t,
		os.WriteFile(filepath.Join(root, "sub", "inner.txt"), []byte("12345"), 0o644),
	)

	files, err := Collect(root)
	require.NoError(t, err)
	require.Len(t, files, 3)

	byPath := make(map[string]File, len(files))
	for _, file := range files {
		byPath[file.Path] = file
	}

	assert.Equal(t, File{Path: "sub", Name: "sub", IsDir: true}, byPath["sub"])
	assert.Equal(t, File{Path: "top.txt", Name: "top.txt", Size: 3}, byPath["top.txt"])

	assert.Equal(
		t,
		File{Path: "sub/inner.txt", Name: "inner.txt", Size: 5},
		byPath["sub/inner.txt"],
	)
}

func TestCollectStopsAtTheEntryCap(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < MaxEntries+5; i++ {
		name := filepath.Join(root, "file-"+strconv.Itoa(i))
		require.NoError(t, os.WriteFile(name, []byte("x"), 0o600))
	}

	files, err := Collect(root)
	require.NoError(t, err)
	assert.Len(t, files, MaxEntries)
}

func TestCollectAnswersEmptyForMissingOrFile(t *testing.T) {
	root := t.TempDir()
	_, err := Collect(filepath.Join(root, "missing"))
	require.Error(t, err)

	path := filepath.Join(root, "single.txt")
	require.NoError(t, os.WriteFile(path, []byte("x"), 0o644))

	files, err := Collect(path)
	require.NoError(t, err)
	assert.Empty(t, files)
}

package cli

import (
	"bufio"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetGoVersionFromMod(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		expected string
	}{
		{"Valid go version", "module test\n\ngo 1.26\n", "1.26"},
		{"Valid go version with patch", "module test\n\ngo 1.26.1\n", "1.26.1"},
		{"With inline comment", "module test\n\ngo 1.26 // minimum version\n", "1.26"},
		{"With preceding spaces", "module test\n  go 1.25\n", "1.25"},
		{"No version", "module test\n", ""},
		{"Empty file", "", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, getGoVersionFromMod(tt.content))
		})
	}
}

func TestIsSupportedGoVersion(t *testing.T) {
	tests := []struct {
		name     string
		current  string
		min      string
		expected bool
	}{
		{"Exact match", "1.26", "1.26", true},
		{"Newer patch", "1.26.1", "1.26", true},
		{"Newer minor", "1.27", "1.26", true},
		{"Older version", "1.25", "1.26", false},
		{"Older patch", "1.26.0", "1.26.1", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, isSupportedGoVersion(tt.current, tt.min))
		})
	}
}

func TestConfirmEOF(t *testing.T) {
	// swap global reader
	oldStdinReader := stdinReader
	defer func() { stdinReader = oldStdinReader }()

	r, w, err := os.Pipe()
	assert.NoError(t, err)

	stdinReader = bufio.NewReader(r)

	// close pipe to trigger eof
	_ = w.Close()

	// fallback to default on eof
	assert.True(t, confirm("test", true))
	assert.False(t, confirm("test", false))
}

func setStdin(t *testing.T, input string) {
	old := stdinReader
	stdinReader = bufio.NewReader(strings.NewReader(input))
	t.Cleanup(func() { stdinReader = old })
}

func TestConfirm(t *testing.T) {
	tests := []struct {
		input    string
		def      bool
		expected bool
	}{
		{"y\n", false, true},
		{"YES\n", false, true},
		{"n\n", true, false},
		{"maybe\n", true, false},
		{"\n", true, true},
		{"\n", false, false},
	}

	for _, tt := range tests {
		setStdin(t, tt.input)
		assert.Equal(t, tt.expected, confirm("test", tt.def), "input %q", tt.input)
	}
}

// checks the files startproject generates and their package names
func assertProjectFiles(t *testing.T, dir, name string) {
	t.Helper()

	files := map[string]string{filepath.Join(dir, "main.go"): "main"}
	for _, f := range []string{"base", "constants", "errors", "job", "record", "settings", "spider"} {
		files[filepath.Join(dir, name, f+".go")] = name
	}

	for path, pkg := range files {
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.PackageClauseOnly)
		if assert.NoError(t, err, path) {
			assert.Equal(t, pkg, f.Name.Name, path)
		}
	}

	assert.DirExists(t, filepath.Join(dir, name, "pipelines"))
	assert.NoFileExists(t, filepath.Join(dir, name, "pipeline.go"))
}

func TestGenerateFiles(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	templateFiles, err := fs.Glob(templatesFS, "templates/*.tmpl")
	require.NoError(t, err)

	generateFiles("demo", templateFiles)
	assertProjectFiles(t, dir, "demo")
}

func TestStartprojectCmd(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	// skip go mod tidy
	setStdin(t, "n\n")

	startprojectCmd.Run(startprojectCmd, []string{"demo"})

	assertProjectFiles(t, dir, "demo")
	mod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	require.NoError(t, err)
	assert.Contains(t, string(mod), "module demo")
}

func TestStartprojectCmdInvalidName(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	for _, name := range []string{" ", ".", "../demo", "a/b"} {
		startprojectCmd.Run(startprojectCmd, []string{name})
	}

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestStartprojectCmdExistingDir(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	require.NoError(t, os.Mkdir("demo", 0755))
	setStdin(t, "n\n")

	startprojectCmd.Run(startprojectCmd, []string{"demo"})

	assert.NoFileExists(t, filepath.Join(dir, "main.go"))
}

func TestStartprojectCmdOldGoMod(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	mod := "module demo\n\ngo 1.20\n"
	require.NoError(t, os.WriteFile("go.mod", []byte(mod), 0644))

	// files are generated, dependencies are not resolved
	startprojectCmd.Run(startprojectCmd, []string{"demo"})

	assertProjectFiles(t, dir, "demo")
	got, err := os.ReadFile("go.mod")
	require.NoError(t, err)
	assert.Equal(t, mod, string(got))
}

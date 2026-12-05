package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// creates a project like startproject does, root/go.mod and root/demo/base.go
func newTestProject(t *testing.T) string {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module demo\n"), 0644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "demo", "pipelines"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "demo", "base.go"), []byte("package demo\n"), 0644))
	return root
}

func TestPipelineCmd(t *testing.T) {
	root := newTestProject(t)
	t.Chdir(root)

	pipelineCmd.Run(pipelineCmd, []string{"ExportA"})
	pipelineCmd.Run(pipelineCmd, []string{"export-b"})

	dir := filepath.Join(root, "demo", "pipelines")
	assert.FileExists(t, filepath.Join(dir, "ExportA.go"))
	assert.FileExists(t, filepath.Join(dir, "export-b.go"))

	// pipelines share a package, so their funcs must not clash
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	require.NoError(t, err)

	funcs := map[string]int{}
	for _, name := range files {
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		require.NoError(t, err)
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil {
				funcs[fn.Name.Name]++
			}
		}
	}
	assert.Equal(t, map[string]int{"NewExportA": 1, "NewExportb": 1}, funcs)
}

func TestPipelineCmdNoProject(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	pipelineCmd.Run(pipelineCmd, []string{"ExportA"})

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestFindPipelinesPath(t *testing.T) {
	root := newTestProject(t)
	want := filepath.Join(root, "demo", "pipelines")

	for _, cwd := range []string{root, filepath.Join(root, "demo"), want} {
		t.Chdir(cwd)
		got, ok := findPipelinesPath()
		assert.True(t, ok, cwd)
		assert.Equal(t, want, got, cwd)
	}

	// project folder nested below the module root
	nested := filepath.Join(root, "nested", "proj")
	require.NoError(t, os.MkdirAll(filepath.Join(nested, "pipelines"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(nested, "base.go"), []byte("package proj\n"), 0644))
	require.NoError(t, os.Remove(filepath.Join(root, "demo", "base.go")))

	t.Chdir(filepath.Join(nested, "pipelines"))
	got, ok := findPipelinesPath()
	assert.True(t, ok)
	assert.Equal(t, ".", got)

	// no go.mod
	t.Chdir(t.TempDir())
	_, ok = findPipelinesPath()
	assert.False(t, ok)
}

func TestCapitalizeFirstLetter(t *testing.T) {
	assert.Equal(t, "", capitalizeFirstLetter(""))
	assert.Equal(t, "Export", capitalizeFirstLetter("export"))
	assert.Equal(t, "Export", capitalizeFirstLetter("Export"))
	assert.Equal(t, "Ünicode", capitalizeFirstLetter("ünicode"))
}

func TestRemoveSpecialChars(t *testing.T) {
	assert.Equal(t, "export2Csv", removeSpecialChars("export-2_Csv!"))
	assert.Equal(t, "", removeSpecialChars("-_!"))
}

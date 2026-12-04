package gos

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/builtin/pipelines/testutils"
	"github.com/tech-engine/goscrapy/pkg/logger"
	"github.com/tech-engine/goscrapy/pkg/tui"
)

type fakeDashboard struct {
	tui.IDashboard
	err error
}

func (d fakeDashboard) Run() error { return d.err }

func TestStartWithTUIReturnsDashboardError(t *testing.T) {
	app, err := New[*testutils.DummyRecord](&Config{Logger: logger.NewNoopLogger()})
	require.NoError(t, err)

	errTUI := errors.New("tui failed")
	assert.ErrorIs(t, StartWithTUI(t.Context(), app, fakeDashboard{err: errTUI}), errTUI)
}

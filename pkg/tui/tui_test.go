package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/tech-engine/goscrapy/pkg/telemetry/stats"
	"github.com/tech-engine/goscrapy/pkg/worker"
)

func TestViewLanes(t *testing.T) {
	m := newModel(NewLogBuffer(10))
	m.width, m.height = 120, 40

	assert.NotContains(t, m.View().Content, "Lanes:", "no lanes, no panel")

	m.currSnap.Components = map[string]stats.ComponentSnapshot{
		"Lane/browser": worker.LaneSnapshot{Workers: 4, Busy: 3, Queued: 120},
		"Lane/api":     worker.LaneSnapshot{Workers: 2},
	}
	view := ansi.Strip(m.View().Content)
	assert.Contains(t, view, "browser: 3/4 busy, 120 queued")
	assert.Contains(t, view, "api: 0/2 busy, 0 queued")
	assert.Less(t, strings.Index(view, "api:"), strings.Index(view, "browser:"), "sorted by downloader")
}

type rowsSnapshot []stats.Row

func (r rowsSnapshot) Rows() []stats.Row {
	return r
}

func TestViewRows(t *testing.T) {
	m := newModel(NewLogBuffer(10))
	m.width, m.height = 120, 40

	m.currSnap.Components = map[string]stats.ComponentSnapshot{
		"solver": rowsSnapshot{
			{
				Label: "second",
				Value: "2 solved",
			},
			{
				Label: "first",
				Value: "1 solved",
			},
		},
		"alpha": rowsSnapshot{
			{
				Label: "rendered",
				Value: "3",
			},
		},
		"empty":   rowsSnapshot{},
		"unknown": "no rows",
	}

	view := ansi.Strip(m.View().Content)
	assert.Contains(t, view, "second: 2 solved")
	assert.Contains(t, view, "rendered: 3")
	assert.NotContains(t, view, "empty:", "no rows, no box")
	assert.NotContains(t, view, "unknown:")
	assert.Less(t, strings.Index(view, "alpha:"), strings.Index(view, "solver:"), "sorted by name")
	assert.Less(t, strings.Index(view, "second:"), strings.Index(view, "first:"), "rows in their order")
}

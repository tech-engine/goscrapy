package tui

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/tech-engine/goscrapy/pkg/telemetry/stats"
	"github.com/tech-engine/goscrapy/pkg/worker"
)

func TestViewLanes(t *testing.T) {
	m := newModel(NewLogBuffer(10))
	m.width, m.height = 120, 40

	assert.NotContains(t, m.View(), "Lanes:", "no lanes, no panel")

	m.currSnap.Components = map[string]stats.ComponentSnapshot{
		"Lane/browser": worker.LaneSnapshot{Workers: 4, Busy: 3, Queued: 120},
		"Lane/api":     worker.LaneSnapshot{Workers: 2},
	}
	view := m.View()
	assert.Contains(t, view, "browser: 3/4 busy, 120 queued")
	assert.Contains(t, view, "api: 0/2 busy, 0 queued")
	assert.Less(t, strings.Index(view, "api:"), strings.Index(view, "browser:"), "sorted by downloader")
}

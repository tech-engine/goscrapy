package tui

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/tech-engine/goscrapy/pkg/builtin/middlewares"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/telemetry/stats"
	"github.com/tech-engine/goscrapy/pkg/worker"
)

var (
	titleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#FAFAFA")).
			Background(lipgloss.Color("#7D56F4")).
			Padding(0, 1)

	metricLabelStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("#7D56F4")).
				Bold(true)

	metricValueStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("#FAFAFA"))

	successStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#04B575"))
	errorStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("#EF4444"))
	warnStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("#F59E0B"))

	boxStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("#7D56F4")).
			Padding(1).
			MarginRight(1)

	logStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("#3C3C3C")).
			Padding(0, 1)
)

type model struct {
	logBuffer  *LogBuffer
	lastSnap   stats.GlobalSnapshot
	currSnap   stats.GlobalSnapshot
	currentRPS float64
	width      int
	height     int
}

func newModel(lb *LogBuffer) model {
	return model{
		logBuffer: lb,
	}
}

func (m model) Init() tea.Cmd {
	return nil
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		if msg.String() == "q" || msg.String() == "ctrl+c" {
			return m, tea.Quit
		}
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
	case stats.GlobalSnapshot:
		m.lastSnap = m.currSnap
		m.currSnap = msg

		currHttp, okCurr := m.currSnap.Components["http"].(middlewares.HttpMetrics)
		lastHttp, okLast := m.lastSnap.Components["http"].(middlewares.HttpMetrics)

		// calculate current RPS
		if okCurr && okLast && !currHttp.StartTime.IsZero() && m.currSnap.Interval > 0 {
			delta := currHttp.TotalRequests - lastHttp.TotalRequests
			m.currentRPS = float64(delta) / m.currSnap.Interval.Seconds()
		}

		return m, nil
	}
	return m, nil
}

func (m model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	return v
}

func (m model) render() string {
	if m.width == 0 {
		return "Initialising..."
	}

	header := titleStyle.Render("GoScrapy TUI Dashboard")
	currHttp, _ := m.currSnap.Components["http"].(middlewares.HttpMetrics)
	uptime := fmt.Sprintf("Uptime: %s", m.currSnap.Uptime.Truncate(time.Second))

	// statistics panels
	statsRows := []string{
		fmt.Sprintf("%s %d", metricLabelStyle.Render("Requests:"), currHttp.TotalRequests),
		fmt.Sprintf("%s %s", metricLabelStyle.Render("Bandwidth:"), formatBytes(currHttp.TotalBytes)),
		fmt.Sprintf("%s %.2f req/s", metricLabelStyle.Render("Speed:    "), m.currentRPS),
		fmt.Sprintf("%s %s", metricLabelStyle.Render("Latency:  "), currHttp.AvgLatency.Truncate(time.Millisecond)),
	}
	// widths and heights include the border
	statsBox := boxStyle.Width(m.width/2 - 2).Render(lipgloss.JoinVertical(lipgloss.Left, statsRows...))

	// status code breakdown
	statusRows := []string{metricLabelStyle.Render("Status Codes:")}
	for code, count := range currHttp.StatusCodes {
		style := successStyle
		if code >= 400 {
			style = errorStyle
		} else if code >= 300 {
			style = warnStyle
		}
		statusRows = append(statusRows, fmt.Sprintf("  %d: %s", code, style.Render(fmt.Sprint(count))))
	}
	statusBox := boxStyle.Width(m.width/2 - 2).MaxHeight(8).Render(lipgloss.JoinVertical(lipgloss.Left, statusRows...))

	panels := lipgloss.JoinHorizontal(lipgloss.Top, statsBox, statusBox)
	names := slices.Sorted(maps.Keys(m.currSnap.Components))
	wideBox := boxStyle.Padding(0, 1).Width(m.width - 3)

	// a row per lane, by downloader
	laneRows := []string{metricLabelStyle.Render("Lanes:")}
	for _, name := range names {
		lane, ok := m.currSnap.Components[name].(worker.LaneSnapshot)
		if !ok {
			continue
		}
		laneRows = append(laneRows, fmt.Sprintf("  %s: %s", strings.TrimPrefix(name, "Lane/"),
			metricValueStyle.Render(fmt.Sprintf("%d/%d busy, %d queued", lane.Busy, lane.Workers, lane.Queued))))
	}
	if len(laneRows) > 1 {
		lanesBox := wideBox.Render(lipgloss.JoinVertical(lipgloss.Left, laneRows...))
		panels = lipgloss.JoinVertical(lipgloss.Left, panels, lanesBox)
	}

	// a box per component with rows of its own, by name
	for _, name := range names {
		snap, ok := m.currSnap.Components[name].(stats.IRowsSnapshot)
		if !ok {
			continue
		}

		rows := snap.Rows()
		if len(rows) == 0 {
			continue
		}

		lines := []string{metricLabelStyle.Render(name + ":")}
		for _, r := range rows {
			lines = append(lines, fmt.Sprintf("  %s: %s", r.Label, metricValueStyle.Render(r.Value)))
		}
		box := wideBox.Render(lipgloss.JoinVertical(lipgloss.Left, lines...))
		panels = lipgloss.JoinVertical(lipgloss.Left, panels, box)
	}

	footer := "Press 'q' or 'Ctrl+C' to exit dashboard and return to terminal"

	// height budgeting to prevent overflow
	headerHeight := lipgloss.Height(header)
	uptimeHeight := lipgloss.Height(uptime)
	panelsHeight := lipgloss.Height(panels)
	footerHeight := lipgloss.Height(footer)

	// total lines taken by non-log components including JoinVertical newlines
	fixedLines := headerHeight + uptimeHeight + panelsHeight + footerHeight + 4
	available := max(m.height-fixedLines-1, 3)

	// effective height for logs inside the border
	maxLogs := max(available-2, 1)

	logs := m.logBuffer.GetLogs()
	var logContent strings.Builder

	start := 0
	if len(logs) > maxLogs {
		start = len(logs) - maxLogs
	}

	for _, l := range logs[start:] {
		color := lipgloss.Color("#A0A0A0")
		if strings.Contains(l, "DEBUG") {
			color = lipgloss.Color("#626262")
		} else if strings.Contains(l, "INFO") {
			color = lipgloss.Color("#00D7AF")
		} else if strings.Contains(l, "WARN") {
			color = lipgloss.Color("#FFAF00")
		} else if strings.Contains(l, "ERROR") {
			color = lipgloss.Color("#FF5F87")
		}

		// truncate long lines to prevent wrapping
		limit := m.width - 8
		if len(l) > limit && limit > 5 {
			l = l[:limit-3] + "..."
		}
		logContent.WriteString(lipgloss.NewStyle().Foreground(color).Render(l))
		logContent.WriteString("\n")
	}

	logView := logStyle.Width(m.width - 2).Height(maxLogs + 2).Render(logContent.String())

	// assemble final view
	totalView := lipgloss.JoinVertical(
		lipgloss.Left,
		header,
		uptime,
		panels,
		logView,
		footer,
	)

	// ensure the entire view fits the window
	return lipgloss.NewStyle().
		MaxWidth(m.width).
		MaxHeight(m.height).
		Render(totalView)
}

// dashboard implements IDashboard.
type dashboard struct {
	program   *tea.Program
	logBuffer *LogBuffer
	logger    core.ILogger
}

// Represents a dashboard that can observe stats and run.
type IDashboard interface {
	stats.IStatsObserver
	Run() error
}

// New creates a new Dashboard.
func New(logger core.ILogger) IDashboard {
	lb := NewLogBuffer(500)

	program := tea.NewProgram(newModel(lb))

	return &dashboard{
		program:   program,
		logBuffer: lb,
		logger:    logger,
	}
}

// implements stats.StatsObserver.
func (d *dashboard) OnSnapshot(snap stats.GlobalSnapshot) {
	d.program.Send(snap)
}

// Run starts the dashboard. It redirects the provided logger to the dashboard's
// internal buffer, runs the TUI (blocking), and restores the logger on exit.
func (d *dashboard) Run() error {
	// redirect logger to capture buffer if it's configurable
	if cl, ok := d.logger.(core.IConfigurableLogger); ok {
		cl.WithWriter(NewLogWriter(d.logBuffer))
		defer cl.WithWriter(os.Stderr)
	}

	// blocks until quit
	_, err := d.program.Run()

	return err
}

func formatBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

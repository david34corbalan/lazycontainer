package main

import (
	"context"
	"errors"
	"fmt"
	tea "github.com/charmbracelet/bubbletea"
	container "lazycontainer/pkg/container"
	image "lazycontainer/pkg/image"
	network "lazycontainer/pkg/network"
	termui "lazycontainer/pkg/termui"
	volume "lazycontainer/pkg/volume"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/table"
	"github.com/charmbracelet/bubbles/viewport"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

func TestLoadImageInfoWithoutSelectedImage(t *testing.T) {
	m := model{
		imageTable: table.New(
			table.WithColumns([]table.Column{{Title: "Images", Width: 10}}),
			table.WithRows([]table.Row{}),
		),
	}

	m.loadImageInfo()

	if m.infoBox != "No image selected" {
		t.Fatalf("infoBox = %q, want %q", m.infoBox, "No image selected")
	}
}

func TestViewFillsTerminal(t *testing.T) {
	cols := []table.Column{{Title: "Containers", Width: 10}, {Title: "", Width: 25}}
	icols := []table.Column{{Title: "Images", Width: 10}, {Title: "", Width: 25}}
	m := model{
		containersTable: table.New(table.WithColumns(cols), table.WithFocused(true)),
		imageTable:      table.New(table.WithColumns(icols)),
		containerTab:    containerInfoTab,
		logsViewport:    viewport.New(10, 10),
	}
	for _, size := range [][2]int{{120, 40}, {80, 24}, {200, 60}} {
		m.resize(size[0], size[1])
		out := m.View()
		if h := lipgloss.Height(out); h != size[1] {
			t.Errorf("%v: height = %d", size, h)
		}
		if w := lipgloss.Width(out); w != size[0] {
			t.Errorf("%v: width = %d", size, w)
		}
	}
}

func TestLogsStartAtBottom(t *testing.T) {
	m := model{logsViewport: viewport.New(20, 5)}
	m.logsViewport.SetContent("1\n2\n3\n4\n5\n6\n7\n8\n9\n10")
	m.logsViewport.GotoBottom()
	if !m.logsViewport.AtBottom() {
		t.Fatal("viewport should be at bottom")
	}
	m.resize(100, 30)
	if !m.logsViewport.AtBottom() {
		t.Fatal("resize should keep viewport at bottom")
	}
}

func TestLogsViewWithScrollbarKeepsSize(t *testing.T) {
	cols := []table.Column{{Title: "C", Width: 10}, {Title: "", Width: 25}}
	m := model{
		containersTable: table.New(table.WithColumns(cols), table.WithFocused(true)),
		imageTable:      table.New(table.WithColumns(cols)),
		containerTab:    containerLogsTab,
		logsViewport:    viewport.New(10, 10),
	}
	m.resize(120, 40)
	m.appendLogs(strings.Split(strings.Repeat("line\n", 500), "\n"))
	out := m.View()
	if lipgloss.Height(out) != 40 || lipgloss.Width(out) != 120 {
		t.Errorf("size = %dx%d", lipgloss.Width(out), lipgloss.Height(out))
	}
	if !strings.Contains(out, "█") {
		t.Error("scrollbar thumb not rendered")
	}
}

// isVolumes reports whether pane 2 shows the volumes tab.
func isVolumes(m model) bool { return m.pane2 == tabVolumes }

func newTestModel() model {
	cols := []table.Column{{Title: "C", Width: 10}, {Title: "", Width: 25}}
	m := model{
		containersTable: table.New(table.WithColumns(cols), table.WithFocused(true)),
		imageTable:      table.New(table.WithColumns(cols)),
		containerTab:    containerInfoTab,
		logsViewport:    viewport.New(10, 10),
		// stats never run the CLI in tests; answers come from fakes
		getStats:   func(string) (container.Stats, error) { return container.Stats{}, container.ErrNotRunning },
		statsRetry: time.Nanosecond, // a retry tick fires at once: tests never sleep
	}
	m.resize(120, 40)
	return m
}

func click(x, y int) tea.MouseMsg {
	return tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress}
}

func TestClickFocusesPane(t *testing.T) {
	m := newTestModel()
	leftW, _, topH, _ := m.layout()
	cases := []struct {
		name string
		x, y int
		want pane
	}{
		{"images", 5, topH + 2, paneImages},
		{"info", leftW + 5, 5, paneInfo},
		{"containers", 5, 2, paneContainers},
	}
	for _, c := range cases {
		next, _ := m.Update(click(c.x, c.y))
		m = next.(model)
		if m.focus != c.want {
			t.Errorf("%s: focus = %d, want %d", c.name, m.focus, c.want)
		}
		if got := m.containersTable.Focused(); got != (c.want == paneContainers) {
			t.Errorf("%s: containers focused = %v", c.name, got)
		}
		if got := m.imageTable.Focused(); got != (c.want == paneImages) {
			t.Errorf("%s: images focused = %v", c.name, got)
		}
	}
	// moving the focus never changes what the details panel shows
	m.focusPane(paneImages)
	m.focusPane(paneInfo)
	if m.source != paneContainers {
		t.Errorf("source = %d, want containers (unchanged)", m.source)
	}
	// click outside the terminal is ignored
	next, _ := m.Update(click(500, 500))
	if next.(model).focus != paneInfo {
		t.Error("click outside changed focus")
	}
}

func TestTabCyclesThreePanes(t *testing.T) {
	m := newTestModel()
	want := []pane{paneImages, paneInfo, paneContainers}
	for _, w := range want {
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyTab})
		m = next.(model)
		if m.focus != w {
			t.Fatalf("focus = %d, want %d", m.focus, w)
		}
	}
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	if next.(model).focus != paneInfo {
		t.Error("shift+tab should go back to the info panel")
	}
}

func TestFocusedPaneHasDistinctBorder(t *testing.T) {
	if paneStyle(true).GetBorderStyle() == paneStyle(false).GetBorderStyle() {
		t.Fatal("focused and unfocused borders must differ")
	}
	m := newTestModel()
	for _, p := range []pane{paneContainers, paneImages, paneInfo} {
		m.focusPane(p)
		out := m.View()
		// exactly one panel is drawn with the thick border (3 corners... top-left one)
		if n := strings.Count(out, "┏"); n != 1 {
			t.Errorf("focus %d: %d thick panels, want 1", p, n)
		}
		if lipgloss.Height(out) != 40 || lipgloss.Width(out) != 120 {
			t.Errorf("focus %d: size %dx%d", p, lipgloss.Width(out), lipgloss.Height(out))
		}
	}
}

func TestTabsCycleIncludesStats(t *testing.T) {
	m := newTestModel()
	seen := []string{}
	for i := 0; i < 4; i++ {
		m.cycleTab(1)
		seen = append(seen, m.containerTab)
	}
	if strings.Join(seen, ",") != "Logs,Stats,Config,Info" {
		t.Errorf("tab order = %v", seen)
	}
	m.cycleTab(-1)
	if m.containerTab != containerConfigTab {
		t.Errorf("left from Info = %q, want Config", m.containerTab)
	}
}

func TestParseStats(t *testing.T) {
	raw := `[{"blockReadBytes":302827520,"blockWriteBytes":311296,"cpuUsageUsec":29942191,"cpuUtilization":0.03,"id":"web","memoryLimitBytes":4294967296,"memoryUsageBytes":343715840,"networkRxBytes":18525,"networkTxBytes":5981,"numProcesses":52}]`
	s, err := container.ParseStats([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != "web" || s.NumProcesses != 52 || s.MemoryLimitBytes != 4294967296 || s.NetworkRxBytes != 18525 {
		t.Errorf("unexpected stats: %+v", s)
	}
	if got := s.CPUPercent(); got < 2.99 || got > 3.01 {
		t.Errorf("CPUPercent = %f", got)
	}
	if _, err := container.ParseStats([]byte(`[]`)); err == nil {
		t.Error("empty list should fail")
	}
	if _, err := container.ParseStats([]byte(`nope`)); err == nil {
		t.Error("invalid JSON should fail")
	}
}

func TestStatsViewRendersAndKeepsSize(t *testing.T) {
	m := newTestModel()
	m.setContainers([]container.Container{{ID: "web", Name: "web", State: "running", Image: "img"}})
	m.containerTab = containerStatsTab

	if !strings.Contains(m.View(), "Loading stats") {
		t.Error("expected loading state")
	}
	next, _ := m.Update(statsMsg{id: "web", stats: container.Stats{
		ID: "web", CPUUtilization: 0.5, MemoryUsageBytes: 1 << 30, MemoryLimitBytes: 4 << 30, NumProcesses: 7,
	}})
	m = next.(model)
	out := m.View()
	for _, want := range []string{"CPU", "50.0%", "Memory", "25.0%", "1.0 GiB / 4.0 GiB", "Procs"} {
		if !strings.Contains(out, want) {
			t.Errorf("stats view missing %q", want)
		}
	}
	if lipgloss.Height(out) != 40 || lipgloss.Width(out) != 120 {
		t.Errorf("size %dx%d", lipgloss.Width(out), lipgloss.Height(out))
	}

	next, _ = m.Update(statsMsg{id: "web", err: errors.New("no such container")})
	if !strings.Contains(next.(model).View(), "Stats unavailable") {
		t.Error("expected error state")
	}
}

func TestStaleStatsTickIsIgnored(t *testing.T) {
	m := newTestModel()
	m.containerTab = containerStatsTab
	m.statsGen = 5
	if _, cmd := m.Update(statsTickMsg{gen: 4}); cmd != nil {
		t.Error("stale tick must stop its loop")
	}
	m.containerTab = containerInfoTab
	if _, cmd := m.Update(statsTickMsg{gen: 5}); cmd != nil {
		t.Error("tick must stop when stats tab is not visible")
	}
}

func TestStatsRefetchOnSelectionChange(t *testing.T) {
	m := newTestModel()
	m.setContainers([]container.Container{{ID: "a", Name: "a"}, {ID: "b", Name: "b"}})
	m.containerTab = containerStatsTab
	gen := m.statsGen
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if cmd == nil || next.(model).statsGen == gen {
		t.Error("moving the selection on the stats tab should restart the stats loop")
	}
}

func TestTabBarVisibleOnEveryFocus(t *testing.T) {
	m := newTestModel()
	for _, p := range []pane{paneContainers, paneImages, paneInfo, paneImages} {
		m.focusPane(p)
		out := m.View()
		for _, tab := range containerTabs {
			if !strings.Contains(out, tab) {
				t.Errorf("focus %d: tab %q missing", p, tab)
			}
		}
	}
	// pressing tab from a fresh start must not hide the tabs
	m = newTestModel()
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if !strings.Contains(next.(model).View(), containerStatsTab) {
		t.Error("tabs disappeared after pressing tab")
	}
}

func TestEnterOnContainerMovesFocusToDetails(t *testing.T) {
	m := newTestModel()
	m.setContainers([]container.Container{{ID: "web", Name: "web", State: "running", Image: "img"}})
	m.containerTab = containerStatsTab

	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(model)
	if m.focus != paneInfo || m.source != paneContainers {
		t.Fatalf("focus=%d source=%d, want details focused showing a container", m.focus, m.source)
	}
	if m.containersTable.Focused() {
		t.Error("containers table should be blurred")
	}
	if cmd == nil {
		t.Error("stats tab should start sampling on enter")
	}

	// from the details panel the tabs still switch (with [ ])
	next, _ = m.Update(key("["))
	if next.(model).containerTab != containerLogsTab {
		t.Errorf("[ in details panel: tab = %q", next.(model).containerTab)
	}
}

func TestEnterOnImageKeepsFocusOnImages(t *testing.T) {
	m := newTestModel()
	m.focusPane(paneImages)
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(model)
	if m.focus != paneImages {
		t.Errorf("focus = %d, want images (unchanged behavior)", m.focus)
	}
}

func statsModel() model {
	m := newTestModel()
	m.setContainers([]container.Container{{ID: "web", Name: "web", State: "running", Image: "img"}})
	m.containerTab = containerStatsTab
	m.source = paneContainers
	m.statsGen = 1
	return m
}

func TestStatsSurviveContainerRestart(t *testing.T) {
	m := statsModel()
	good := container.Stats{ID: "web", CPUUtilization: 0.5, MemoryUsageBytes: 1 << 30, MemoryLimitBytes: 4 << 30}

	next, cmd := m.Update(statsMsg{gen: 1, id: "web", stats: good})
	m = next.(model)
	if cmd == nil {
		t.Fatal("loop must schedule the next sample")
	}

	// container restarts: the CLI answers with no stats
	next, cmd = m.Update(statsMsg{gen: 1, id: "web", err: container.ErrNotRunning})
	m = next.(model)
	if cmd == nil {
		t.Fatal("loop must keep polling while the container is down")
	}
	out := m.View()
	if !strings.Contains(out, "50.0%") || !strings.Contains(out, "waiting for it") {
		t.Errorf("last sample / notice not shown while restarting:\n%s", out)
	}

	// it comes back: fresh numbers replace the notice
	next, _ = m.Update(statsMsg{gen: 1, id: "web", stats: container.Stats{ID: "web", CPUUtilization: 0.1, MemoryLimitBytes: 4 << 30}})
	out = next.(model).View()
	if !strings.Contains(out, "10.0%") || strings.Contains(out, "waiting for it") {
		t.Error("stats did not recover after restart")
	}
}

func TestStatsNeverShowOtherContainersNumbers(t *testing.T) {
	m := statsModel()
	m.setContainers([]container.Container{
		{ID: "web", Name: "web", State: "running", Image: "img"},
		{ID: "other", Name: "other", State: "running", Image: "img"},
	})
	m = selectNamed(m, "web")
	// the cache holds a good sample of ANOTHER container only
	next, _ := m.Update(statsMsg{gen: 1, id: "other", stats: container.Stats{CPUUtilization: 0.9, MemoryLimitBytes: 1}})
	m = next.(model)
	next, _ = m.Update(statsMsg{gen: 1, id: "web", err: container.ErrNotRunning})
	out := next.(model).View()
	if strings.Contains(out, "90.0%") {
		t.Error("showing another container's last sample")
	}
}

func TestStatsLoopStopsWhenTabHidden(t *testing.T) {
	m := statsModel()
	m.containerTab = containerInfoTab
	if _, cmd := m.Update(statsMsg{gen: 1, id: "web", stats: container.Stats{}}); cmd != nil {
		t.Error("no new sample when the stats tab is not visible")
	}
	if _, cmd := m.Update(statsMsg{gen: 0, id: "web"}); cmd != nil {
		t.Error("answer of a replaced loop must be ignored")
	}
}

func TestParseStatsEmptyMeansNotRunning(t *testing.T) {
	if _, err := container.ParseStats([]byte(`[]`)); !errors.Is(err, container.ErrNotRunning) {
		t.Errorf("err = %v, want ErrNotRunning", err)
	}
}

func sampleContainers() []container.Container {
	return []container.Container{
		{ID: "valkey.deploy", Name: "valkey", Service: "valkey", Project: "deploy", State: "running"},
		{ID: "buildkit", Name: "buildkit", State: "running"},
		{ID: "billing-api.deploy", Name: "billing-api", Service: "billing-api", Project: "deploy", State: "stopped"},
		{ID: "platform_postgres", Name: "postgres", Service: "postgres", Project: "web", State: "running"},
	}
}

func TestBuildRowsGroupsByProject(t *testing.T) {
	rows, tableRows := buildRows(sampleContainers(), nil)
	var titles []string
	for _, r := range tableRows {
		titles = append(titles, strings.TrimSpace(r[0]))
	}
	want := []string{
		"▾ deploy", "○ billing-api", "● valkey", // sorted by service name
		"▾ web", "● postgres",
		"▾ standalone", "● buildkit", // non-compose containers last
	}
	if strings.Join(titles, "|") != strings.Join(want, "|") {
		t.Errorf("rows = %v\nwant  %v", titles, want)
	}
	if got := tableRows[0][1]; got != "1/2 up" {
		t.Errorf("deploy summary = %q, want 1/2 up", got)
	}
	if len(rows) != len(tableRows) {
		t.Fatalf("rows/tableRows mismatch: %d vs %d", len(rows), len(tableRows))
	}
	for i, r := range rows {
		if r.header != strings.HasPrefix(tableRows[i][0], "▾") {
			t.Errorf("row %d header flag mismatch", i)
		}
	}
}

func TestBuildRowsWithoutComposeHasOneGroup(t *testing.T) {
	_, tableRows := buildRows([]container.Container{{ID: "a", Name: "a", State: "running"}}, nil)
	if len(tableRows) != 2 || !strings.Contains(tableRows[0][0], "standalone") {
		t.Errorf("rows = %v", tableRows)
	}
	if rows, tr := buildRows(nil, nil); len(rows) != 0 || len(tr) != 0 {
		t.Error("no containers must give no rows")
	}
}

func TestCursorSkipsProjectHeaders(t *testing.T) {
	m := newTestModel()
	m.setContainers(sampleContainers())
	if c, ok := m.selectedContainer(); !ok || c.Name != "billing-api" {
		t.Fatalf("initial selection = %+v ok=%v, want first container", c, ok)
	}
	var seen []string
	for i := 0; i < 6; i++ {
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
		m = next.(model)
		c, ok := m.selectedContainer()
		if !ok {
			t.Fatalf("step %d: cursor stopped on a header (row %d)", i, m.containersTable.Cursor())
		}
		seen = append(seen, c.Name)
	}
	if strings.Join(seen, ",") != "valkey,postgres,buildkit,buildkit,buildkit,buildkit" {
		t.Errorf("down sequence = %v", seen)
	}
	for i := 0; i < 8; i++ {
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyUp})
		m = next.(model)
		if _, ok := m.selectedContainer(); !ok {
			t.Fatalf("up step %d: cursor on a header", i)
		}
	}
	if c, _ := m.selectedContainer(); c.Name != "billing-api" {
		t.Errorf("after going up, selected %q, want billing-api", c.Name)
	}
}

func TestSetContainersKeepsSelectionByID(t *testing.T) {
	m := newTestModel()
	m.setContainers(sampleContainers())
	m.containersTable.SetCursor(2) // valkey
	if c, _ := m.selectedContainer(); c.ID != "valkey.deploy" {
		t.Fatalf("setup: selected %q", c.ID)
	}
	// a new container appears before it: selection must follow valkey
	more := append(sampleContainers(), container.Container{ID: "a.deploy", Name: "a", Project: "deploy", Service: "a", State: "running"})
	m.setContainers(more)
	if c, _ := m.selectedContainer(); c.ID != "valkey.deploy" {
		t.Errorf("selection moved to %q after refresh", c.ID)
	}
	// selected container disappears: falls back to a container, never a header
	m.setContainers([]container.Container{{ID: "x", Name: "x", State: "running"}})
	if c, ok := m.selectedContainer(); !ok || c.ID != "x" {
		t.Errorf("fallback selection = %+v ok=%v", c, ok)
	}
	m.setContainers(nil)
	if _, ok := m.selectedContainer(); ok {
		t.Error("empty list must have no selection")
	}
}

func TestViewShowsServiceNamesAndProjects(t *testing.T) {
	m := newTestModel()
	m.setContainers(sampleContainers())
	out := m.View()
	for _, want := range []string{"deploy", "billing-api", "valkey", "web", "standalone", "buildkit", "1/2 up"} {
		if !strings.Contains(out, want) {
			t.Errorf("view missing %q", want)
		}
	}
	if strings.Contains(out, "valkey.deploy") {
		t.Error("compose containers should show the service name, not the full ID")
	}
	if lipgloss.Height(out) != 40 || lipgloss.Width(out) != 120 {
		t.Errorf("size %dx%d", lipgloss.Width(out), lipgloss.Height(out))
	}
}

func TestActionsOnHeaderDoNothing(t *testing.T) {
	m := newTestModel()
	m.setContainers(sampleContainers())
	m.containersTable.SetCursor(0) // header
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(keyStop)})
	if cmd != nil || next.(model).infoBox != "No container selected" {
		t.Errorf("stop on header: cmd=%v info=%q", cmd != nil, next.(model).infoBox)
	}
}

func TestParseListComposeLabels(t *testing.T) {
	raw := `[
	 {"status":{"state":"running"},"configuration":{"id":"valkey.deploy","image":{"reference":"docker.io/valkey/valkey:8"},"labels":{"com.docker.compose.project":"deploy","com.docker.compose.service":"valkey"}}},
	 {"status":{"state":"stopped"},"configuration":{"id":"plain","image":{"reference":"alpine"},"labels":{}}},
	 {"status":{"state":"running"},"configuration":{"id":"half","image":{"reference":"x"},"labels":{"com.docker.compose.service":"svc"}}},
	 {"status":{"state":"running"},"configuration":{"id":"builder","image":{"reference":"b"},"labels":{"com.apple.container.plugin":"builder"}}}
	]`
	cs, err := container.ParseList([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 4 {
		t.Fatalf("len = %d", len(cs))
	}
	if c := cs[0]; c.Name != "valkey" || c.Project != "deploy" || c.Service != "valkey" || c.State != "running" || c.Image != "docker.io/valkey/valkey:8" || c.ID != "valkey.deploy" {
		t.Errorf("compose container = %+v", c)
	}
	if c := cs[1]; c.Name != "plain" || c.Project != "" || c.State != "stopped" {
		t.Errorf("plain container = %+v", c)
	}
	if c := cs[2]; c.Name != "half" || c.Project != "" || c.Service != "" {
		t.Errorf("service label without project must not group: %+v", c)
	}
	if c := cs[3]; c.Name != "builder" || c.Project != "" {
		t.Errorf("builder = %+v", c)
	}
	if cs, err := container.ParseList([]byte(`[]`)); err != nil || len(cs) != 0 {
		t.Errorf("empty list: %v %v", cs, err)
	}
	if _, err := container.ParseList([]byte(`nope`)); err == nil {
		t.Error("invalid JSON must fail")
	}
}

func rowFor(m model, name string) (string, bool) {
	for _, r := range m.containersTable.Rows() {
		if strings.Contains(r[0], name) {
			return r[1], true
		}
	}
	return "", false
}

func runningModel() model {
	m := newTestModel()
	m.setContainers(sampleContainers())
	// select valkey
	for i, r := range m.rows {
		if !r.header && m.containers[r.idx].Name == "valkey" {
			m.containersTable.SetCursor(i)
		}
	}
	return m
}

func TestActionKeysShowTransientStateAndClearOnDone(t *testing.T) {
	cases := []struct{ key, want string }{
		{keyStop, "stopping"},
		{keyStart, "starting"},
		{keyRestart, "restarting"},
	}
	for _, c := range cases {
		m := runningModel()
		next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(c.key)})
		m = next.(model)
		if cmd == nil {
			t.Fatalf("%s: no command", c.key)
		}
		if got, _ := rowFor(m, "valkey"); got != c.want {
			t.Errorf("%s: state = %q, want %q immediately", c.key, got, c.want)
		}
		if !strings.Contains(m.View(), c.want) {
			t.Errorf("%s: %q not rendered", c.key, c.want)
		}

		// action finished: no flash of the old cached state, a refresh is requested
		gen := m.listGen
		next, cmd = m.Update(actionDoneMsg{label: "x", id: "valkey.deploy"})
		m = next.(model)
		if got, _ := rowFor(m, "valkey"); got != c.want {
			t.Errorf("%s: state after done = %q, want %q until the fresh list arrives", c.key, got, c.want)
		}
		if cmd == nil || m.listGen != gen+1 {
			t.Errorf("%s: done must request a fresh list (gen %d -> %d)", c.key, gen, m.listGen)
		}

		// the fresh list arrives: real state replaces the transient one
		fresh := sampleContainers()
		fresh[0].State = "stopped"
		next, cmd = m.Update(listMsg{gen: m.listGen, containers: fresh})
		m = next.(model)
		if got, _ := rowFor(m, "valkey"); got != "stopped" {
			t.Errorf("%s: state after fresh list = %q, want stopped", c.key, got)
		}
		if cmd == nil || len(m.pending) != 0 || len(m.settling) != 0 {
			t.Errorf("%s: pending=%v settling=%v cmd=%v", c.key, m.pending, m.settling, cmd != nil)
		}
	}
}

func TestPendingStateWinsOverPollingWhileActionRuns(t *testing.T) {
	m := runningModel()
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(keyRestart)})
	m = next.(model)

	// the CLI reports "stopped" in the middle of a restart: still "restarting"
	mid := sampleContainers()
	mid[0].State = "stopped"
	next, cmd := m.Update(listMsg{gen: m.listGen, containers: mid})
	m = next.(model)
	if got, _ := rowFor(m, "valkey"); got != "restarting" {
		t.Errorf("state mid-restart = %q, want restarting", got)
	}
	if cmd == nil {
		t.Error("polling must continue")
	}
}

func TestPollingUpdatesStatesChangedOutsideTheApp(t *testing.T) {
	m := runningModel()
	if got, _ := rowFor(m, "billing-api"); got != "stopped" {
		t.Fatalf("setup: %q", got)
	}
	cs := sampleContainers()
	cs[2].State = "running" // someone ran `container start` elsewhere
	next, cmd := m.Update(listMsg{gen: m.listGen, containers: cs})
	m = next.(model)
	if got, _ := rowFor(m, "billing-api"); got != "running" {
		t.Errorf("state = %q, want running", got)
	}
	if hdr, _ := rowFor(m, "deploy"); hdr != "2/2 up" {
		t.Errorf("header summary = %q, want 2/2 up", hdr)
	}
	if cmd == nil {
		t.Error("loop must schedule the next refresh")
	}
	// and a new container appears
	cs = append(cs, container.Container{ID: "new", Name: "new", State: "running"})
	next, _ = m.Update(listMsg{gen: m.listGen, containers: cs})
	if _, ok := rowFor(next.(model), "new"); !ok {
		t.Error("new container not listed")
	}
}

func TestStaleListAnswerIsIgnored(t *testing.T) {
	m := runningModel()
	m.listGen = 3
	old := sampleContainers()
	old[0].State = "exited"
	next, cmd := m.Update(listMsg{gen: 2, containers: old})
	if cmd != nil {
		t.Error("stale answer must not restart the loop (the fresh one does)")
	}
	if got, _ := rowFor(next.(model), "valkey"); got != "running" {
		t.Errorf("stale answer applied: %q", got)
	}
}

func TestListErrorKeepsLastListAndRetries(t *testing.T) {
	m := runningModel()
	next, cmd := m.Update(listMsg{gen: m.listGen, err: errors.New("daemon down")})
	m = next.(model)
	if cmd == nil {
		t.Error("must retry on the next tick")
	}
	if _, ok := rowFor(m, "valkey"); !ok || len(m.containers) != 4 {
		t.Error("last known list was lost on error")
	}
}

func TestPollingKeepsSelectionAndSkipsRedrawWhenUnchanged(t *testing.T) {
	m := runningModel()
	cur := m.containersTable.Cursor()
	m.setContainers(sampleContainers())
	if m.containersTable.Cursor() != cur {
		t.Error("cursor moved on an identical refresh")
	}
	before := m.shownRows
	m.setContainers(sampleContainers())
	if &before[0] != &m.shownRows[0] {
		t.Error("identical refresh rebuilt the table rows")
	}
}

func TestOneActionAtATimePerContainer(t *testing.T) {
	m := runningModel()
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(keyStop)})
	m = next.(model)
	if cmd == nil {
		t.Fatal("first action should run")
	}
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(keyRestart)})
	if cmd != nil {
		t.Error("a second action on the same container must be ignored while one runs")
	}
}

func TestInitStartsListPolling(t *testing.T) {
	if newTestModel().Init() == nil {
		t.Error("Init must start the list refresh loop")
	}
}

func TestOnlyOnePollingLoopSurvivesAnAction(t *testing.T) {
	m := runningModel()
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(keyStop)})
	m = next.(model)
	oldGen := m.listGen
	next, _ = m.Update(actionDoneMsg{label: "stop", id: "valkey.deploy"})
	m = next.(model)

	// a tick and an answer of the loop that was alive before the action
	if _, cmd := m.Update(listTickMsg{gen: oldGen}); cmd != nil {
		t.Error("old tick must die")
	}
	if _, cmd := m.Update(listMsg{gen: oldGen, containers: sampleContainers()}); cmd != nil {
		t.Error("old answer must die")
	}
	// the new loop continues
	if _, cmd := m.Update(listTickMsg{gen: m.listGen}); cmd == nil {
		t.Error("current tick must fetch")
	}
}

func TestFailedActionAlsoSettles(t *testing.T) {
	m := runningModel()
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(keyStop)})
	m = next.(model)
	next, _ = m.Update(actionDoneMsg{label: "stop", id: "valkey.deploy", err: errors.New("boom")})
	m = next.(model)
	if !strings.Contains(m.infoBox, "Failed to stop") {
		t.Errorf("infoBox = %q", m.infoBox)
	}
	next, _ = m.Update(listMsg{gen: m.listGen, containers: sampleContainers()})
	m = next.(model)
	if got, _ := rowFor(m, "valkey"); got != "running" {
		t.Errorf("after a failed stop the real state (running) must return, got %q", got)
	}
	// a new action is allowed again
	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(keyStop)}); cmd == nil {
		t.Error("new action should be accepted after the previous one settled")
	}
}

// fakeFollow is a controllable stand-in for container.FollowLogs.
type fakeFollow struct {
	mu      sync.Mutex
	opened  []string
	lines   chan string
	cancels int
}

func newFakeFollow() *fakeFollow { return &fakeFollow{lines: make(chan string, 4096)} }

func (f *fakeFollow) follow(ctx context.Context, id string, tail int, send func(string)) error {
	f.mu.Lock()
	f.opened = append(f.opened, id)
	f.mu.Unlock()
	for {
		select {
		case l := <-f.lines:
			send(l)
		case <-ctx.Done():
			f.mu.Lock()
			f.cancels++
			f.mu.Unlock()
			return nil
		}
	}
}

func (f *fakeFollow) openCount() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.opened) }
func (f *fakeFollow) cancelCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cancels
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func logsModel(f *fakeFollow) model {
	m := newTestModel()
	m.follow = f.follow
	m.setContainers(sampleContainers())
	m.containerTab = containerLogsTab
	m.source = paneContainers
	return m
}

// runCmd executes a command (or a batch) and returns the messages it produced,
// without waiting for commands that block longer than d.
func runCmd(c tea.Cmd, d time.Duration) []tea.Msg {
	if c == nil {
		return nil
	}
	out := make(chan tea.Msg, 8)
	go func() { out <- c() }()
	select {
	case msg := <-out:
		if b, ok := msg.(tea.BatchMsg); ok {
			var all []tea.Msg
			for _, sub := range b {
				all = append(all, runCmd(sub, d)...)
			}
			return all
		}
		return []tea.Msg{msg}
	case <-time.After(d):
		return nil
	}
}

func TestLogsStreamOpensOnlyWhileLogsTabIsVisible(t *testing.T) {
	f := newFakeFollow()
	m := logsModel(f)

	// logs tab visible: stream opens for the selected container
	cmd := m.syncLogs()
	if cmd == nil || m.stream == nil || m.stream.id != "billing-api.deploy" {
		t.Fatalf("stream = %+v", m.stream)
	}
	runCmd(cmd, 50*time.Millisecond)
	waitFor(t, "follow to open", func() bool { return f.openCount() == 1 })

	// same container, same run: no new stream
	if c := m.syncLogs(); c != nil {
		t.Error("must not reopen the same stream")
	}

	// leaving the tab closes it
	m.containerTab = containerInfoTab
	m.syncLogs()
	if m.stream != nil {
		t.Error("stream must close when the logs tab is hidden")
	}
	waitFor(t, "cancel", func() bool { return f.cancelCount() == 1 })
}

func TestLogsStreamFollowsSelectionAndRestart(t *testing.T) {
	f := newFakeFollow()
	m := logsModel(f)
	runCmd(m.syncLogs(), 50*time.Millisecond)
	first := m.stream
	m.logLines = []string{"old line"}

	// another container selected: old stream closed, panel cleared
	m.containersTable.SetCursor(2)
	cmd := m.syncLogs()
	if cmd == nil || m.stream == first || m.stream.id != "valkey.deploy" {
		t.Fatalf("stream should move to valkey, got %+v", m.stream)
	}
	if len(m.logLines) != 0 {
		t.Error("panel must be cleared for a different container")
	}
	runCmd(cmd, 50*time.Millisecond)

	// the container restarts (StartedAt changes): fresh stream, panel cleared
	cs := sampleContainers()
	for i := range cs {
		if cs[i].ID == "valkey.deploy" {
			cs[i].StartedAt = "2026-12-05T22:00:00Z"
		}
	}
	m.logLines = []string{"before restart"}
	m.setContainers(cs)
	before := m.stream
	if c := m.syncLogs(); c == nil || m.stream == before || len(m.logLines) != 0 {
		t.Errorf("restart must reopen the stream and clear the panel (stream same=%v lines=%d)", m.stream == before, len(m.logLines))
	}
}

func TestLogChunksAppendBatchAndTrim(t *testing.T) {
	f := newFakeFollow()
	m := logsModel(f)
	cmd := m.syncLogs()
	gen := m.stream.gen

	for i := 0; i < 5; i++ {
		f.lines <- "line"
	}
	msgs := runCmd(cmd, 2*time.Second)
	if len(msgs) != 1 {
		t.Fatalf("msgs = %d", len(msgs))
	}
	chunk, ok := msgs[0].(logChunkMsg)
	if !ok || chunk.gen != gen || len(chunk.lines) != 5 {
		t.Fatalf("5 quick lines must arrive as one chunk, got %+v", msgs[0])
	}

	next, again := m.Update(chunk)
	m = next.(model)
	if len(m.logLines) != 5 || again == nil {
		t.Errorf("lines=%d next wait=%v", len(m.logLines), again != nil)
	}

	// the buffer never grows past LogTailLines
	big := make([]string, container.LogTailLines+50)
	for i := range big {
		big[i] = fmt.Sprintf("n%d", i)
	}
	m.appendLogs(big)
	if len(m.logLines) != container.LogTailLines || m.logLines[len(m.logLines)-1] != fmt.Sprintf("n%d", len(big)-1) {
		t.Errorf("trim failed: %d lines", len(m.logLines))
	}
}

func TestLogsAutoFollowOnlyAtBottom(t *testing.T) {
	m := newTestModel()
	m.resize(120, 30)
	lines := make([]string, 200)
	for i := range lines {
		lines[i] = fmt.Sprintf("l%d", i)
	}
	m.appendLogs(lines)
	if !m.logsViewport.AtBottom() {
		t.Fatal("first load must start at the latest line")
	}
	m.appendLogs([]string{"new"})
	if !m.logsViewport.AtBottom() {
		t.Error("at the bottom: must keep following")
	}

	m.logsViewport.SetYOffset(10)
	m.appendLogs([]string{"newer", "newest"})
	if m.logsViewport.AtBottom() || m.logsViewport.YOffset != 10 {
		t.Errorf("scrolled up: position must not move (offset %d)", m.logsViewport.YOffset)
	}

	m.logsViewport.GotoBottom()
	m.appendLogs([]string{"again"})
	if !m.logsViewport.AtBottom() {
		t.Error("back at the bottom: following must resume")
	}
}

func TestStaleLogChunksAreIgnored(t *testing.T) {
	f := newFakeFollow()
	m := logsModel(f)
	runCmd(m.syncLogs(), 20*time.Millisecond)
	oldGen := m.stream.gen
	m.containerTab = containerInfoTab
	m.syncLogs() // closes: logGen moves on

	next, cmd := m.Update(logChunkMsg{gen: oldGen, lines: []string{"ghost"}})
	if cmd != nil || len(next.(model).logLines) != 0 {
		t.Error("a chunk of a closed stream must be dropped")
	}
}

func TestLogStreamEndShowsNoticeAndKeepsLines(t *testing.T) {
	f := newFakeFollow()
	m := logsModel(f)
	runCmd(m.syncLogs(), 20*time.Millisecond)
	next, _ := m.Update(logChunkMsg{gen: m.stream.gen, lines: []string{"hello"}, done: true, err: errors.New("daemon gone")})
	m = next.(model)
	out := m.View()
	if !strings.Contains(out, "hello") || !strings.Contains(out, "daemon gone") {
		t.Errorf("lines and end notice must stay visible:\n%s", out)
	}
	// no hot loop: nothing is scheduled after the end
	if _, cmd := m.Update(logChunkMsg{gen: m.stream.gen, done: true}); cmd != nil {
		t.Error("an ended stream must not schedule more reads")
	}
}

func TestLogsEmptyStateAndSize(t *testing.T) {
	f := newFakeFollow()
	m := logsModel(f)
	runCmd(m.syncLogs(), 20*time.Millisecond)
	out := m.View()
	if !strings.Contains(out, "Waiting for logs") {
		t.Error("empty logs must say they are waiting")
	}
	m.appendLogs([]string{strings.Repeat("a very long line ", 40), "short"})
	out = m.View()
	if lipgloss.Height(out) != 40 || lipgloss.Width(out) != 120 {
		t.Errorf("size %dx%d", lipgloss.Width(out), lipgloss.Height(out))
	}
}

func TestQuitClosesLogStream(t *testing.T) {
	f := newFakeFollow()
	m := logsModel(f)
	runCmd(m.syncLogs(), 20*time.Millisecond)
	waitFor(t, "open", func() bool { return f.openCount() == 1 })
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
	waitFor(t, "cancel on quit", func() bool { return f.cancelCount() == 1 })
}

func TestEnterOnLogsTabReloadsStream(t *testing.T) {
	f := newFakeFollow()
	m := logsModel(f)
	m.focusPane(paneContainers)
	runCmd(m.syncLogs(), 20*time.Millisecond)
	first := m.stream
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(model)
	if m.stream == first || m.stream == nil || cmd == nil {
		t.Error("enter on the logs tab must reload the stream")
	}
}

func TestLogsNotStartedWithoutFollowFunc(t *testing.T) {
	m := logsModel(newFakeFollow())
	m.follow = nil
	if m.syncLogs() != nil || m.stream != nil {
		t.Error("no follow func: nothing must start")
	}
}

// --- wrapped logs and selection ---

func motion(x, y int) tea.MouseMsg {
	return tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionMotion}
}

func release(x, y int) tea.MouseMsg {
	return tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonNone, Action: tea.MouseActionRelease}
}

// copyModel is a logs model whose clipboard records what it receives.
func copyModel(copied *[]string) model {
	m := newTestModel()
	m.containerTab = containerLogsTab
	m.source = paneContainers
	m.setContainers(sampleContainers())
	m.copy = func(s string) error { *copied = append(*copied, s); return nil }
	return m
}

func send(m model, msgs ...tea.Msg) (model, []tea.Cmd) {
	var cmds []tea.Cmd
	for _, msg := range msgs {
		next, cmd := m.update(msg)
		m = next.(model)
		cmds = append(cmds, cmd)
	}
	return m, cmds
}

// finish runs the commands and feeds their messages back to the model.
func finish(m model, cmds []tea.Cmd) model {
	for _, c := range cmds {
		for _, msg := range runCmd(c, 200*time.Millisecond) {
			if _, ok := msg.(logCopiedMsg); ok {
				next, _ := m.update(msg)
				m = next.(model)
			}
		}
	}
	return m
}

func TestLongLineWrapsAndKeepsEveryCharacter(t *testing.T) {
	m := newTestModel()
	m.containerTab = containerLogsTab
	m.source = paneContainers
	long := strings.Repeat("0123456789", 30) // 300 chars, viewport is 73 wide
	m.appendLogs([]string{long})
	if got := len(m.logRows); got != 5 {
		t.Fatalf("rows = %d, want 5", got)
	}
	var joined string
	for _, r := range m.logRows {
		joined += r.plain
	}
	if joined != long {
		t.Error("wrapping lost or changed characters")
	}
	out := m.View()
	if lipgloss.Height(out) != 40 || lipgloss.Width(out) != 120 {
		t.Errorf("size %dx%d", lipgloss.Width(out), lipgloss.Height(out))
	}
	if !strings.Contains(out, long[len(long)-10:]) {
		t.Error("the end of the long line is not on screen")
	}
}

func TestWrapRowsHandlesWideCharsAndANSI(t *testing.T) {
	rows := wrapRows(strings.Repeat("日", 10), 5)
	if len(rows) != 5 || rows[0].width != 4 {
		t.Errorf("wide chars: %d rows, first width %d", len(rows), rows[0].width)
	}
	rows = wrapRows("\x1b[31m"+strings.Repeat("a", 12)+"\x1b[0m", 5)
	if len(rows) != 3 || rows[0].plain != "aaaaa" {
		t.Errorf("ansi: %d rows, first %q", len(rows), rows[0].plain)
	}
	if rows := wrapRows("", 5); len(rows) != 1 {
		t.Errorf("empty line must be one row, got %d", len(rows))
	}
}

func TestScrollbarCountsWrappedRows(t *testing.T) {
	m := newTestModel()
	m.containerTab = containerLogsTab
	m.source = paneContainers
	m.appendLogs([]string{"a short line"}) // fits: full thumb
	if m.logsViewport.TotalLineCount() != 1 {
		t.Fatalf("total = %d", m.logsViewport.TotalLineCount())
	}
	m.appendLogs([]string{strings.Repeat("x", 73*60)}) // 60 rows
	if got := m.logsViewport.TotalLineCount(); got != 61 {
		t.Errorf("total = %d, want 61 wrapped rows", got)
	}
}

func TestWrappedAppendFollowsBottomAndKeepsScrolledPosition(t *testing.T) {
	m := newTestModel()
	lines := make([]string, 50)
	for i := range lines {
		lines[i] = fmt.Sprintf("l%d %s", i, strings.Repeat("y", 150)) // 3 rows each
	}
	m.appendLogs(lines)
	if !m.logsViewport.AtBottom() {
		t.Fatal("must start at the bottom")
	}
	m.appendLogs([]string{strings.Repeat("z", 400)})
	if !m.logsViewport.AtBottom() {
		t.Error("at the bottom: wrapped append must keep following")
	}
	m.logsViewport.SetYOffset(20)
	top := m.logRows[20].plain
	m.appendLogs([]string{strings.Repeat("w", 400)})
	if m.logsViewport.YOffset != 20 || m.logRows[20].plain != top {
		t.Errorf("scrolled up: offset moved to %d", m.logsViewport.YOffset)
	}
}

func TestTrimKeepsScrolledTextWithWrapping(t *testing.T) {
	m := newTestModel()
	big := make([]string, container.LogTailLines)
	for i := range big {
		big[i] = fmt.Sprintf("n%d %s", i, strings.Repeat("q", 100)) // 2 rows
	}
	m.appendLogs(big)
	m.logsViewport.SetYOffset(600)
	row := m.logRows[600]
	want := fmt.Sprintf("n%d ", row.line)
	m.appendLogs([]string{"a", "b", "c"})
	got := m.logRows[m.logsViewport.YOffset]
	if !strings.HasPrefix(got.plain, want) || got.sub != row.sub {
		t.Errorf("visible top changed: %q (was %q)", got.plain[:6], want)
	}
}

func TestResizeRewrapsAndKeepsTopLine(t *testing.T) {
	m := newTestModel()
	lines := make([]string, 100)
	for i := range lines {
		lines[i] = fmt.Sprintf("L%03d %s", i, strings.Repeat("r", 120))
	}
	m.appendLogs(lines)
	m.logsViewport.SetYOffset(50)
	topLine := m.logRows[50].line
	before := len(m.logRows)
	m.resize(200, 40)
	if len(m.logRows) >= before {
		t.Errorf("wider panel must need fewer rows: %d -> %d", before, len(m.logRows))
	}
	if got := m.logRows[m.logsViewport.YOffset].line; got != topLine {
		t.Errorf("top line %d, want %d", got, topLine)
	}
	if m.logsViewport.TotalLineCount() != len(m.logRows) {
		t.Error("viewport and rows out of sync")
	}
	out := m.View()
	if lipgloss.Height(out) != 40 || lipgloss.Width(out) != 200 {
		t.Errorf("size %dx%d", lipgloss.Width(out), lipgloss.Height(out))
	}
}

func TestLogsOriginMatchesScreen(t *testing.T) {
	var copied []string
	m := copyModel(&copied)
	m.appendLogs([]string{"MARKER-first-line"})
	x, y := m.logOrigin()
	lines := strings.Split(m.View(), "\n")
	got := []rune(ansi.Strip(lines[y]))
	if rest := string(got[x:]); !strings.HasPrefix(rest, "MARKER-first-line") {
		t.Errorf("row %d does not start with the log text at column %d: %q", y, x, string(got))
	}
}

func TestDragCopiesExactText(t *testing.T) {
	var copied []string
	m := copyModel(&copied)
	m.appendLogs([]string{"hello world", "second line   ", "third"})
	x0, y0 := m.logOrigin()
	// the 3 lines sit at the bottom of the viewport only if they fill it; they do not
	m, cmds := send(m, click(x0+6, y0), motion(x0+8, y0+1), release(x0+3, y0+2))
	m = finish(m, cmds)
	want := "world\nsecond line\nthir"
	if len(copied) != 1 || copied[0] != want {
		t.Fatalf("copied %q, want %q", copied, want)
	}
	if !strings.Contains(m.View(), "Copied 3 lines") {
		t.Error("notice missing")
	}
}

func TestDragBackwardsCopiesSameText(t *testing.T) {
	var copied []string
	m := copyModel(&copied)
	m.appendLogs([]string{"abcdefghij"})
	x0, y0 := m.logOrigin()
	m, cmds := send(m, click(x0+7, y0), motion(x0+2, y0), release(x0+2, y0))
	finish(m, cmds)
	if len(copied) != 1 || copied[0] != "cdefgh" {
		t.Errorf("copied %q", copied)
	}
}

func TestWrappedContinuationJoinsWithoutNewline(t *testing.T) {
	var copied []string
	m := copyModel(&copied)
	long := strings.Repeat("abcdefghij", 10) // 100 chars: rows of 73 + 27
	m.appendLogs([]string{long, "next"})
	x0, y0 := m.logOrigin()
	m, cmds := send(m, click(x0+70, y0), motion(x0+4, y0+1), release(x0+4, y0+1))
	finish(m, cmds)
	want := long[70:78]
	if len(copied) != 1 || copied[0] != want {
		t.Errorf("copied %q, want %q", copied, want)
	}
	// across a real line break the newline is kept
	copied = nil
	m, cmds = send(m, click(x0+20, y0+1), motion(x0+1, y0+2), release(x0+1, y0+2))
	finish(m, cmds)
	if len(copied) != 1 || copied[0] != long[73+20:]+"\nne" {
		t.Errorf("copied %q", copied)
	}
}

func TestClickWithoutDragCopiesNothingAndClears(t *testing.T) {
	var copied []string
	m := copyModel(&copied)
	m.appendLogs([]string{"hello world"})
	x0, y0 := m.logOrigin()
	m, cmds := send(m, click(x0, y0), motion(x0+4, y0), release(x0+4, y0))
	m = finish(m, cmds)
	if !m.logSel {
		t.Fatal("drag must leave a selection")
	}
	copied = nil
	m, cmds = send(m, click(x0+2, y0), release(x0+2, y0))
	m = finish(m, cmds)
	if m.logSel || len(copied) != 0 {
		t.Errorf("click: sel=%v copied=%q", m.logSel, copied)
	}
	if m.focus != paneInfo {
		t.Error("click must still focus the details pane")
	}
}

func TestSelectionIsHighlightedInView(t *testing.T) {
	var copied []string
	m := copyModel(&copied)
	m.appendLogs([]string{"hello world"})
	m.focusPane(paneInfo)
	plain := m.View()
	x0, y0 := m.logOrigin()
	m, _ = send(m, click(x0, y0), motion(x0+4, y0))
	got := m.logsView()
	if !strings.Contains(got, sgrReverse+"hello"+sgrNoReverse) {
		t.Errorf("highlight missing: %q", got)
	}
	if m.View() == plain {
		t.Error("view must differ with a selection")
	}
	if out := m.View(); lipgloss.Height(out) != 40 || lipgloss.Width(out) != 120 {
		t.Errorf("size %dx%d", lipgloss.Width(out), lipgloss.Height(out))
	}
	if a, b := ansi.Strip(m.View()), ansi.Strip(plain); a != b {
		t.Errorf("highlight must not change the text:\n%q\n%q", a, b)
	}
}

func TestSelectionStaysOnTextWhileLinesArriveAndScroll(t *testing.T) {
	var copied []string
	m := copyModel(&copied)
	lines := make([]string, 100)
	for i := range lines {
		lines[i] = fmt.Sprintf("line-%03d", i)
	}
	m.appendLogs(lines)
	x0, y0 := m.logOrigin()
	m, _ = send(m, click(x0, y0+36), motion(x0+7, y0+36)) // last visible row: line-099
	m.appendLogs([]string{"newer", "newest"})             // viewport follows: text moves up
	m, _ = send(m, tea.MouseMsg{X: x0, Y: y0, Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	m, cmds := send(m, release(x0+7, y0+36))
	_ = cmds
	r1, c1, r2, c2, ok := m.selRange()
	if !ok || selectionText(m.logRows, r1, c1, r2, c2) == "" {
		t.Fatal("selection lost")
	}
	if got := m.logRows[r1].plain; got != "line-099" {
		t.Errorf("selection moved to %q", got)
	}
}

func TestSelectionClearedOnResizeAndStreamReopen(t *testing.T) {
	var copied []string
	m := copyModel(&copied)
	m.appendLogs([]string{"hello world"})
	x0, y0 := m.logOrigin()
	m, _ = send(m, click(x0, y0), motion(x0+4, y0))
	if !m.logSel {
		t.Fatal("no selection")
	}
	m.resize(100, 30)
	if m.logSel {
		t.Error("resize must clear the selection")
	}

	f := newFakeFollow()
	m = logsModel(f)
	runCmd(m.syncLogs(), 20*time.Millisecond)
	m.copy = func(string) error { return nil }
	m.appendLogs([]string{"hello world"})
	x0, y0 = m.logOrigin()
	m, _ = send(m, click(x0, y0), motion(x0+4, y0))
	m.containersTable.SetCursor(2) // another container: stream reopens
	m.syncLogs()
	if m.logSel || m.logDrag {
		t.Error("stream reopen must clear the selection")
	}
}

func TestSelectionClearedWhenTrimmedAway(t *testing.T) {
	var copied []string
	m := copyModel(&copied)
	big := make([]string, container.LogTailLines)
	for i := range big {
		big[i] = fmt.Sprintf("n%d", i)
	}
	m.appendLogs(big)
	m.logsViewport.GotoTop()
	x0, y0 := m.logOrigin()
	m, _ = send(m, click(x0, y0), motion(x0+1, y0))
	m.appendLogs([]string{"a", "b"})
	if m.logSel {
		t.Error("selection of trimmed lines must be cleared")
	}
}

func TestDragOutsideAreaScrollsViewport(t *testing.T) {
	var copied []string
	m := copyModel(&copied)
	lines := make([]string, 200)
	for i := range lines {
		lines[i] = fmt.Sprintf("line-%03d", i)
	}
	m.appendLogs(lines)
	m.logsViewport.SetYOffset(50)
	x0, y0 := m.logOrigin()
	m, _ = send(m, click(x0, y0+5), motion(x0+3, y0-1), motion(x0+3, y0-1))
	if m.logsViewport.YOffset != 48 {
		t.Errorf("offset = %d, want 48 (scrolled up while dragging above)", m.logsViewport.YOffset)
	}
	m, cmds := send(m, release(x0+3, y0-1))
	m = finish(m, cmds)
	if len(copied) != 1 || !strings.HasPrefix(copied[0], "line-048") {
		t.Errorf("copied %q", copied)
	}
}

func TestCopyErrorShowsNoticeAndEscClears(t *testing.T) {
	m := newTestModel()
	m.containerTab = containerLogsTab
	m.source = paneContainers
	m.setContainers(sampleContainers())
	m.copy = func(string) error { return errors.New("boom") }
	m.appendLogs([]string{"hello world"})
	x0, y0 := m.logOrigin()
	m, cmds := send(m, click(x0, y0), motion(x0+4, y0), release(x0+4, y0))
	m = finish(m, cmds)
	if !strings.Contains(m.View(), "Copy failed: boom") {
		t.Error("copy error must show as a notice")
	}
	m, _ = send(m, motion(x0, y0))
	m.logSel, m.logAnchor, m.logHead = true, logPos{0, 0, 0}, logPos{0, 0, 3}
	m, _ = send(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.logSel {
		t.Error("esc must clear the selection")
	}
}

func TestSelectionIgnoredOutsideLogsAndInOtherPanes(t *testing.T) {
	var copied []string
	m := copyModel(&copied)
	m.appendLogs([]string{"hello world"})
	m, cmds := send(m, click(5, 1), motion(8, 5), release(8, 5)) // title row: a click on a row now opens it
	m = finish(m, cmds)
	if m.logSel || len(copied) != 0 || m.focus != paneContainers {
		t.Errorf("left panes: sel=%v copied=%q focus=%d", m.logSel, copied, m.focus)
	}
	// info tab: no logs text, no selection
	m.containerTab = containerInfoTab
	x0, y0 := m.logOrigin()
	m, _ = send(m, click(x0, y0), motion(x0+4, y0))
	if m.logSel {
		t.Error("info tab must not select")
	}
}

func TestWheelStillScrollsLogs(t *testing.T) {
	var copied []string
	m := copyModel(&copied)
	lines := make([]string, 100)
	for i := range lines {
		lines[i] = fmt.Sprintf("l%d", i)
	}
	m.appendLogs(lines)
	before := m.logsViewport.YOffset
	x0, y0 := m.logOrigin()
	m, _ = send(m, tea.MouseMsg{X: x0, Y: y0, Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	if m.logsViewport.YOffset >= before {
		t.Error("wheel up must scroll the logs up")
	}
}

func TestSelectionTextPure(t *testing.T) {
	rows := []logRow{
		{plain: "abcdef", width: 6, line: 0},
		{plain: "gh", width: 2, line: 0, sub: 1},
		{plain: "ij  ", width: 4, line: 1},
	}
	if got := selectionText(rows, 0, 2, 2, 3); got != "cdefgh\nij" {
		t.Errorf("got %q", got)
	}
	if got := selectionText(rows, 0, 1, 0, 2); got != "bc" {
		t.Errorf("got %q", got)
	}
}

// --- collapsible groups ---

func spaceKey() tea.Msg { return tea.KeyMsg{Type: tea.KeySpace} }

func rowTitles(m model) []string {
	var out []string
	for _, r := range m.containersTable.Rows() {
		out = append(out, strings.TrimSpace(r[0]))
	}
	return out
}

func selectedName(m model) string {
	if c, ok := m.selectedContainer(); ok {
		return c.Name
	}
	return "<header>"
}

func cursorRow(m model) []string { return m.containersTable.Rows()[m.containersTable.Cursor()] }

// selectNamed puts the cursor on the container with that name.
func selectNamed(m model, name string) model {
	for i, r := range m.rows {
		if !r.header && m.containers[r.idx].Name == name {
			m.containersTable.SetCursor(i)
		}
	}
	return m
}

func collapseDeploy(t *testing.T) model {
	t.Helper()
	m := newTestModel()
	m.setContainers(sampleContainers())
	m = selectNamed(m, "valkey")
	next, _ := m.Update(spaceKey())
	return next.(model)
}

func TestSpaceCollapsesGroupOfSelectedContainer(t *testing.T) {
	m := collapseDeploy(t)
	want := "▸ deploy|▾ web|● postgres|▾ standalone|● buildkit"
	if got := strings.Join(rowTitles(m), "|"); got != want {
		t.Fatalf("rows = %s\nwant %s", got, want)
	}
	if got := cursorRow(m); !strings.HasPrefix(got[0], "▸ deploy") || got[1] != "1/2 up" {
		t.Errorf("cursor row = %v, want collapsed deploy header with 1/2 up", got)
	}
	if _, ok := m.selectedContainer(); ok {
		t.Error("a collapsed header must not select a container")
	}
	if len(m.rows) != 5 {
		t.Errorf("rows len = %d, want 5", len(m.rows))
	}
}

func TestSpaceExpandsAndRestoresSelection(t *testing.T) {
	m := collapseDeploy(t)
	next, _ := m.Update(spaceKey())
	m = next.(model)
	want := "▾ deploy|○ billing-api|● valkey|▾ web|● postgres|▾ standalone|● buildkit"
	if got := strings.Join(rowTitles(m), "|"); got != want {
		t.Fatalf("rows = %s\nwant %s", got, want)
	}
	if got := selectedName(m); got != "valkey" {
		t.Errorf("selected %q after expanding, want valkey (the one selected before)", got)
	}
}

func TestExpandFallsBackToFirstContainerWhenRememberedIsGone(t *testing.T) {
	m := collapseDeploy(t)
	m.setContainers([]container.Container{
		{ID: "billing-api.deploy", Name: "billing-api", Service: "billing-api", Project: "deploy", State: "stopped"},
		{ID: "buildkit", Name: "buildkit", State: "running"},
	})
	next, _ := m.Update(spaceKey())
	m = next.(model)
	if got := selectedName(m); got != "billing-api" {
		t.Errorf("selected %q, want first container of the group", got)
	}
}

func TestSpaceNeverPages(t *testing.T) {
	m := newTestModel()
	m.setContainers([]container.Container{
		{ID: "a", Name: "a", Project: "p", Service: "a", State: "running"},
		{ID: "b", Name: "b", Project: "p", Service: "b", State: "running"},
		{ID: "c", Name: "c", Project: "p", Service: "c", State: "running"},
		{ID: "d", Name: "d", Project: "p", Service: "d", State: "running"},
		{ID: "e", Name: "e", Project: "q", Service: "e", State: "running"},
		{ID: "f", Name: "f", Project: "q", Service: "f", State: "running"},
	})
	m = selectNamed(m, "b")
	next, _ := m.Update(spaceKey())
	m = next.(model)
	if m.containersTable.Cursor() != 0 || !strings.HasPrefix(cursorRow(m)[0], "▸ p") {
		t.Errorf("cursor = %d row %v, want header of p at 0", m.containersTable.Cursor(), cursorRow(m))
	}
}

func TestArrowsLandOnCollapsedHeader(t *testing.T) {
	m := collapseDeploy(t) // rows: ▸ deploy, ▾ web, postgres, ▾ standalone, buildkit
	down := tea.KeyMsg{Type: tea.KeyDown}
	up := tea.KeyMsg{Type: tea.KeyUp}
	next, _ := m.Update(down) // from collapsed header: expanded web header is skipped
	m = next.(model)
	if got := selectedName(m); got != "postgres" {
		t.Fatalf("down from collapsed header: %q, want postgres", got)
	}
	next, _ = m.Update(up) // expanded web header skipped, lands on collapsed deploy header
	m = next.(model)
	if got := selectedName(m); got != "<header>" || m.containersTable.Cursor() != 0 {
		t.Errorf("up: selected %q cursor %d, want collapsed deploy header", got, m.containersTable.Cursor())
	}

	// down from the last container of a group above a collapsed one
	m2 := newTestModel()
	m2.setContainers(sampleContainers())
	m2 = selectNamed(m2, "postgres")
	n2, _ := m2.Update(spaceKey()) // collapse web: cursor on ▸ web
	m2 = n2.(model)
	m2 = selectNamed(m2, "valkey")
	n2, _ = m2.Update(down)
	m2 = n2.(model)
	if row := cursorRow(m2); !strings.HasPrefix(row[0], "▸ web") {
		t.Errorf("down from valkey landed on %v, want collapsed web header", row)
	}
	m2 = selectNamed(m2, "buildkit")
	n2, _ = m2.Update(up)
	m2 = n2.(model)
	if row := cursorRow(m2); !strings.HasPrefix(row[0], "▸ web") {
		t.Errorf("up from buildkit landed on %v, want collapsed web header", row)
	}
}

func TestCollapsedStateSurvivesPolling(t *testing.T) {
	m := collapseDeploy(t)
	before := strings.Join(rowTitles(m), "|")

	// identical list
	m.setContainers(sampleContainers())
	if got := strings.Join(rowTitles(m), "|"); got != before || m.containersTable.Cursor() != 0 {
		t.Errorf("identical list changed rows/cursor: %s cursor %d", got, m.containersTable.Cursor())
	}

	// a new container in the collapsed group stays hidden, the count grows
	more := append(sampleContainers(), container.Container{ID: "a.deploy", Name: "a", Project: "deploy", Service: "a", State: "running"})
	next, _ := m.Update(listMsg{containers: more, gen: m.listGen})
	m = next.(model)
	if got := strings.Join(rowTitles(m), "|"); !strings.HasPrefix(got, "▸ deploy|▾ web") {
		t.Errorf("rows after new container = %s", got)
	}
	if got := cursorRow(m); got[1] != "2/3 up" || !strings.HasPrefix(got[0], "▸ deploy") {
		t.Errorf("header = %v, want collapsed deploy 2/3 up", got)
	}
	if m.containersTable.Cursor() != 0 {
		t.Errorf("cursor moved to %d", m.containersTable.Cursor())
	}

	// a state change through polling
	changed := append([]container.Container(nil), more...)
	for i := range changed {
		if changed[i].ID == "billing-api.deploy" {
			changed[i].State = "running"
		}
	}
	next, _ = m.Update(listMsg{containers: changed, gen: m.listGen})
	m = next.(model)
	if got := cursorRow(m); got[1] != "3/3 up" || !strings.HasPrefix(got[0], "▸ deploy") || m.containersTable.Cursor() != 0 {
		t.Errorf("after state change: row %v cursor %d", got, m.containersTable.Cursor())
	}

	// a container of the group is removed
	next, _ = m.Update(listMsg{containers: sampleContainers(), gen: m.listGen})
	m = next.(model)
	if got := cursorRow(m); got[1] != "1/2 up" || m.containersTable.Cursor() != 0 {
		t.Errorf("after removal: row %v", got)
	}
}

func TestCollapsedStateSurvivesPendingAndResize(t *testing.T) {
	m := newTestModel()
	m.setContainers(sampleContainers())
	m = selectNamed(m, "postgres")
	next, _ := m.Update(spaceKey()) // collapse web
	m = next.(model)
	m.pending = map[string]string{"platform_postgres": stateStopping}
	m.setContainers(m.containers)
	if got := cursorRow(m); !strings.HasPrefix(got[0], "▸ web") || got[1] != "0/1 up" {
		t.Errorf("with pending state: %v", got)
	}
	next, _ = m.Update(tea.WindowSizeMsg{Width: 90, Height: 30})
	m = next.(model)
	if got := cursorRow(m); !strings.HasPrefix(got[0], "▸ web") {
		t.Errorf("after resize: %v", got)
	}
}

func TestStandaloneGroupAndProjectNamedStandaloneAreIndependent(t *testing.T) {
	m := newTestModel()
	m.setContainers([]container.Container{
		{ID: "x.s", Name: "x", Service: "x", Project: "standalone", State: "running"},
		{ID: "plain", Name: "plain", State: "running"},
	})
	if got := strings.Join(rowTitles(m), "|"); got != "▾ standalone|● x|▾ standalone|● plain" {
		t.Fatalf("setup rows = %s", got)
	}
	m = selectNamed(m, "plain")
	next, _ := m.Update(spaceKey())
	m = next.(model)
	if got := strings.Join(rowTitles(m), "|"); got != "▾ standalone|● x|▸ standalone" {
		t.Errorf("collapsing the standalone group: %s", got)
	}
	m = selectNamed(m, "x")
	next, _ = m.Update(spaceKey())
	m = next.(model)
	if got := strings.Join(rowTitles(m), "|"); got != "▸ standalone|▸ standalone" {
		t.Errorf("both collapsed: %s", got)
	}
	// expand only the project: the real standalone group stays collapsed
	m.containersTable.SetCursor(0)
	next, _ = m.Update(spaceKey())
	m = next.(model)
	if got := strings.Join(rowTitles(m), "|"); got != "▾ standalone|● x|▸ standalone" {
		t.Errorf("expanding the project only: %s", got)
	}
}

func TestSpaceOutsideContainersPaneDoesNotToggle(t *testing.T) {
	for _, p := range []pane{paneImages, paneInfo} {
		m := newTestModel()
		m.setContainers(sampleContainers())
		m = selectNamed(m, "valkey")
		m.focusPane(p)
		before := strings.Join(rowTitles(m), "|")
		cursor := m.containersTable.Cursor()
		next, _ := m.Update(spaceKey())
		m = next.(model)
		if got := strings.Join(rowTitles(m), "|"); got != before || m.containersTable.Cursor() != cursor {
			t.Errorf("pane %d: space changed the containers list (%s, cursor %d)", p, got, m.containersTable.Cursor())
		}
	}
}

func TestSpaceInImagesPaneStillReachesImageTable(t *testing.T) {
	m := newTestModel()
	m.images = nil
	rows := []table.Row{{"a", "1"}, {"b", "1"}, {"c", "1"}, {"d", "1"}}
	m.imageTable.SetRows(rows)
	m.focusPane(paneImages)
	next, _ := m.Update(spaceKey())
	m = next.(model)
	if m.imageTable.Cursor() == 0 {
		t.Error("space in the images pane must keep its table behavior (page down)")
	}
}

func TestActionsOnCollapsedHeaderDoNothing(t *testing.T) {
	m := collapseDeploy(t)
	for _, k := range []string{keyStart, keyStop, keyRestart} {
		next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)})
		nm := next.(model)
		if cmd != nil || nm.infoBox != "No container selected" || len(nm.pending) != 0 {
			t.Errorf("%s on collapsed header: cmd=%v info=%q pending=%v", k, cmd != nil, nm.infoBox, nm.pending)
		}
	}
}

func TestCollapseClosesLogsAndExpandReopens(t *testing.T) {
	f := newFakeFollow()
	m := logsModel(f)
	m = selectNamed(m, "valkey")
	next, cmd := m.Update(nil) // sync: opens the stream
	m = next.(model)
	_ = runCmd(cmd, 50*time.Millisecond)
	waitFor(t, "stream open", func() bool { return f.openCount() == 1 })

	next, _ = m.Update(spaceKey())
	m = next.(model)
	if m.stream != nil {
		t.Error("stream must close while a header is selected")
	}
	waitFor(t, "stream closed", func() bool { return f.cancelCount() == 1 })

	next, cmd = m.Update(spaceKey())
	m = next.(model)
	_ = runCmd(cmd, 50*time.Millisecond)
	if m.stream == nil || m.stream.id != "valkey.deploy" {
		t.Errorf("stream after expanding = %+v, want valkey", m.stream)
	}
	m.stopLogs()
}

func TestCollapseExpandRestartsStatsSampling(t *testing.T) {
	m := statsModel()
	m.setContainers([]container.Container{
		{ID: "web", Name: "web", Project: "p", Service: "web", State: "running"},
	})
	m = selectNamed(m, "web")
	gen := m.statsGen
	next, cmd := m.Update(spaceKey()) // collapse: header selected, no sample possible
	m = next.(model)
	if cmd != nil {
		t.Error("no container selected: nothing to sample")
	}
	if m.statsGen <= gen {
		t.Error("collapse must invalidate the old sampling loop")
	}
	gen = m.statsGen
	next, cmd = m.Update(spaceKey()) // expand: web selected again
	m = next.(model)
	if m.statsGen <= gen || cmd == nil {
		t.Errorf("expand must restart sampling: gen %d->%d cmd=%v", gen, m.statsGen, cmd != nil)
	}
}

func TestCollapsedViewKeepsTerminalSizeAndShowsMessage(t *testing.T) {
	m := collapseDeploy(t)
	m.containerTab = containerStatsTab
	m.source = paneContainers
	out := m.View()
	if lipgloss.Width(out) != m.width || lipgloss.Height(out) != m.height {
		t.Errorf("view = %dx%d, want %dx%d", lipgloss.Width(out), lipgloss.Height(out), m.width, m.height)
	}
	if !strings.Contains(out, "▸ deploy") || !strings.Contains(out, "1/2 up") {
		t.Error("collapsed header not rendered")
	}
	if !strings.Contains(out, "No container selected") {
		t.Error("stats tab must say no container is selected on a header")
	}
}

func TestGroupCursorTargets(t *testing.T) {
	rows := []listRow{
		{header: true, group: "g1"}, {idx: 0, group: "g1"}, {idx: 1, group: "g1"},
		{header: true, group: "g2"}, {idx: 2, group: "g2"},
	}
	containers := []container.Container{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	if got := groupCursor(rows, containers, "g1", "", true); got != 0 {
		t.Errorf("header of g1 = %d", got)
	}
	if got := groupCursor(rows, containers, "g1", "b", false); got != 2 {
		t.Errorf("remembered b = %d, want 2", got)
	}
	if got := groupCursor(rows, containers, "g1", "zzz", false); got != 1 {
		t.Errorf("missing id falls back to first = %d, want 1", got)
	}
	if got := groupCursor(rows, containers, "g2", "a", false); got != 4 {
		t.Errorf("id of another group must not match: %d, want 4", got)
	}
	if got := groupCursor(rows, containers, "nope", "", false); got != -1 {
		t.Errorf("unknown group = %d, want -1", got)
	}
}

// --- click opens rows, dangling images ---

func key(s string) tea.Msg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

// leftLine returns the text of screen row y inside the left column.
func leftLine(m model, y int) string {
	lines := strings.Split(ansi.Strip(m.View()), "\n")
	if y < 0 || y >= len(lines) {
		return ""
	}
	leftW, _, _, _ := m.layout()
	return ansi.Truncate(lines[y], leftW, "")
}

// yOf finds the screen row of the left column that shows text.
func yOf(t *testing.T, m model, text string) int {
	t.Helper()
	for y := 0; y < m.height; y++ {
		if strings.Contains(leftLine(m, y), text) {
			return y
		}
	}
	t.Fatalf("%q not on screen:\n%s", text, ansi.Strip(m.View()))
	return -1
}

func uiContainers(n int) []container.Container {
	var cs []container.Container
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("svc%02d", i)
		cs = append(cs, container.Container{ID: name, Name: name, State: "running", Image: "img-" + name})
	}
	return cs
}

func fakeContainerDetails(id string) (container.ContainerDetails, error) {
	return container.ContainerDetails{ID: id, Image: "img-" + id}, nil
}

func dg(n int) string { return strings.Repeat(fmt.Sprintf("%x", n), 64) }

func sampleImages() []image.Image {
	return []image.Image{
		{Name: "alpine", Tag: "latest", Reference: "docker.io/library/alpine:latest", Digest: "694479177966"},
		{Name: "alpine", Tag: "<none>", Reference: "docker.io/library/alpine@sha256:" + dg(1), Digest: "111111111111", Dangling: true},
		{Name: "app", Tag: "1", Reference: "docker.io/library/app:1", Digest: "222222222222"},
		{Name: "redis", Tag: "<none>", Reference: "docker.io/library/redis@sha256:" + dg(2), Digest: "333333333333", Dangling: true},
	}
}

// fakeImages replaces the image CLI: nothing here ever runs the real one.
type fakeImages struct {
	mu        sync.Mutex
	all       []image.Image
	deleted   []string
	fail      map[string]string
	inspected []string
	listCalls int
}

func (f *fakeImages) del(ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, ref)
	if msg, ok := f.fail[ref]; ok {
		return errors.New(msg)
	}
	var rest []image.Image
	for _, im := range f.all {
		if im.Reference != ref {
			rest = append(rest, im)
		}
	}
	f.all = rest
	return nil
}

func (f *fakeImages) list() ([]image.Image, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listCalls++
	return append([]image.Image(nil), f.all...), nil
}

func (f *fakeImages) details(ref string) (image.ImageDetails, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inspected = append(f.inspected, ref)
	return image.ImageDetails{Name: ref, Id: "sha256:x", Size: 1048576, Created: "2025-05-29T16:02:07Z"}, nil
}

func (f *fakeImages) deletedRefs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deleted...)
}

func imagesModel(f *fakeImages) model {
	m := newTestModel()
	m.getContainer = fakeContainerDetails
	m.getImage = f.details
	m.listImages = f.list
	m.deleteImage = f.del
	m.setImages(append([]image.Image(nil), f.all...))
	m.focusPane(paneImages)
	return m
}

func selectImage(m model, ref string) model {
	for i, im := range m.images {
		if im.Reference == ref {
			m.imageTable.SetCursor(i)
		}
	}
	return m
}

func selectedRef(m model) string {
	if im, ok := m.selectedImage(); ok {
		return im.Reference
	}
	return ""
}

// feed runs a command and hands the delete results back to the model.
func feed(m model, cmd tea.Cmd) model {
	for _, msg := range runCmd(cmd, time.Second) {
		if dm, ok := msg.(imagesDeletedMsg); ok {
			next, _ := m.Update(dm)
			m = next.(model)
		}
	}
	return m
}

func uiModel(n int) model {
	m := newTestModel()
	m.getContainer = fakeContainerDetails
	m.setContainers(uiContainers(n))
	return m
}

func TestClickOnContainerOpensItLikeEnter(t *testing.T) {
	m := runningModel()
	m.getContainer = fakeContainerDetails
	m.focusPane(paneImages) // focus elsewhere first
	y := yOf(t, m, "billing-api")
	next, clickCmd := m.Update(click(5, y))
	got := settle(next.(model), clickCmd) // the details load through a command now

	if name := selectedName(got); name != "billing-api" {
		t.Fatalf("selected %q, want billing-api", name)
	}
	if got.focus != paneInfo || got.source != paneContainers || got.containersTable.Focused() {
		t.Errorf("focus=%d source=%d tableFocused=%v", got.focus, got.source, got.containersTable.Focused())
	}
	if !strings.Contains(got.infoBox, "ID: billing-api.deploy") {
		t.Errorf("infoBox = %q", got.infoBox)
	}

	// the same selection opened with enter ends in the same state
	e := runningModel()
	e.getContainer = fakeContainerDetails
	e = selectNamed(e, "billing-api")
	nextE, enterCmd := e.Update(tea.KeyMsg{Type: tea.KeyEnter})
	want := settle(nextE.(model), enterCmd)
	if got.focus != want.focus || got.source != want.source || got.infoBox != want.infoBox {
		t.Errorf("click != enter: focus %d/%d source %d/%d info %q / %q", got.focus, want.focus, got.source, want.source, got.infoBox, want.infoBox)
	}
}

func TestClickOnHeaderOrEmptyAreaOnlyFocuses(t *testing.T) {
	m := runningModel()
	m.getContainer = fakeContainerDetails
	m.syncDetails() // the details of the selection are already loading: only the click is under test
	m.infoBox = "untouched"
	cursor := m.containersTable.Cursor()
	leftW, _, topH, _ := m.layout()
	_ = leftW
	ys := map[string]int{
		"project header":   yOf(t, m, "deploy  "),
		"table title":      1,
		"title border":     2,
		"empty area":       topH - 3,
		"pane bottom edge": topH - 1,
	}
	for name, y := range ys {
		if name == "project header" {
			y = yOf(t, m, "▾ deploy")
		}
		n := m
		n.focusPane(paneImages)
		next, cmd := n.Update(click(5, y))
		got := next.(model)
		if got.focus != paneContainers {
			t.Errorf("%s: focus = %d, want containers", name, got.focus)
		}
		if got.containersTable.Cursor() != cursor || got.source != paneContainers || got.infoBox != "untouched" || cmd != nil {
			t.Errorf("%s: cursor %d->%d source=%d info=%q cmd=%v", name, cursor, got.containersTable.Cursor(), got.source, got.infoBox, cmd != nil)
		}
	}
}

func TestClickMapsRowsWhenListIsScrolled(t *testing.T) {
	m := uiModel(40)
	for i := 0; i < 30; i++ {
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
		m = next.(model)
	}
	if strings.Contains(ansi.Strip(m.View()), "svc00") {
		t.Fatal("test needs a scrolled list")
	}
	check := func(label string, m model) {
		t.Helper()
		_, _, topH, _ := m.layout()
		clicked := 0
		for y := 3; y < topH-1; y++ {
			line := leftLine(m, y)
			i := strings.Index(line, "svc")
			if i < 0 {
				continue
			}
			name := line[i : i+5]
			next, _ := m.Update(click(5, y))
			if got := selectedName(next.(model)); got != name {
				t.Errorf("%s: click at y=%d on %q selected %q", label, y, name, got)
			}
			clicked++
		}
		if clicked < 10 {
			t.Errorf("%s: only %d rows clicked", label, clicked)
		}
	}
	check("scrolled", m)

	// after the list is refreshed (a state changed, so rows are rebuilt)
	fresh := uiContainers(40)
	fresh[35].State = "stopped"
	next, _ := m.Update(listMsg{gen: m.listGen, containers: fresh})
	check("after refresh", next.(model))

	// resized
	next, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	check("after resize", next.(model))
}

func TestClickOnContainerStartsStatsOrOpensLogs(t *testing.T) {
	m := uiModel(5)
	m.containerTab = containerStatsTab
	gen := m.statsGen
	next, cmd := m.Update(click(5, yOf(t, m, "svc03")))
	got := next.(model)
	if cmd == nil || got.statsGen != gen+1 || selectedName(got) != "svc03" || got.focus != paneInfo {
		t.Errorf("stats: cmd=%v gen %d->%d selected=%s focus=%d", cmd != nil, gen, got.statsGen, selectedName(got), got.focus)
	}

	f := newFakeFollow()
	l := uiModel(5)
	l.follow = f.follow
	l.containerTab = containerLogsTab
	next, cmd = l.Update(click(5, yOf(t, l, "svc03")))
	got = next.(model)
	if got.stream == nil || got.stream.id != "svc03" {
		t.Fatalf("logs stream = %+v", got.stream)
	}
	runCmd(cmd, 50*time.Millisecond)
	waitFor(t, "follow to open", func() bool { return f.openCount() >= 1 })
	got.stopLogs()
}

func TestClickOnImageSelectsAndLoadsItKeepingFocus(t *testing.T) {
	f := &fakeImages{all: sampleImages()}
	m := imagesModel(f)
	m.focusPane(paneContainers)
	y := yOf(t, m, "redis")
	next, _ := m.Update(click(5, y))
	got := next.(model)
	want := "docker.io/library/redis@sha256:" + dg(2)
	if selectedRef(got) != want || got.focus != paneImages || got.source != paneImages {
		t.Errorf("selected=%q focus=%d source=%d", selectedRef(got), got.focus, got.source)
	}
	if !strings.Contains(got.infoBox, want) || len(f.inspected) != 1 || f.inspected[0] != want {
		t.Errorf("infoBox=%q inspected=%v", got.infoBox, f.inspected)
	}
}

func TestClickMapsImageRowsWhenScrolled(t *testing.T) {
	f := &fakeImages{}
	for i := 0; i < 40; i++ {
		f.all = append(f.all, image.Image{Name: fmt.Sprintf("img%02d", i), Tag: "1", Reference: fmt.Sprintf("img%02d:1", i)})
	}
	m := imagesModel(f)
	for i := 0; i < 35; i++ {
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
		m = next.(model)
	}
	if strings.Contains(ansi.Strip(m.View()), "img00") {
		t.Fatal("test needs a scrolled list")
	}
	_, _, topH, bottomH := m.layout()
	clicked := 0
	for y := topH + 3; y < topH+bottomH-1; y++ {
		line := leftLine(m, y)
		i := strings.Index(line, "img")
		if i < 0 {
			continue
		}
		name := line[i : i+5]
		next, _ := m.Update(click(5, y))
		if got := selectedRef(next.(model)); got != name+":1" {
			t.Errorf("click at y=%d on %q selected %q", y, name, got)
		}
		clicked++
	}
	if clicked < 10 {
		t.Errorf("only %d rows clicked", clicked)
	}
}

func TestClickOnImageHeaderOrEmptyAreaOnlyFocuses(t *testing.T) {
	f := &fakeImages{all: sampleImages()}
	m := imagesModel(f)
	m.focusPane(paneContainers)
	m = selectImage(m, sampleImages()[2].Reference)
	_, _, topH, bottomH := m.layout()
	for _, y := range []int{topH + 1, topH + 2, topH + bottomH - 3} {
		n := m
		next, cmd := n.Update(click(5, y))
		got := next.(model)
		if got.focus != paneImages || selectedRef(got) != sampleImages()[2].Reference || cmd != nil || len(f.inspected) != 0 {
			t.Errorf("y=%d: focus=%d selected=%q cmd=%v inspected=%v", y, got.focus, selectedRef(got), cmd != nil, f.inspected)
		}
	}
}

func TestImageInfoInspectsFullReference(t *testing.T) {
	f := &fakeImages{all: sampleImages()}
	m := imagesModel(f)
	ref := sampleImages()[1].Reference
	m = selectImage(m, ref)
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if len(f.inspected) == 0 || f.inspected[len(f.inspected)-1] != ref || !strings.Contains(next.(model).infoBox, ref) {
		t.Errorf("inspected = %v", f.inspected)
	}
}

func TestDanglingImagesAreMarkedInPane(t *testing.T) {
	f := &fakeImages{all: sampleImages()}
	m := imagesModel(f)
	if got := m.imageTable.Columns()[0].Title; got != "Name · 2 dangling" {
		t.Errorf("title = %q", got)
	}
	rows := m.imageTable.Rows()
	if rows[1][0] != "◌ alpine" || rows[1][1] != "<none>" || rows[0][0] != "alpine" || rows[0][1] != "latest" {
		t.Errorf("rows = %v", rows)
	}
	out := ansi.Strip(m.View())
	if !strings.Contains(out, "◌ alpine") || !strings.Contains(out, "<none>") || !strings.Contains(out, "2 dangling") {
		t.Errorf("view lacks dangling marks:\n%s", out)
	}

	m.setImages(sampleImages()[:1])
	if got := m.imageTable.Columns()[0].Title; got != "Name" {
		t.Errorf("title without dangling = %q", got)
	}
	if strings.Contains(ansi.Strip(m.View()), "dangling") {
		t.Error("no dangling text expected without dangling images")
	}
}

func TestDanglingViewKeepsTerminalSize(t *testing.T) {
	f := &fakeImages{all: sampleImages()}
	m := imagesModel(f)
	for _, size := range [][2]int{{120, 40}, {80, 24}, {200, 60}, {45, 16}, {40, 10}} {
		m.resize(size[0], size[1])
		out := m.View()
		if lipgloss.Height(out) != size[1] || lipgloss.Width(out) != size[0] {
			t.Errorf("%v: got %dx%d", size, lipgloss.Width(out), lipgloss.Height(out))
		}
		m.confirm = &confirmState{refs: []string{sampleImages()[1].Reference}}
		out = m.View()
		if lipgloss.Height(out) != size[1] || lipgloss.Width(out) != size[0] {
			t.Errorf("%v modal: got %dx%d", size, lipgloss.Width(out), lipgloss.Height(out))
		}
		m.confirm = nil
	}
}

func TestSetImagesKeepsSelectionByReferenceOrClamps(t *testing.T) {
	m := imagesModel(&fakeImages{all: sampleImages()})
	app := sampleImages()[2].Reference
	m = selectImage(m, app)
	m.setImages([]image.Image{sampleImages()[3], sampleImages()[2], sampleImages()[0]})
	if selectedRef(m) != app {
		t.Errorf("selection = %q, want %q kept", selectedRef(m), app)
	}
	m = selectImage(m, sampleImages()[0].Reference) // last row
	m.setImages(sampleImages()[2:4])
	if m.imageTable.Cursor() != 1 {
		t.Errorf("cursor = %d, want clamped to 1", m.imageTable.Cursor())
	}
	m.setImages(nil)
	if _, ok := m.selectedImage(); ok || len(m.imageTable.Rows()) != 0 {
		t.Error("empty list must have no selection")
	}
}

func TestDeleteRefusesImagesThatAreNotDangling(t *testing.T) {
	f := &fakeImages{all: sampleImages()}
	m := imagesModel(f)
	m = selectImage(m, sampleImages()[0].Reference)
	next, cmd := m.Update(key("d"))
	got := next.(model)
	if got.confirm != nil || cmd != nil || got.infoBox != "Only dangling images can be deleted" || len(f.deletedRefs()) != 0 {
		t.Errorf("confirm=%v cmd=%v info=%q", got.confirm != nil, cmd != nil, got.infoBox)
	}
}

func TestDeleteRefusesImageInUse(t *testing.T) {
	f := &fakeImages{all: sampleImages()}
	m := imagesModel(f)
	ref := sampleImages()[1].Reference
	m.setContainers([]container.Container{{ID: "c1", Name: "c1", State: "stopped", Image: ref}})
	m = selectImage(m, ref)
	next, cmd := m.Update(key("d"))
	got := next.(model)
	if got.confirm != nil || cmd != nil || got.infoBox != "In use by c1" || len(f.deletedRefs()) != 0 {
		t.Errorf("confirm=%v cmd=%v info=%q", got.confirm != nil, cmd != nil, got.infoBox)
	}
}

func TestDeleteWithoutImageOrWithoutDeleteFunc(t *testing.T) {
	m := imagesModel(&fakeImages{})
	next, cmd := m.Update(key("d"))
	if got := next.(model); got.confirm != nil || cmd != nil || got.infoBox != "No image selected" {
		t.Errorf("empty: confirm=%v info=%q", got.confirm != nil, got.infoBox)
	}
}

func TestDeleteConfirmRunsExactReferenceAndRefreshes(t *testing.T) {
	f := &fakeImages{all: sampleImages()}
	m := imagesModel(f)
	ref := sampleImages()[1].Reference
	m = selectImage(m, ref)

	next, cmd := m.Update(key("d"))
	m = next.(model)
	if m.confirm == nil || cmd != nil || len(f.deletedRefs()) != 0 {
		t.Fatalf("modal expected, nothing deleted yet: confirm=%v", m.confirm != nil)
	}
	view := ansi.Strip(m.View())
	if !strings.Contains(view, ref) || !strings.Contains(view, "y") || !strings.Contains(view, "esc") {
		t.Errorf("modal lacks reference/keys:\n%s", view)
	}

	next, cmd = m.Update(key("y"))
	m = next.(model)
	if cmd == nil || m.confirm != nil || !m.deleting {
		t.Fatalf("confirm: cmd=%v confirm=%v deleting=%v", cmd != nil, m.confirm != nil, m.deleting)
	}
	if len(f.deletedRefs()) != 0 {
		t.Fatal("deletion must run in the command, not in Update")
	}

	// a second d while one runs is ignored
	next, cmd2 := m.Update(key("d"))
	if next.(model).confirm != nil || cmd2 != nil {
		t.Error("d while deleting must be ignored")
	}

	m = feed(m, cmd)
	if got := f.deletedRefs(); len(got) != 1 || got[0] != ref {
		t.Errorf("deleted = %v, want exactly %q", got, ref)
	}
	if m.deleting || m.infoBox != "Deleted 1 image" || m.source != paneImages {
		t.Errorf("deleting=%v info=%q source=%d", m.deleting, m.infoBox, m.source)
	}
	if len(m.images) != 3 || f.listCalls != 1 {
		t.Errorf("images=%d listCalls=%d", len(m.images), f.listCalls)
	}
	if selectedRef(m) != sampleImages()[2].Reference {
		t.Errorf("selection = %q", selectedRef(m))
	}
	if m.imageTable.Columns()[0].Title != "Name · 1 dangling" {
		t.Errorf("title = %q", m.imageTable.Columns()[0].Title)
	}
}

func TestDeleteLastRowClampsSelection(t *testing.T) {
	f := &fakeImages{all: sampleImages()}
	m := imagesModel(f)
	m = selectImage(m, sampleImages()[3].Reference)
	next, _ := m.Update(key("d"))
	next, cmd := next.(model).Update(key("y"))
	m = feed(next.(model), cmd)
	if m.imageTable.Cursor() != 2 || selectedRef(m) != sampleImages()[2].Reference {
		t.Errorf("cursor=%d selected=%q", m.imageTable.Cursor(), selectedRef(m))
	}
}

func TestDeleteFailureShowsCLIMessage(t *testing.T) {
	ref := sampleImages()[1].Reference
	f := &fakeImages{all: sampleImages(), fail: map[string]string{ref: "image is busy"}}
	m := selectImage(imagesModel(f), ref)
	next, _ := m.Update(key("d"))
	next, cmd := next.(model).Update(key("y"))
	m = feed(next.(model), cmd)
	if m.infoBox != "Failed to delete "+ref+": image is busy" || m.deleting || len(m.images) != 4 {
		t.Errorf("info=%q deleting=%v images=%d", m.infoBox, m.deleting, len(m.images))
	}
}

func TestDeleteResultReplacesShownImageInfo(t *testing.T) {
	f := &fakeImages{all: sampleImages()}
	m := imagesModel(f)
	ref := sampleImages()[1].Reference
	m = selectImage(m, ref)
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(model)
	if !strings.Contains(m.infoBox, "Name: "+ref) {
		t.Fatalf("info = %q", m.infoBox)
	}
	next, _ = m.Update(key("d"))
	next, cmd := next.(model).Update(key("y"))
	m = feed(next.(model), cmd)
	if strings.Contains(m.infoBox, "Name:") || m.infoBox != "Deleted 1 image" {
		t.Errorf("info = %q", m.infoBox)
	}
}

func TestConfirmCancelAndIgnoredKeys(t *testing.T) {
	f := &fakeImages{all: sampleImages()}
	open := func() model {
		m := selectImage(imagesModel(f), sampleImages()[1].Reference)
		next, _ := m.Update(key("d"))
		return next.(model)
	}
	for name, k := range map[string]tea.Msg{"n": key("n"), "esc": tea.KeyMsg{Type: tea.KeyEsc}} {
		next, cmd := open().Update(k)
		if got := next.(model); got.confirm != nil || cmd != nil || got.deleting {
			t.Errorf("%s: confirm=%v cmd=%v deleting=%v", name, got.confirm != nil, cmd != nil, got.deleting)
		}
	}
	for name, k := range map[string]tea.Msg{
		"x": key("x"), "enter": tea.KeyMsg{Type: tea.KeyEnter}, "tab": tea.KeyMsg{Type: tea.KeyTab},
		"down": tea.KeyMsg{Type: tea.KeyDown}, "d": key("d"), "p": key("p"), "?": key("?"), "q": key("q"), "Y": key("Y"),
	} {
		m := open()
		cursor := m.imageTable.Cursor()
		next, cmd := m.Update(k)
		got := next.(model)
		if got.confirm == nil || cmd != nil || got.deleting || got.focus != paneImages || got.imageTable.Cursor() != cursor || got.menu != nil {
			t.Errorf("%s: not ignored (confirm=%v cmd=%v focus=%d cursor=%d help=%v)", name, got.confirm != nil, cmd != nil, got.focus, got.imageTable.Cursor(), got.menu != nil)
		}
	}
	if len(f.deletedRefs()) != 0 {
		t.Errorf("nothing may be deleted: %v", f.deletedRefs())
	}
	// ctrl+c quits even with the modal open
	_, cmd := open().Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if cmd == nil {
		t.Fatal("ctrl+c must quit")
	}
	if _, ok := runCmd(cmd, 100*time.Millisecond)[0].(tea.QuitMsg); !ok {
		t.Error("ctrl+c must produce QuitMsg")
	}
}

func TestConfirmModalBlocksMouse(t *testing.T) {
	f := &fakeImages{all: sampleImages()}
	m := selectImage(imagesModel(f), sampleImages()[1].Reference)
	next, _ := m.Update(key("d"))
	m = next.(model)
	leftW, _, _, _ := m.layout()
	for _, c := range []tea.MouseMsg{click(5, 3), click(leftW+5, 5), click(5, m.height-3), {X: 5, Y: 5, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress}} {
		next, cmd := m.Update(c)
		got := next.(model)
		if got.confirm == nil || cmd != nil || got.focus != paneImages || got.source != m.source || got.imageTable.Cursor() != m.imageTable.Cursor() {
			t.Errorf("mouse %+v not ignored", c)
		}
	}
}

func TestPruneDeletesOnlyFreeDanglingAndReportsSkipped(t *testing.T) {
	imgs := sampleImages()
	imgs = append(imgs, image.Image{Name: "web", Tag: "<none>", Reference: "docker.io/library/web@sha256:" + dg(3), Dangling: true})
	busy := imgs[4].Reference
	f := &fakeImages{all: imgs}
	m := imagesModel(f)
	m.setContainers([]container.Container{{ID: "c9", Name: "c9", State: "running", Image: busy}})
	m = selectImage(m, imgs[2].Reference)
	m.syncDetails() // initial details load is not what this test is about

	next, cmd := m.Update(key("p"))
	m = next.(model)
	if m.confirm == nil || cmd != nil {
		t.Fatal("modal expected")
	}
	view := ansi.Strip(m.View())
	for _, want := range []string{imgs[1].Reference, imgs[3].Reference, "2", "1 in use, skipped"} {
		if !strings.Contains(view, want) {
			t.Errorf("modal lacks %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, busy) {
		t.Error("in-use image must not be listed for deletion")
	}
	next, cmd = m.Update(key("y"))
	m = feed(next.(model), cmd)
	if got := f.deletedRefs(); len(got) != 2 || got[0] != imgs[1].Reference || got[1] != imgs[3].Reference {
		t.Errorf("deleted = %v", got)
	}
	if m.infoBox != "Deleted 2 images\nSkipped 1 in use" {
		t.Errorf("info = %q", m.infoBox)
	}
	if selectedRef(m) != imgs[2].Reference || len(m.images) != 3 {
		t.Errorf("selected=%q images=%d", selectedRef(m), len(m.images))
	}
}

func TestPruneReportsPartialFailuresPerImage(t *testing.T) {
	imgs := sampleImages()
	f := &fakeImages{all: imgs, fail: map[string]string{imgs[3].Reference: "boom"}}
	m := imagesModel(f)
	next, _ := m.Update(key("p"))
	next, cmd := next.(model).Update(key("y"))
	m = feed(next.(model), cmd)
	want := "Deleted 1 image\nFailed to delete " + imgs[3].Reference + ": boom"
	if m.infoBox != want {
		t.Errorf("info = %q, want %q", m.infoBox, want)
	}
	if len(m.images) != 3 {
		t.Errorf("images = %d", len(m.images))
	}
}

func TestPruneWithoutCandidatesShowsMessage(t *testing.T) {
	f := &fakeImages{all: sampleImages()[:1]}
	m := imagesModel(f)
	next, cmd := m.Update(key("p"))
	if got := next.(model); got.confirm != nil || cmd != nil || got.infoBox != "No dangling images" {
		t.Errorf("none: confirm=%v info=%q", got.confirm != nil, got.infoBox)
	}

	f = &fakeImages{all: sampleImages()}
	m = imagesModel(f)
	m.setContainers([]container.Container{
		{ID: "a", Name: "a", Image: sampleImages()[1].Reference},
		{ID: "b", Name: "b", Image: sampleImages()[3].Reference},
	})
	next, cmd = m.Update(key("p"))
	if got := next.(model); got.confirm != nil || cmd != nil || got.infoBox != "All 2 dangling images are in use" || len(f.deletedRefs()) != 0 {
		t.Errorf("all in use: confirm=%v info=%q", got.confirm != nil, got.infoBox)
	}
}

func TestDeleteKeysOnlyActInImagesPane(t *testing.T) {
	f := &fakeImages{all: sampleImages()}
	for _, p := range []pane{paneContainers, paneInfo} {
		m := imagesModel(f)
		m.setContainers(uiContainers(3))
		m.focusPane(p)
		m = selectImage(m, sampleImages()[1].Reference)
		for _, k := range []string{"d", "p"} {
			next, _ := m.Update(key(k))
			if got := next.(model); got.confirm != nil || got.infoBox != "" || got.deleting {
				t.Errorf("pane %d key %s: confirm=%v info=%q", p, k, got.confirm != nil, got.infoBox)
			}
		}
	}
	// d is not intercepted in the containers pane: the table still gets it
	m := uiModel(30)
	before := m.containersTable.Cursor()
	next, _ := m.Update(key("d"))
	if next.(model).containersTable.Cursor() == before {
		t.Error("d must still reach the containers table (half page down)")
	}
}

func TestStartStopRestartStillIgnoreImagesPane(t *testing.T) {
	m := imagesModel(&fakeImages{all: sampleImages()})
	m.setContainers(uiContainers(3))
	m.syncDetails() // initial details load is not what this test is about
	for _, k := range []string{keyStart, keyStop, keyRestart} {
		next, cmd := m.Update(key(k))
		if got := next.(model); cmd != nil || len(got.pending) != 0 {
			t.Errorf("%s in images pane: cmd=%v pending=%v", k, cmd != nil, got.pending)
		}
	}
}

// --- volumes ---

// fakeVolumes replaces the volume CLI: nothing here ever runs the real one.
type fakeVolumes struct {
	mu        sync.Mutex
	all       []volume.Volume
	deleteLog [][]string // every call of delete, with its exact names
	failMsg   map[string]string
	silent    map[string]bool // delete "succeeds" but does nothing (the CLI refusing with exit 0)
	listCalls int
	listErr   error
	block     chan struct{} // when set, delete waits for it
}

func (f *fakeVolumes) list() ([]volume.Volume, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listCalls++
	if f.listErr != nil {
		return nil, f.listErr
	}
	return append([]volume.Volume(nil), f.all...), nil
}

func (f *fakeVolumes) del(names ...string) error {
	if f.block != nil {
		<-f.block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteLog = append(f.deleteLog, append([]string(nil), names...))
	var firstErr error
	for _, n := range names {
		if msg, ok := f.failMsg[n]; ok {
			if firstErr == nil {
				firstErr = errors.New(msg)
			}
			continue
		}
		if f.silent[n] {
			continue
		}
		var rest []volume.Volume
		for _, v := range f.all {
			if v.Name != n {
				rest = append(rest, v)
			}
		}
		f.all = rest
	}
	return firstErr
}

func (f *fakeVolumes) calls() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]string(nil), f.deleteLog...)
}

func (f *fakeVolumes) names() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, v := range f.all {
		out = append(out, v.Name)
	}
	return out
}

func sampleVolumes() []volume.Volume {
	mk := func(name string) volume.Volume {
		return volume.Volume{Name: name, Driver: "local", Format: "ext4", CapacityBytes: 549755813888,
			Created: "2026-12-05T21:14:04Z", Source: "/vols/" + name + "/volume.img"}
	}
	return []volume.Volume{mk("pgdata"), mk("cache"), mk("scratch"), mk("logs")}
}

// volContainers: pgdata is used by a running container, cache by a stopped one.
func volContainers() []container.Container {
	return []container.Container{
		{ID: "db", Name: "db", State: "running", Image: "pg", Volumes: []string{"pgdata"}},
		{ID: "old", Name: "old", State: "stopped", Image: "x", Volumes: []string{"cache", "other"}},
		{ID: "web", Name: "web", State: "running", Image: "w"},
	}
}

// volumesModel is a model with the volumes view open and loaded.
func volumesModel(f *fakeVolumes) model {
	m := newTestModel()
	cols := []table.Column{{Title: "Volumes", Width: 10}, {Title: "", Width: 25}}
	m.volumeTable = table.New(table.WithColumns(cols))
	m.resize(120, 40)
	m.getContainer = fakeContainerDetails
	m.listVolumes = f.list
	m.deleteVolumes = f.del
	m.setContainers(volContainers())
	m.setImages(nil) // gives the images table its real title
	m.focusPane(paneImages)
	next, cmd := m.Update(key("]"))
	m = feedVol(next.(model), cmd)
	return m
}

// feedVol runs a command and hands the volume messages back to the model.
func feedVol(m model, cmd tea.Cmd) model {
	for _, msg := range runCmd(cmd, time.Second) {
		switch msg.(type) {
		case volumesListMsg, volumesDeletedMsg:
			next, _ := m.Update(msg)
			m = next.(model)
		}
	}
	return m
}

func volRows(m model) []string {
	var out []string
	for _, r := range m.volumeTable.Rows() {
		out = append(out, r[0]+"|"+r[1])
	}
	return out
}

func volCursorName(m model) string {
	if v, ok := m.selectedVolume(); ok {
		return v.Name
	}
	return ""
}

func selectVolume(m model, name string) model {
	for i, v := range m.volumes {
		if v.Name == name {
			m.volumeTable.SetCursor(i)
		}
	}
	return m
}

func press(t *testing.T, m model, msg tea.Msg) (model, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(msg)
	return next.(model), cmd
}

func TestVolumeUsersIsPureSortedAndAnyState(t *testing.T) {
	cs := []container.Container{
		{ID: "z", State: "running", Volumes: []string{"v"}},
		{ID: "a", State: "stopped", Volumes: []string{"x", "v"}},
		{ID: "m", State: "running", Volumes: []string{"w"}},
	}
	if got := strings.Join(volumeUsers(cs, "v"), ","); got != "a,z" {
		t.Errorf("users of v = %q, want a,z", got)
	}
	if got := volumeUsers(cs, "nobody"); len(got) != 0 {
		t.Errorf("users of nobody = %v", got)
	}
	if got := volumeUsers(nil, "v"); len(got) != 0 {
		t.Errorf("no containers: %v", got)
	}
}

func TestTabKeysSwitchPane2OnlyWithFocusOnIt(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	// [ ] with focus on pane 1 cycle the container tabs, never pane 2
	for _, p := range []pane{paneContainers} {
		for _, k := range []string{"[", "]"} {
			m := newTestModel()
			m.listVolumes = f.list
			m.focusPane(p)
			next, cmd := m.Update(key(k))
			got := next.(model)
			if isVolumes(got) || cmd != nil || got.focus != p || got.containerTab == m.containerTab {
				t.Errorf("%s with focus %d: volumesView=%v cmd=%v tab=%s", k, p, isVolumes(got), cmd != nil, got.containerTab)
			}
		}
	}
	m := runningModel()
	m.listVolumes = f.list
	m.getContainer = fakeContainerDetails
	for _, tc := range []struct {
		k    string
		want string
	}{{"]", containerLogsTab}, {"[", containerInfoTab}} {
		next, _ := m.Update(key(tc.k))
		m = next.(model)
		if m.containerTab != tc.want || isVolumes(m) || m.focus != paneContainers {
			t.Errorf("key %v: tab=%s volumes=%v focus=%d", tc.k, m.containerTab, isVolumes(m), m.focus)
		}
	}
	if f.listCalls != 0 {
		t.Error("tab keys outside pane 2 must not list volumes")
	}
}

func TestPane2TabKeysGoBackAndForthBetweenImagesAndVolumesAndRememberView(t *testing.T) {
	for _, tc := range []struct {
		name       string
		back, next tea.Msg
	}{
		{"[ ]", key("["), key("]")},
	} {
		f := &fakeVolumes{all: sampleVolumes()}
		m := volumesModel(f)
		if !isVolumes(m) || m.focus != paneImages || f.listCalls != 1 {
			t.Fatalf("%s: setup volumes=%v focus=%d calls=%d", tc.name, isVolumes(m), m.focus, f.listCalls)
		}
		m = selectVolume(m, "scratch")
		m, _ = press(t, m, spaceKey()) // a mark must survive the switches
		m, cmd := press(t, m, tc.back)
		if m.pane2 != tabImages || cmd != nil || m.focus != paneImages || !m.imageTable.Focused() || m.volumeTable.Focused() {
			t.Errorf("%s to images: pane2=%v cmd=%v focus=%d", tc.name, m.pane2, cmd != nil, m.focus)
		}
		// remembered while focus moves around
		m.focusPane(paneContainers)
		m.focusPane(paneImages)
		if m.pane2 != tabImages {
			t.Errorf("%s: view not remembered", tc.name)
		}
		m, cmd = press(t, m, tc.next)
		if !isVolumes(m) || cmd == nil || m.focus != paneImages || !m.volumeTable.Focused() || m.imageTable.Focused() {
			t.Errorf("%s back to volumes: pane2=%v cmd=%v focus=%d", tc.name, m.pane2, cmd != nil, m.focus)
		}
		if f.listCalls != 1 {
			t.Errorf("%s: listing must be a command, not run in Update (calls=%d)", tc.name, f.listCalls)
		}
		m = feedVol(m, cmd)
		if f.listCalls != 2 || !m.marked["scratch"] || len(m.marked) != 1 {
			t.Errorf("%s: calls=%d marks=%v", tc.name, f.listCalls, m.marked)
		}
	}
}

func TestVNoLongerSwitchesAnything(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := imagesModel(&fakeImages{all: sampleImages()})
	m.listVolumes = f.list
	m.syncDetails() // reconcile the (empty) details panel before taking the snapshot
	before := ansi.Strip(m.View())
	next, cmd := m.Update(key("v"))
	got := next.(model)
	if isVolumes(got) || cmd != nil || f.listCalls != 0 || got.focus != paneImages || ansi.Strip(got.View()) != before {
		t.Errorf("v on images: volumes=%v cmd=%v calls=%d", isVolumes(got), cmd != nil, f.listCalls)
	}
	vm := volumesModel(f)
	calls := f.listCalls
	next, cmd = vm.Update(key("v"))
	got = next.(model)
	if !isVolumes(got) || cmd != nil || f.listCalls != calls {
		t.Errorf("v on volumes: volumes=%v cmd=%v", isVolumes(got), cmd != nil)
	}
	for _, c := range commands {
		if c.keys == "v" {
			t.Errorf("registry still lists v: %+v", c)
		}
	}
}

func TestPane2Tabs(t *testing.T) {
	// [ ] in pane 3 showing a container cycle the tabs like left/right
	m := runningModel()
	m.getContainer = fakeContainerDetails
	m.focusPane(paneInfo)
	seq := []struct {
		k    string
		want string
	}{{"]", containerLogsTab}, {"]", containerStatsTab}, {"]", containerConfigTab}, {"]", containerInfoTab}, {"[", containerConfigTab}, {"[", containerStatsTab}, {"[", containerLogsTab}}
	for _, st := range seq {
		next, cmd := m.Update(key(st.k))
		m = next.(model)
		if m.containerTab != st.want || m.focus != paneInfo || isVolumes(m) {
			t.Fatalf("%s: tab=%s", st.k, m.containerTab)
		}
		_ = cmd
	}
	m.stopLogs()
	// showing an image or a volume: nothing
	for _, name := range []string{"details-image", "details-vol"} {
		d := menuModels(t)[name]
		for _, k := range []string{"[", "]"} {
			next, cmd := d.Update(key(k))
			got := next.(model)
			if cmd != nil || got.containerTab != d.containerTab || isVolumes(got) != isVolumes(d) || got.infoBox != d.infoBox || got.source != d.source || got.focus != paneInfo {
				t.Errorf("%s %s must do nothing", name, k)
			}
		}
	}
}
func TestSwitchToVolumesShowsLoadingThenRowsAndRefreshesEachTime(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := newTestModel()
	cols := []table.Column{{Title: "Volumes", Width: 10}, {Title: "", Width: 25}}
	m.volumeTable = table.New(table.WithColumns(cols))
	m.resize(120, 40)
	m.listVolumes = f.list
	m.setContainers(volContainers())
	m.focusPane(paneImages)

	next, cmd := m.Update(key("]"))
	m = next.(model)
	if cmd == nil || f.listCalls != 0 {
		t.Fatalf("listing must be a command, not run in Update: cmd=%v calls=%d", cmd != nil, f.listCalls)
	}
	if rows := volRows(m); len(rows) != 1 || !strings.Contains(rows[0], "Loading volumes...") {
		t.Errorf("loading rows = %v", rows)
	}
	m = feedVol(m, cmd)
	if len(m.volumes) != 4 || f.listCalls != 1 || len(m.volumeTable.Rows()) != 4 {
		t.Errorf("volumes=%d calls=%d rows=%d", len(m.volumes), f.listCalls, len(m.volumeTable.Rows()))
	}
	// leave and come back: refresh again, new volumes show up
	m, _ = press(t, m, key("["))
	f.all = append(f.all, volume.Volume{Name: "fresh"})
	m, cmd = press(t, m, key("]"))
	m = feedVol(m, cmd)
	if f.listCalls != 2 || len(m.volumes) != 5 {
		t.Errorf("calls=%d volumes=%d", f.listCalls, len(m.volumes))
	}
}

func TestListVolumesErrorShownInInfoBox(t *testing.T) {
	f := &fakeVolumes{listErr: errors.New("boom")}
	m := volumesModel(f)
	if !strings.Contains(m.infoBox, "boom") || m.source != paneVolumes {
		t.Errorf("info=%q source=%d", m.infoBox, m.source)
	}
	if len(m.volumes) != 0 || !strings.Contains(volRows(m)[0], "Could not list volumes") {
		t.Errorf("rows = %v", volRows(m))
	}
}

func TestEmptyVolumeListShowsMessageAndKeysAreSafe(t *testing.T) {
	f := &fakeVolumes{}
	m := volumesModel(f)
	if rows := volRows(m); len(rows) != 1 || !strings.Contains(rows[0], "No volumes") {
		t.Errorf("rows = %v", rows)
	}
	for _, k := range []tea.Msg{key("d"), spaceKey(), tea.KeyMsg{Type: tea.KeyEnter}, click(5, yOf(t, m, "No volumes"))} {
		next, cmd := m.Update(k)
		if got := next.(model); got.volConfirm != nil || cmd != nil || len(got.marked) != 0 || len(f.calls()) != 0 {
			t.Errorf("%v: confirm=%v cmd=%v marked=%v", k, got.volConfirm != nil, cmd != nil, got.marked)
		}
	}
}

func TestVolumeRowsShowInUseFromLiveContainers(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := volumesModel(f)
	want := []string{"  pgdata|● in use", "  cache|● in use", "  scratch|○ unused", "  logs|○ unused"}
	if got := volRows(m); strings.Join(got, ";") != strings.Join(want, ";") {
		t.Errorf("rows = %v", got)
	}
	if title := m.volumeTable.Columns()[0].Title; title != "Name · 2 unused" {
		t.Errorf("title = %q", title)
	}
	// a container started using scratch, the cursor must stay where it is
	m = selectVolume(m, "scratch")
	cs := append(volContainers(), container.Container{ID: "n", State: "running", Volumes: []string{"scratch"}})
	m.setContainers(cs)
	if got := volRows(m)[2]; got != "  scratch|● in use" {
		t.Errorf("scratch row = %q", got)
	}
	if volCursorName(m) != "scratch" || m.volumeTable.Columns()[0].Title != "Name · 1 unused" {
		t.Errorf("cursor=%q title=%q", volCursorName(m), m.volumeTable.Columns()[0].Title)
	}
	// every container gone: all unused
	m.setContainers(nil)
	if m.volumeTable.Columns()[0].Title != "Name · 4 unused" || volCursorName(m) != "scratch" {
		t.Errorf("title=%q cursor=%q", m.volumeTable.Columns()[0].Title, volCursorName(m))
	}
}

func TestVolumesTitleHasNoCountWhenAllInUse(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()[:2]}
	m := volumesModel(f)
	if title := m.volumeTable.Columns()[0].Title; title != "Name" {
		t.Errorf("title = %q", title)
	}
}

func TestVolumesViewFillsTerminalAtSeveralSizes(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := volumesModel(f)
	long := volume.Volume{Name: strings.Repeat("very-long-volume-name-", 5)}
	m.setVolumes(append(append([]volume.Volume(nil), m.volumes...), long))
	m.marked = map[string]bool{"pgdata": true}
	m.refreshVolumeRows()
	for _, size := range [][2]int{{120, 40}, {80, 24}, {200, 60}, {40, 14}} {
		m.resize(size[0], size[1])
		out := m.View()
		if h, w := lipgloss.Height(out), lipgloss.Width(out); h != size[1] || w != size[0] {
			t.Errorf("%v: got %dx%d", size, w, h)
		}
	}
	m.resize(120, 40)
	if v := ansi.Strip(m.View()); !strings.Contains(v, "○ unused") || !strings.Contains(v, "● in use") {
		t.Errorf("status column missing:\n%s", v)
	}
}

func TestSpaceMarksVolumeWithoutMovingAndToggles(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := volumesModel(f)
	m = selectVolume(m, "scratch")
	m, cmd := press(t, m, spaceKey())
	if cmd != nil || volCursorName(m) != "scratch" || !m.marked["scratch"] {
		t.Fatalf("cmd=%v cursor=%q marked=%v", cmd != nil, volCursorName(m), m.marked)
	}
	if got := volRows(m)[2]; got != "✓ scratch|○ unused" {
		t.Errorf("row = %q", got)
	}
	if !strings.Contains(ansi.Strip(m.View()), "✓ scratch") {
		t.Error("marker not visible on screen")
	}
	m, _ = press(t, m, spaceKey())
	if m.marked["scratch"] || volRows(m)[2] != "  scratch|○ unused" {
		t.Errorf("unmark: marked=%v row=%q", m.marked, volRows(m)[2])
	}
}

func TestMarksSurviveRefreshByNameAndSwitchAndAreDroppedWhenGone(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := volumesModel(f)
	for _, n := range []string{"scratch", "logs"} {
		m = selectVolume(m, n)
		m, _ = press(t, m, spaceKey())
	}
	// the list comes back in another order: marks follow the names
	reordered := []volume.Volume{sampleVolumes()[3], sampleVolumes()[0], sampleVolumes()[2], sampleVolumes()[1]}
	m.setVolumes(reordered)
	if got := volRows(m); got[0] != "✓ logs|○ unused" || got[2] != "✓ scratch|○ unused" || got[1] != "  pgdata|● in use" {
		t.Errorf("rows after reorder = %v", got)
	}
	// switching to images and back keeps them
	m, _ = press(t, m, key("["))
	m, cmd := press(t, m, key("]"))
	m = feedVol(m, cmd)
	if !m.marked["scratch"] || !m.marked["logs"] {
		t.Errorf("marks lost on switch: %v", m.marked)
	}
	// logs disappears: its mark goes, scratch stays
	m.setVolumes(sampleVolumes()[:3])
	if m.marked["logs"] || !m.marked["scratch"] || len(m.marked) != 1 {
		t.Errorf("marks = %v", m.marked)
	}
	// and a volume that comes back later is not silently marked again
	m.setVolumes(sampleVolumes())
	if m.marked["logs"] {
		t.Error("a mark must not come back with the volume")
	}
}

func TestSpaceStillCollapsesGroupsAndIsNotMarkInImages(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := volumesModel(f)
	// pane 1 keeps collapsing
	m.setContainers(sampleContainers())
	m = selectNamed(m, "valkey")
	m.focusPane(paneContainers)
	m, _ = press(t, m, spaceKey())
	if len(m.collapsed) == 0 || len(m.marked) != 0 {
		t.Errorf("collapsed=%v marked=%v", m.collapsed, m.marked)
	}
	// images view: space is the table's page down, no mark
	m.focusPane(paneImages)
	m, _ = press(t, m, key("[")) // back to images
	m.imageTable.SetRows([]table.Row{{"a", "1"}, {"b", "1"}, {"c", "1"}, {"d", "1"}})
	m, _ = press(t, m, spaceKey())
	if m.imageTable.Cursor() == 0 || len(m.marked) != 0 {
		t.Errorf("images: cursor=%d marked=%v", m.imageTable.Cursor(), m.marked)
	}
	// details pane: nothing
	m.focusPane(paneInfo)
	m, _ = press(t, m, spaceKey())
	if len(m.marked) != 0 {
		t.Error("space in pane 3 must not mark")
	}
}

func TestEnterAndClickLoadVolumeDetails(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	f.all[0].Labels = map[string]string{"env": "dev", "app": "x"}
	m := volumesModel(f)
	m.setVolumes(append([]volume.Volume(nil), f.all...))

	m = selectVolume(m, "pgdata")
	m, _ = press(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.source != paneVolumes || m.focus != paneImages {
		t.Errorf("source=%d focus=%d", m.source, m.focus)
	}
	for _, want := range []string{"Name: pgdata", "Status: In use by: db (running)", "Driver: local", "Format: ext4",
		"Capacity: 512.0 GiB", "provisioned", "Created: ", "Mount source: /vols/pgdata/volume.img", "Labels:", "  app=x", "  env=dev"} {
		if !strings.Contains(m.infoBox, want) {
			t.Errorf("details lack %q:\n%s", want, m.infoBox)
		}
	}
	if strings.Index(m.infoBox, "app=x") > strings.Index(m.infoBox, "env=dev") {
		t.Error("labels must be sorted")
	}

	// stopped user, listed with its state; several users sorted
	cs := append(volContainers(), container.Container{ID: "aa", State: "running", Volumes: []string{"cache"}})
	m.setContainers(cs)
	m = selectVolume(m, "cache")
	m, _ = press(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.infoBox, "Status: In use by: aa (running), old (stopped)") {
		t.Errorf("details:\n%s", m.infoBox)
	}
	// unused, no labels
	m = selectVolume(m, "scratch")
	m, _ = press(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.infoBox, "Status: Unused") || strings.Contains(m.infoBox, "Labels") {
		t.Errorf("details:\n%s", m.infoBox)
	}
	// the tab bar behaves as for images: nothing active, still drawn
	if out := ansi.Strip(m.View()); !strings.Contains(out, "Info") || !strings.Contains(out, "Stats") {
		t.Error("tab bar missing")
	}
	m = selectVolume(m, "logs")
	m.focusPane(paneContainers)
	y := yOf(t, m, "scratch")
	m, _ = press(t, m, click(5, y))
	if volCursorName(m) != "scratch" || m.focus != paneImages || m.source != paneVolumes || !strings.Contains(m.infoBox, "Name: scratch") {
		t.Errorf("click: cursor=%q focus=%d source=%d info=%q", volCursorName(m), m.focus, m.source, m.infoBox)
	}
}

func TestClickOnVolumeHeaderOrEmptyAreaOnlyFocuses(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := volumesModel(f)
	m = selectVolume(m, "cache")
	m.focusPane(paneContainers)
	_, _, topH, bottomH := m.layout()
	for _, y := range []int{topH + 1, topH + 2, topH + bottomH - 3} {
		next, cmd := m.Update(click(5, y))
		got := next.(model)
		if got.focus != paneImages || volCursorName(got) != "cache" || cmd != nil || got.source == paneVolumes {
			t.Errorf("y=%d: focus=%d cursor=%q source=%d", y, got.focus, volCursorName(got), got.source)
		}
	}
}

func TestDeleteWithNoDeletableTargetShowsReasonAndNoModal(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := volumesModel(f)
	m = selectVolume(m, "cache")
	m, cmd := press(t, m, key("d"))
	if m.volConfirm != nil || cmd != nil || len(f.calls()) != 0 || m.deleting {
		t.Fatalf("confirm=%v cmd=%v calls=%v", m.volConfirm != nil, cmd != nil, f.calls())
	}
	if m.infoBox != "cache is in use by old" || m.source != paneVolumes {
		t.Errorf("info = %q", m.infoBox)
	}
	// several marked, all in use: every reason is listed
	for _, n := range []string{"pgdata", "cache"} {
		m = selectVolume(m, n)
		m, _ = press(t, m, spaceKey())
	}
	m, cmd = press(t, m, key("d"))
	if m.volConfirm != nil || cmd != nil || m.infoBox != "pgdata is in use by db\ncache is in use by old" {
		t.Errorf("confirm=%v info=%q", m.volConfirm != nil, m.infoBox)
	}
}

func TestDeleteModalListsNamesSkippedAndDataLossWarning(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := volumesModel(f)
	for _, n := range []string{"scratch", "pgdata", "logs"} {
		m = selectVolume(m, n)
		m, _ = press(t, m, spaceKey())
	}
	m, cmd := press(t, m, key("d"))
	if m.volConfirm == nil || cmd != nil || len(f.calls()) != 0 {
		t.Fatalf("modal expected, nothing deleted: confirm=%v cmd=%v", m.volConfirm != nil, cmd != nil)
	}
	if got := strings.Join(m.volConfirm.names, ","); got != "scratch,logs" {
		t.Errorf("names = %q (list order, in-use dropped)", got)
	}
	view := ansi.Strip(m.View())
	for _, want := range []string{"Delete 2 volumes?", "• scratch", "• logs", "1 in use, skipped", "pgdata is in use by db",
		"permanently destroys its data", "y confirm", "esc"} {
		if !strings.Contains(view, want) {
			t.Errorf("modal lacks %q:\n%s", want, view)
		}
	}
	if lipgloss.Height(m.View()) != 40 || lipgloss.Width(m.View()) != 120 {
		t.Error("modal must fill the terminal")
	}
	for _, size := range [][2]int{{80, 24}, {40, 14}, {30, 10}} {
		m.resize(size[0], size[1])
		out := m.View()
		if lipgloss.Height(out) > size[1] || lipgloss.Width(out) > size[0] {
			t.Errorf("modal %v overflows: %dx%d", size, lipgloss.Width(out), lipgloss.Height(out))
		}
	}
}

func TestDeleteWithoutMarksTargetsCursorRow(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := volumesModel(f)
	m = selectVolume(m, "scratch")
	m, _ = press(t, m, key("d"))
	if m.volConfirm == nil || strings.Join(m.volConfirm.names, ",") != "scratch" || !strings.Contains(ansi.Strip(m.View()), "Delete volume?") {
		t.Fatalf("confirm = %+v", m.volConfirm)
	}
	// marks win over the cursor
	m.volConfirm = nil
	m = selectVolume(m, "logs")
	m, _ = press(t, m, spaceKey())
	m = selectVolume(m, "scratch")
	m, _ = press(t, m, key("d"))
	if m.volConfirm == nil || strings.Join(m.volConfirm.names, ",") != "logs" {
		t.Errorf("confirm = %+v", m.volConfirm)
	}
}

func TestVolumeConfirmCancelAndIgnoredKeys(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	open := func() model {
		m := selectVolume(volumesModel(f), "scratch")
		m, _ = press(t, m, key("d"))
		return m
	}
	for name, k := range map[string]tea.Msg{"n": key("n"), "esc": tea.KeyMsg{Type: tea.KeyEsc}} {
		next, cmd := open().Update(k)
		if got := next.(model); got.volConfirm != nil || cmd != nil || got.deleting {
			t.Errorf("%s: confirm=%v cmd=%v deleting=%v", name, got.volConfirm != nil, cmd != nil, got.deleting)
		}
	}
	for name, k := range map[string]tea.Msg{
		"x": key("x"), "enter": tea.KeyMsg{Type: tea.KeyEnter}, "tab": tea.KeyMsg{Type: tea.KeyTab}, "space": spaceKey(),
		"down": tea.KeyMsg{Type: tea.KeyDown}, "d": key("d"), "p": key("p"), "v": key("v"), "]": key("]"), "[": key("["), "?": key("?"), "q": key("q"), "Y": key("Y"),
	} {
		m := open()
		cursor := m.volumeTable.Cursor()
		next, cmd := m.Update(k)
		got := next.(model)
		if got.volConfirm == nil || cmd != nil || got.deleting || got.focus != paneImages || got.volumeTable.Cursor() != cursor || got.menu != nil || !isVolumes(got) || len(got.marked) != 0 {
			t.Errorf("%s: not ignored", name)
		}
	}
	if len(f.calls()) != 0 {
		t.Errorf("nothing may be deleted: %v", f.calls())
	}
	_, cmd := open().Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if cmd == nil {
		t.Fatal("ctrl+c must quit")
	}
	if _, ok := runCmd(cmd, 100*time.Millisecond)[0].(tea.QuitMsg); !ok {
		t.Error("ctrl+c must produce QuitMsg")
	}
}

func TestVolumeConfirmModalBlocksMouse(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := selectVolume(volumesModel(f), "scratch")
	m, _ = press(t, m, key("d"))
	leftW, _, _, _ := m.layout()
	for _, c := range []tea.MouseMsg{click(5, 3), click(leftW+5, 5), click(5, m.height-3), {X: 5, Y: 5, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress}} {
		next, cmd := m.Update(c)
		got := next.(model)
		if got.volConfirm == nil || cmd != nil || got.focus != paneImages || got.source != m.source || got.volumeTable.Cursor() != m.volumeTable.Cursor() {
			t.Errorf("mouse %+v not ignored", c)
		}
	}
}

func TestVolumeConfirmRunsExactNamesAndReportsFromRelist(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := volumesModel(f)
	for _, n := range []string{"scratch", "logs"} {
		m = selectVolume(m, n)
		m, _ = press(t, m, spaceKey())
	}
	m = selectVolume(m, "scratch")
	m, _ = press(t, m, key("d"))
	listsBefore := f.listCalls
	m, cmd := press(t, m, key("y"))
	if cmd == nil || m.volConfirm != nil || !m.deleting || m.infoBox != "Deleting..." {
		t.Fatalf("confirm: cmd=%v confirm=%v deleting=%v info=%q", cmd != nil, m.volConfirm != nil, m.deleting, m.infoBox)
	}
	if len(f.calls()) != 0 {
		t.Fatal("deletion must run in the command, not in Update")
	}
	// one deletion at a time
	if next, cmd2 := m.Update(key("d")); next.(model).volConfirm != nil || cmd2 != nil {
		t.Error("d while deleting must be ignored")
	}
	m = feedVol(m, cmd)
	got := f.calls()
	var all []string
	for _, c := range got {
		all = append(all, c...)
	}
	sort.Strings(all)
	if strings.Join(all, ",") != "logs,scratch" {
		t.Errorf("delete received %v, want exactly logs and scratch", got)
	}
	for _, c := range got {
		for _, n := range c {
			if strings.HasPrefix(n, "-") || n == "" {
				t.Errorf("bad name %q", n)
			}
		}
	}
	if f.listCalls != listsBefore+1 {
		t.Errorf("listCalls = %d, want one re-list", f.listCalls-listsBefore)
	}
	if m.deleting || m.source != paneVolumes {
		t.Errorf("deleting=%v source=%d", m.deleting, m.source)
	}
	if !strings.Contains(m.infoBox, "Deleted 2 volumes: ") || !strings.Contains(m.infoBox, "scratch") || !strings.Contains(m.infoBox, "logs") {
		t.Errorf("info = %q", m.infoBox)
	}
	if len(m.volumes) != 2 || len(m.marked) != 0 || strings.Join(f.names(), ",") != "pgdata,cache" {
		t.Errorf("volumes=%d marked=%v remaining=%v", len(m.volumes), m.marked, f.names())
	}
	if c := m.volumeTable.Cursor(); c < 0 || c >= len(m.volumes) {
		t.Errorf("cursor = %d", c)
	}
	if m.volumeTable.Columns()[0].Title != "Name" {
		t.Errorf("title = %q", m.volumeTable.Columns()[0].Title)
	}
}

func TestVolumeDeleteIsReportedFromRealStateNotFromCLIAnswer(t *testing.T) {
	// the CLI answers fine (exit 0) but the volume is still there; the other fails loudly
	f := &fakeVolumes{all: sampleVolumes(), silent: map[string]bool{"scratch": true}, failMsg: map[string]string{"logs": "failed to delete volume 'logs': busy"}}
	m := volumesModel(f)
	for _, n := range []string{"scratch", "logs"} {
		m = selectVolume(m, n)
		m, _ = press(t, m, spaceKey())
	}
	m, _ = press(t, m, key("d"))
	m, cmd := press(t, m, key("y"))
	m = feedVol(m, cmd)
	if strings.Contains(m.infoBox, "Deleted") {
		t.Errorf("nothing was deleted: %q", m.infoBox)
	}
	for _, want := range []string{"Failed to delete scratch: still exists after delete", "Failed to delete logs: failed to delete volume 'logs': busy"} {
		if !strings.Contains(m.infoBox, want) {
			t.Errorf("info lacks %q:\n%s", want, m.infoBox)
		}
	}
	if len(m.volumes) != 4 {
		t.Errorf("volumes = %d, want 4 (all still there)", len(m.volumes))
	}
	// failed volumes are still there: marks stay so the user can retry
	if !m.marked["scratch"] || !m.marked["logs"] {
		t.Errorf("marks = %v", m.marked)
	}
}

func TestVolumeDeleteMixedResult(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes(), failMsg: map[string]string{"logs": "failed to delete volume 'logs': busy"}}
	m := volumesModel(f)
	for _, n := range []string{"scratch", "logs"} {
		m = selectVolume(m, n)
		m, _ = press(t, m, spaceKey())
	}
	m, _ = press(t, m, key("d"))
	m, cmd := press(t, m, key("y"))
	m = feedVol(m, cmd)
	if !strings.Contains(m.infoBox, "Deleted 1 volume: scratch") || !strings.Contains(m.infoBox, "Failed to delete logs: failed to delete volume 'logs': busy") {
		t.Errorf("info:\n%s", m.infoBox)
	}
	if m.marked["scratch"] || !m.marked["logs"] || len(m.volumes) != 3 {
		t.Errorf("marks=%v volumes=%d", m.marked, len(m.volumes))
	}
}

func TestVolumeNewlyInUseAtConfirmIsDropped(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := volumesModel(f)
	for _, n := range []string{"scratch", "logs"} {
		m = selectVolume(m, n)
		m, _ = press(t, m, spaceKey())
	}
	m, _ = press(t, m, key("d"))
	// while the modal is open a container starts using scratch
	m.setContainers(append(volContainers(), container.Container{ID: "late", State: "created", Volumes: []string{"scratch"}}))
	m, cmd := press(t, m, key("y"))
	m = feedVol(m, cmd)
	if got := f.calls(); len(got) != 1 || strings.Join(got[0], ",") != "logs" {
		t.Errorf("delete calls = %v, want only logs", got)
	}
	if strings.Join(f.names(), ",") != "pgdata,cache,scratch" {
		t.Errorf("remaining = %v", f.names())
	}
	if !strings.Contains(m.infoBox, "Skipped: scratch is in use by late") {
		t.Errorf("info = %q", m.infoBox)
	}
}

func TestVolumeAllNewlyInUseAtConfirmCallsNothing(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := selectVolume(volumesModel(f), "scratch")
	m, _ = press(t, m, key("d"))
	m.setContainers(append(volContainers(), container.Container{ID: "late", State: "running", Volumes: []string{"scratch"}}))
	listsBefore := f.listCalls
	m, cmd := press(t, m, key("y"))
	if cmd != nil || m.deleting || len(f.calls()) != 0 || f.listCalls != listsBefore {
		t.Errorf("cmd=%v deleting=%v calls=%v", cmd != nil, m.deleting, f.calls())
	}
	if !strings.Contains(m.infoBox, "Nothing deleted") || !strings.Contains(m.infoBox, "scratch is in use by late") {
		t.Errorf("info = %q", m.infoBox)
	}
}

func TestVolumeDeleteKeepsCursorValidAndReplacesShownDetails(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := volumesModel(f)
	m = selectVolume(m, "logs") // last row
	m, _ = press(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.infoBox, "Name: logs") {
		t.Fatal("details not shown")
	}
	m, _ = press(t, m, key("d"))
	m, cmd := press(t, m, key("y"))
	m = feedVol(m, cmd)
	if strings.Contains(m.infoBox, "Name: logs") || m.infoBox != "Deleted 1 volume: logs" {
		t.Errorf("info = %q", m.infoBox)
	}
	if c := m.volumeTable.Cursor(); c != 2 || volCursorName(m) != "scratch" {
		t.Errorf("cursor=%d name=%q", c, volCursorName(m))
	}
}

func TestDeletingTheLastVolumeLeavesEmptyList(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()[2:3]}
	m := volumesModel(f)
	m, _ = press(t, m, key("d"))
	m, cmd := press(t, m, key("y"))
	m = feedVol(m, cmd)
	if rows := volRows(m); len(rows) != 1 || !strings.Contains(rows[0], "No volumes") || m.volumeTable.Cursor() != 0 {
		t.Errorf("rows=%v cursor=%d", rows, m.volumeTable.Cursor())
	}
	if _, ok := m.selectedVolume(); ok {
		t.Error("no volume may be selected")
	}
}

func TestVolumeDeleteErrorsOfRelistAreShown(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := selectVolume(volumesModel(f), "scratch")
	m, _ = press(t, m, key("d"))
	m, cmd := press(t, m, key("y"))
	f.listErr = errors.New("cli gone")
	m = feedVol(m, cmd)
	if !strings.Contains(m.infoBox, "Could not refresh volumes: cli gone") || !strings.Contains(m.infoBox, "Not verified: scratch") || strings.Contains(m.infoBox, "Deleted") {
		t.Errorf("info = %q", m.infoBox)
	}
	if len(m.volumes) != 4 {
		t.Error("the old list stays when the refresh fails")
	}
}

func TestStaleVolumeListAnswerIsIgnored(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := volumesModel(f)
	stale := volumesListMsg{gen: m.volGen - 1, volumes: nil}
	next, _ := m.Update(stale)
	if len(next.(model).volumes) != 4 {
		t.Error("a stale answer must be dropped")
	}
	// a list requested before a deletion started is stale once it runs
	m = selectVolume(m, "scratch")
	m, _ = press(t, m, key("d"))
	old := volumesListMsg{gen: m.volGen, volumes: sampleVolumes()}
	m, _ = press(t, m, key("y"))
	next, _ = m.Update(old)
	if got := next.(model); len(got.volumes) != 4 || got.infoBox != "Deleting..." {
		t.Errorf("stale list applied: volumes=%d info=%q", len(got.volumes), got.infoBox)
	}
}

func TestDeleteKeyScopesWithVolumesAndImages(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	// images view: d still goes to the dangling flow, volumes untouched
	fi := &fakeImages{all: sampleImages()}
	m := imagesModel(fi)
	m.listVolumes = f.list
	m.deleteVolumes = f.del
	m = selectImage(m, sampleImages()[1].Reference)
	m, _ = press(t, m, key("d"))
	if m.confirm == nil || m.volConfirm != nil {
		t.Error("d in the images view must open the image confirmation")
	}
	// volumes view: p does nothing, d does not reach images
	m = volumesModel(f)
	m.images = sampleImages()
	m.imageTable.SetRows([]table.Row{{"a", "1"}})
	m = selectVolume(m, "scratch")
	m, cmd := press(t, m, key("p"))
	if m.confirm != nil || m.volConfirm != nil || cmd != nil || m.deleting || m.infoBox != "" {
		t.Errorf("p in volumes: confirm=%v vol=%v info=%q", m.confirm != nil, m.volConfirm != nil, m.infoBox)
	}
	m, _ = press(t, m, key("d"))
	if m.confirm != nil || m.volConfirm == nil {
		t.Error("d in the volumes view must open the volume confirmation only")
	}
	// elsewhere d is unchanged: the focused table keeps it
	m.volConfirm = nil
	m.setContainers(uiContainers(30))
	m.focusPane(paneContainers)
	before := m.containersTable.Cursor()
	m, _ = press(t, m, key("d"))
	if m.containersTable.Cursor() == before || m.volConfirm != nil {
		t.Error("d in pane 1 must still reach the containers table")
	}
	m.focusPane(paneInfo)
	m, _ = press(t, m, key("d"))
	if m.volConfirm != nil || m.confirm != nil {
		t.Error("d in pane 3 must do nothing")
	}
}

func TestVolumeViewKeysStillIgnoreStartStopRestart(t *testing.T) {
	f := &fakeVolumes{all: sampleVolumes()}
	m := volumesModel(f)
	for _, k := range []string{keyStart, keyStop, keyRestart} {
		next, cmd := m.Update(key(k))
		if got := next.(model); cmd != nil || len(got.pending) != 0 || got.infoBox != "" {
			t.Errorf("%s in volumes view: cmd=%v pending=%v info=%q", k, cmd != nil, got.pending, got.infoBox)
		}
	}
}

func TestClassifyDeletion(t *testing.T) {
	after := []volume.Volume{{Name: "b"}}
	del, failed, unv := classifyDeletion([]string{"a", "b", "c"}, map[string]error{"c": errors.New("x")}, after, nil)
	// the real state decides: c is gone although the CLI complained
	if strings.Join(del, ",") != "a,c" || len(failed) != 1 || failed[0].name != "b" || failed[0].msg != "still exists after delete" || len(unv) != 0 {
		t.Errorf("del=%v failed=%v unv=%v", del, failed, unv)
	}
	del, failed, unv = classifyDeletion([]string{"a", "b"}, map[string]error{"b": errors.New("boom")}, nil, errors.New("list"))
	if len(del) != 0 || len(failed) != 1 || failed[0].msg != "boom" || strings.Join(unv, ",") != "a" {
		t.Errorf("del=%v failed=%v unv=%v", del, failed, unv)
	}
}

// --- keybindings menu ---

func kt(t tea.KeyType) tea.Msg { return tea.KeyMsg{Type: t} }

func openMenu(t *testing.T, m model) model {
	t.Helper()
	m, _ = press(t, m, key("?"))
	if m.menu == nil {
		t.Fatal("? must open the menu")
	}
	return m
}

func menuText(m model) string { return ansi.Strip(m.View()) }

// menuModels are the contexts the menu can open in, one per section.
func menuModels(t *testing.T) map[string]model {
	t.Helper()
	fi := &fakeImages{all: sampleImages()}
	fv := &fakeVolumes{all: sampleVolumes()}
	details := runningModel()
	details.getContainer = fakeContainerDetails
	details.focusPane(paneInfo)
	imgInfo := selectImage(imagesModel(fi), sampleImages()[1].Reference)
	imgInfo.loadImageInfo()
	imgInfo.focusPane(paneInfo)
	volInfo := volumesModel(fv)
	volInfo.loadVolumeInfo()
	volInfo.focusPane(paneInfo)
	netInfo := networksModel(&fakeNetworks{all: sampleNetworks()})
	netInfo.loadNetworkInfo()
	netInfo.focusPane(paneInfo)
	var copied []string
	sel := copyModel(&copied)
	sel.appendLogs([]string{"hello world"})
	sel.focusPane(paneInfo)
	x0, y0 := sel.logOrigin()
	sel, _ = send(sel, click(x0, y0), motion(x0+4, y0))
	cfgDetails := details
	cfgDetails.containerTab = containerConfigTab
	return map[string]model{
		"details-config":         cfgDetails,
		"details-logs-selection": sel,
		"containers":             runningModel(),
		"images":                 imagesModel(fi),
		"volumes":                volumesModel(fv),
		"networks":               networksModel(&fakeNetworks{all: sampleNetworks()}),
		"details-net":            netInfo,
		"details-cont":           details,
		"details-image":          imgInfo,
		"details-vol":            volInfo,
	}
}

func menuHeaders(m model) []string {
	var out []string
	for _, it := range buildMenuItems(m, "") {
		if it.header {
			out = append(out, it.label)
		}
	}
	return out
}

// selCmd returns the menu row under the cursor.
func selCmd(t *testing.T, m model) menuItem {
	t.Helper()
	it, ok := m.menuSelected()
	if !ok {
		t.Fatal("no selected menu item")
	}
	return it
}

// goTo moves the cursor with real key presses until it is on the command.
func goTo(t *testing.T, m model, shortcut, descPrefix string) model {
	t.Helper()
	m, _ = press(t, m, kt(tea.KeyHome))
	for i := 0; i < 80; i++ {
		if it, ok := m.menuSelected(); ok && it.cmd.keys == shortcut && strings.HasPrefix(it.cmd.desc, descPrefix) {
			return m
		}
		m, _ = press(t, m, kt(tea.KeyDown))
	}
	t.Fatalf("command %q %q not reachable:\n%s", shortcut, descPrefix, menuText(m))
	return m
}

func rowInner(line string) string {
	return strings.TrimSpace(strings.Trim(strings.TrimSpace(line), "│"))
}

// menuPos returns the screen cell of the row that shows the shortcut and desc.
func menuPos(t *testing.T, m model, shortcut, descPrefix string) (x, y int) {
	t.Helper()
	for y, line := range strings.Split(menuText(m), "\n") {
		inner := rowInner(line)
		if strings.HasPrefix(inner, shortcut) && strings.Contains(inner, descPrefix) {
			return ansi.StringWidth(line[:strings.Index(line, shortcut)]), y
		}
	}
	t.Fatalf("row %q %q not on screen:\n%s", shortcut, descPrefix, menuText(m))
	return 0, 0
}

func isQuit(cmd tea.Cmd) bool {
	for _, msg := range runCmd(cmd, 200*time.Millisecond) {
		if _, ok := msg.(tea.QuitMsg); ok {
			return true
		}
	}
	return false
}

// --- adapted help tests (rules 1, 7, 9) ---

func TestMenuListsEveryRegisteredCommand(t *testing.T) {
	seen := map[string]bool{}
	for name, m := range menuModels(t) {
		if name != "details-logs-selection" { // a resize clears the selection
			m.resize(120, 60)
		}
		m = openMenu(t, m)
		out := menuText(m)
		for _, it := range buildMenuItems(m, "") {
			if it.header {
				continue
			}
			seen[it.cmd.section+"|"+it.cmd.keys+"|"+it.cmd.desc] = true
			if !strings.Contains(out, it.cmd.keys) || !strings.Contains(out, it.cmd.desc) {
				t.Errorf("%s: menu missing %q / %q", name, it.cmd.keys, it.cmd.desc)
			}
		}
	}
	if len(commands) == 0 {
		t.Fatal("empty registry")
	}
	for _, c := range commands {
		if !seen[c.section+"|"+c.keys+"|"+c.desc] {
			t.Errorf("command %q %q is never shown in any context", c.keys, c.desc)
		}
	}
}

func TestMenuToggleAndActionKeysOnEmptyList(t *testing.T) {
	m := model{
		containersTable: table.New(table.WithColumns([]table.Column{{Title: "C", Width: 5}}), table.WithFocused(true)),
		width:           100, height: 40,
	}
	m = openMenu(t, m)
	next, _ := m.Update(kt(tea.KeyEsc))
	if next.(model).menu != nil {
		t.Fatal("esc should close the menu")
	}
	m = next.(model)
	for _, k := range []string{keyStart, keyStop, keyRestart} {
		next, cmd := m.Update(key(k))
		if cmd != nil || next.(model).infoBox != "No container selected" {
			t.Errorf("%s with empty list: cmd=%v info=%q", k, cmd != nil, next.(model).infoBox)
		}
	}
}

func TestMenuListsCollapseShortcut(t *testing.T) {
	found := false
	for _, c := range commands {
		if c.keys == "space" && c.desc == "Collapse / expand project group" && c.section == "Containers" {
			found = true
		}
	}
	if !found {
		t.Error("registry lacks space in Containers")
	}
	if out := menuText(openMenu(t, runningModel())); !strings.Contains(out, "Collapse / expand project group") {
		t.Error("menu does not list the collapse shortcut")
	}
}

func TestMenuListsDeleteAndClickShortcuts(t *testing.T) {
	m := imagesModel(&fakeImages{all: sampleImages()})
	m.resize(120, 50)
	out := menuText(openMenu(t, m))
	for _, want := range []string{"Delete selected dangling image", "Delete all dangling images", "Images", "Click a row"} {
		if !strings.Contains(out, want) {
			t.Errorf("menu lacks %q", want)
		}
	}
}

func TestMenuListsVolumeShortcuts(t *testing.T) {
	m := volumesModel(&fakeVolumes{all: sampleVolumes()})
	m.resize(120, 60)
	out := menuText(openMenu(t, m))
	for _, want := range []string{"Previous tab", "Next tab", "Click a tab", "Mark / unmark volume", "Delete marked volumes (or the selected one)", "Volumes", "Click a row"} {
		if !strings.Contains(out, want) {
			t.Errorf("menu lacks %q", want)
		}
	}
	if strings.Contains(out, "Collapse / expand project group") {
		t.Error("container shortcuts must not show in the Volumes menu")
	}
}

func TestMenuBlocksClicksAndNothingReachesPanels(t *testing.T) {
	m := openMenu(t, uiModel(5))
	// a click on a container row, outside the modal: closes, never opens it
	next, cmd := m.Update(click(2, yOf(t, uiModel(5), "svc03")))
	got := next.(model)
	if cmd != nil || got.menu != nil || got.focus != paneContainers || got.source != paneContainers || got.infoBox != "" || selectedName(got) != selectedName(uiModel(5)) {
		t.Errorf("click outside must only close: menu=%v focus=%d source=%d info=%q sel=%s", got.menu != nil, got.focus, got.source, got.infoBox, selectedName(got))
	}
}

// --- rule 1: open and close ---

func TestMenuOpensWithTitleAndFillsTerminal(t *testing.T) {
	m := openMenu(t, uiModel(5))
	out := menuText(m)
	if !strings.Contains(out, "Keybindings: Containers") {
		t.Errorf("title missing:\n%s", out)
	}
	if strings.Contains(out, "svc01") {
		t.Error("the menu replaces the screen: panels must not show")
	}
	if lipgloss.Width(out) != 120 || lipgloss.Height(out) != 40 {
		t.Errorf("size %dx%d", lipgloss.Width(out), lipgloss.Height(out))
	}
}

func TestMenuCloseKeysAndCtrlC(t *testing.T) {
	for _, k := range []tea.Msg{kt(tea.KeyEsc), key("q"), key("?")} {
		m := openMenu(t, uiModel(5))
		next, cmd := m.Update(k)
		got := next.(model)
		if got.menu != nil || cmd != nil || got.focus != paneContainers || got.infoBox != "" {
			t.Errorf("%v: menu=%v cmd=%v focus=%d", k, got.menu != nil, cmd != nil, got.focus)
		}
		if isQuit(cmd) {
			t.Errorf("%v must close, not quit", k)
		}
	}
	_, cmd := openMenu(t, uiModel(5)).Update(kt(tea.KeyCtrlC))
	if !isQuit(cmd) {
		t.Error("ctrl+c must quit with the menu open")
	}
}

func TestMenuIgnoredWhileConfirmModalIsOpen(t *testing.T) {
	f := &fakeImages{all: sampleImages()}
	m := selectImage(imagesModel(f), sampleImages()[1].Reference)
	m, _ = press(t, m, key("d"))
	if m.confirm == nil {
		t.Fatal("confirm should be open")
	}
	m, cmd := press(t, m, key("?"))
	if m.menu != nil || m.confirm == nil || cmd != nil {
		t.Errorf("? must be ignored under a confirm modal: menu=%v", m.menu != nil)
	}
	v := volumesModel(&fakeVolumes{all: sampleVolumes()})
	v = selectVolume(v, "scratch")
	v, _ = press(t, v, key("d"))
	v, _ = press(t, v, key("?"))
	if v.menu != nil || v.volConfirm == nil {
		t.Error("? must be ignored under the volume confirm modal")
	}
}

// --- rule 2: sections ---

func TestMenuSectionsFollowFocusAndGlobalIsLast(t *testing.T) {
	want := map[string][]string{
		"containers":             {"Containers", "Global"},
		"images":                 {"Images", "Global"},
		"volumes":                {"Volumes", "Global"},
		"networks":               {"Networks", "Global"},
		"details-net":            {"Details", "Global"},
		"details-cont":           {"Details", "Global"},
		"details-image":          {"Details", "Global"},
		"details-vol":            {"Details", "Global"},
		"details-config":         {"Details", "Global"},
		"details-logs-selection": {"Details", "Global"},
	}
	for name, m := range menuModels(t) {
		if name != "details-logs-selection" {
			m.resize(120, 60)
		}
		m = openMenu(t, m)
		if got := strings.Join(menuHeaders(m), ","); got != strings.Join(want[name], ",") {
			t.Errorf("%s: sections %s", name, got)
		}
		out := menuText(m)
		first, last := strings.Index(out, want[name][0]), strings.LastIndex(out, "Global")
		if first < 0 || last < first {
			t.Errorf("%s: sections out of order on screen", name)
		}
	}
}

func TestMenuDetailsContentDependsOnSource(t *testing.T) {
	ms := menuModels(t)
	has := func(m model, shortcut string) bool {
		for _, it := range buildMenuItems(m, "") {
			if !it.header && it.cmd.section == "Details" && it.cmd.keys == shortcut {
				return true
			}
		}
		return false
	}
	if !has(ms["details-cont"], "[") || !has(ms["details-cont"], "]") {
		t.Error("container details must list the tab keys")
	}
	for _, n := range []string{"details-image", "details-vol"} {
		if has(ms[n], "[") || has(ms[n], "]") {
			t.Errorf("%s must not list tab keys", n)
		}
	}
	if !has(ms["details-cont"], "esc") {
		t.Error("esc (back to the list) shows whenever panel 3 has the focus")
	}
	var copied []string
	m := copyModel(&copied)
	m.appendLogs([]string{"hello world"})
	m.focusPane(paneInfo)
	x0, y0 := m.logOrigin()
	m, _ = send(m, click(x0, y0), motion(x0+4, y0))
	if !has(m, "esc") {
		t.Error("esc must be listed while there is a selection")
	}
}

func TestMenuInformationalRowsAreMarkedAndNotExecutable(t *testing.T) {
	m := openMenu(t, runningModel())
	n := 0
	for _, it := range buildMenuItems(m, "") {
		if it.header || it.cmd.executable() {
			continue
		}
		n++
		if it.selectable() {
			t.Errorf("%q must not be selectable", it.cmd.desc)
		}
	}
	if n < 2 {
		t.Errorf("expected informational rows (click, ↑/↓, ?), got %d", n)
	}
	out := menuText(m)
	if !strings.Contains(out, "· Click a row to open it") {
		t.Errorf("informational mark missing:\n%s", out)
	}
}

// --- rule 3: navigation and size ---

func TestMenuViewFillsTerminalAtSeveralSizes(t *testing.T) {
	for name, base := range menuModels(t) {
		for _, sz := range [][2]int{{40, 10}, {80, 24}, {120, 40}, {200, 60}} {
			next, _ := base.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
			m := openMenu(t, next.(model))
			for _, filter := range []string{"", "e", "zzz"} {
				if filter != "" {
					m, _ = press(t, m, key("/"))
					m = typeText(t, m, filter)
				}
				out := m.View()
				if lipgloss.Width(out) != sz[0] || lipgloss.Height(out) != sz[1] {
					t.Errorf("%s %v filter %q: size %dx%d", name, sz, filter, lipgloss.Width(out), lipgloss.Height(out))
				}
				if filter != "" {
					m, _ = press(t, m, kt(tea.KeyEsc))
				}
			}
		}
	}
}

func TestMenuTinyTerminalsDoNotPanic(t *testing.T) {
	for _, sz := range [][2]int{{1, 1}, {3, 2}, {5, 5}, {10, 3}, {20, 6}, {7, 30}} {
		m := runningModel()
		m.width, m.height = sz[0], sz[1]
		m = openMenu(t, m)
		for _, k := range []tea.Msg{kt(tea.KeyDown), kt(tea.KeyPgDown), kt(tea.KeyEnd), kt(tea.KeyUp), key("/"), key("a"), kt(tea.KeyBackspace), kt(tea.KeyEsc)} {
			m, _ = press(t, m, k)
			out := m.View()
			if lipgloss.Width(out) != sz[0] || lipgloss.Height(out) != sz[1] {
				t.Errorf("%v: size %dx%d", sz, lipgloss.Width(out), lipgloss.Height(out))
			}
		}
		m, _ = press(t, m, click(0, 0))
		m, _ = press(t, m, tea.MouseMsg{X: 0, Y: 0, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	}
}

func TestMenuScrollKeepsSelectionVisible(t *testing.T) {
	for _, filter := range []string{"", "e"} {
		m := menuModels(t)["images"]
		m.width, m.height = 40, 10
		m = openMenu(t, m)
		if filter != "" {
			m, _ = press(t, m, key("/"))
			m = typeText(t, m, filter)
			m, _ = press(t, m, kt(tea.KeyEnter))
		}
		total := 0
		for _, it := range buildMenuItems(m, filter) {
			if !it.header && it.selectable() {
				total++
			}
		}
		if total <= 3 {
			t.Fatalf("test needs more rows than fit, got %d", total)
		}
		check := func(step string) {
			t.Helper()
			it := selCmd(t, m)
			found := false
			for _, line := range strings.Split(menuText(m), "\n") {
				if inner := rowInner(line); strings.HasPrefix(inner, it.cmd.keys) && strings.Contains(inner, ansi.Truncate(it.cmd.desc, 6, "")) {
					found = true
				}
			}
			if !found {
				t.Fatalf("filter %q %s: selected %q %q not visible:\n%s", filter, step, it.cmd.keys, it.cmd.desc, menuText(m))
			}
		}
		check("start")
		for i := 0; i < 30; i++ {
			m, _ = press(t, m, kt(tea.KeyDown))
			check(fmt.Sprintf("down %d", i))
		}
		for i := 0; i < 30; i++ {
			m, _ = press(t, m, kt(tea.KeyUp))
			check(fmt.Sprintf("up %d", i))
		}
		m, _ = press(t, m, kt(tea.KeyEnd))
		check("end")
		m, _ = press(t, m, kt(tea.KeyHome))
		check("home")
		m, _ = press(t, m, kt(tea.KeyPgDown))
		check("pgdown")
		if out := menuText(m); lipgloss.Height(out) != 10 || lipgloss.Width(out) != 40 {
			t.Errorf("size %dx%d", lipgloss.Width(out), lipgloss.Height(out))
		}
	}
}

func TestMenuCursorSkipsHeadersAndInfoAndClampsAtEnds(t *testing.T) {
	m := menuModels(t)["containers"]
	m.resize(120, 60)
	m = openMenu(t, m)
	var seq []string
	record := func() {
		it := selCmd(t, m)
		if it.header || !it.selectable() || !it.cmd.executable() {
			t.Fatalf("cursor on a non selectable row: %+v", it)
		}
		seq = append(seq, it.cmd.keys+" "+it.cmd.desc)
	}
	m, _ = press(t, m, kt(tea.KeyHome))
	record()
	if !strings.HasPrefix(seq[0], "enter ") {
		t.Errorf("first row = %q", seq[0])
	}
	for i := 0; i < 40; i++ {
		m, _ = press(t, m, kt(tea.KeyDown))
		record()
	}
	last := seq[len(seq)-1]
	m, _ = press(t, m, kt(tea.KeyDown))
	if it := selCmd(t, m); it.cmd.keys+" "+it.cmd.desc != last {
		t.Error("down at the end must clamp (no wrap)")
	}
	if !strings.HasPrefix(last, "q, ctrl+c ") {
		t.Errorf("last selectable = %q, want Quit", last)
	}
	m, _ = press(t, m, kt(tea.KeyHome))
	m, _ = press(t, m, kt(tea.KeyUp))
	if it := selCmd(t, m); it.cmd.keys != "enter" {
		t.Error("up at the start must clamp (no wrap)")
	}
	m, _ = press(t, m, key("j"))
	a := selCmd(t, m).cmd.keys
	m, _ = press(t, m, kt(tea.KeyDown))
	m, _ = press(t, m, key("k"))
	if selCmd(t, m).cmd.keys != a {
		t.Error("j/down then k must come back")
	}
	m, _ = press(t, m, key("G"))
	if it := selCmd(t, m); it.cmd.keys+" "+it.cmd.desc != last {
		t.Error("G goes to the last row")
	}
	m, _ = press(t, m, key("g"))
	if selCmd(t, m).cmd.keys != "enter" {
		t.Error("g goes to the first row")
	}
	m, _ = press(t, m, kt(tea.KeyPgDown))
	if selCmd(t, m).cmd.keys == "enter" {
		t.Error("pgdown must move")
	}
	m, _ = press(t, m, kt(tea.KeyPgUp))
	m, _ = press(t, m, kt(tea.KeyPgUp))
	if selCmd(t, m).cmd.keys != "enter" {
		t.Error("pgup must clamp at the start")
	}
}

func TestMenuFooterShowsPositionAndHints(t *testing.T) {
	m := menuModels(t)["containers"]
	m.resize(120, 60)
	m = openMenu(t, m)
	total := 0
	for _, it := range buildMenuItems(m, "") {
		if !it.header && it.selectable() {
			total++
		}
	}
	out := menuText(m)
	if !strings.Contains(out, fmt.Sprintf("1 of %d", total)) {
		t.Errorf("footer lacks 1 of %d:\n%s", total, out)
	}
	if !strings.Contains(out, "enter: execute  /: filter  esc: close") {
		t.Errorf("hints missing:\n%s", out)
	}
	m, _ = press(t, m, kt(tea.KeyDown))
	m, _ = press(t, m, kt(tea.KeyDown))
	if !strings.Contains(menuText(m), fmt.Sprintf("3 of %d", total)) {
		t.Error("footer must follow the cursor")
	}
}

func TestMenuSelectedRowIsHighlighted(t *testing.T) {
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.ANSI256)
	defer lipgloss.SetColorProfile(prev)
	m := menuModels(t)["containers"]
	m.resize(120, 60)
	m = openMenu(t, m)
	n := 0
	for _, line := range strings.Split(m.View(), "\n") {
		if strings.Contains(line, "48;5;57") {
			n++
			if !strings.Contains(ansi.Strip(line), "Load details of the selection") {
				t.Errorf("highlight on the wrong row: %q", ansi.Strip(line))
			}
		}
	}
	if n != 1 {
		t.Errorf("exactly one highlighted row expected, got %d", n)
	}
}

// --- pure helpers ---

func TestMenuMoveIsPureAndSkipsUnselectable(t *testing.T) {
	sel := menuItem{cmd: command{keys: "a", msg: key("a").(tea.KeyMsg)}, enabled: true}
	items := []menuItem{{header: true, label: "S"}, sel, {cmd: command{keys: "i"}}, sel, {header: true, label: "T"}, sel}
	for _, c := range []struct{ from, delta, want int }{
		{1, 1, 3}, {3, 1, 5}, {5, 1, 5}, {1, -1, 1}, {1, 99, 5}, {5, -99, 1},
	} {
		if got := menuMove(items, c.from, c.delta); got != c.want {
			t.Errorf("menuMove(%d, %d) = %d, want %d", c.from, c.delta, got, c.want)
		}
	}
	if got := menuMove(nil, 0, 1); got != -1 && got != 0 {
		t.Errorf("empty: %d", got)
	}
}

func TestMenuWindowKeepsCursorInside(t *testing.T) {
	cases := []struct{ off, cur, total, h, want int }{
		{0, 0, 20, 5, 0},
		{0, 4, 20, 5, 0},
		{0, 5, 20, 5, 1},
		{10, 3, 20, 5, 3},
		{0, 19, 20, 5, 15},
		{15, 19, 20, 5, 15},
		{9, 2, 4, 5, 0},
		{0, 0, 0, 5, 0},
		{3, 3, 20, 0, 3},
	}
	for _, c := range cases {
		if got := menuWindow(c.off, c.cur, c.total, c.h); got != c.want {
			t.Errorf("menuWindow%+v = %d", c, got)
		}
	}
}

// --- rule 4: execute ---

func TestMenuEnterOnDeleteImageOpensConfirm(t *testing.T) {
	f := &fakeImages{all: sampleImages()}
	m := selectImage(imagesModel(f), sampleImages()[1].Reference)
	m = openMenu(t, m)
	m = goTo(t, m, "d", "Delete selected dangling image")
	next, cmd := m.Update(kt(tea.KeyEnter))
	got := next.(model)
	if got.menu != nil || got.confirm == nil || got.focus != paneImages {
		t.Fatalf("menu=%v confirm=%v focus=%d", got.menu != nil, got.confirm != nil, got.focus)
	}
	if len(got.confirm.refs) != 1 || got.confirm.refs[0] != sampleImages()[1].Reference {
		t.Errorf("refs = %v", got.confirm.refs)
	}
	if cmd != nil || len(f.deletedRefs()) != 0 {
		t.Error("nothing runs before the user confirms")
	}
	direct, _ := selectImage(imagesModel(&fakeImages{all: sampleImages()}), sampleImages()[1].Reference).Update(key("d"))
	if !reflect.DeepEqual(direct.(model).confirm, got.confirm) {
		t.Error("menu and key must give the same confirm state")
	}
}

func TestMenuEnterOnSpaceCollapsesGroupAndKeepsFocus(t *testing.T) {
	m := openMenu(t, selectNamed(menuModels(t)["containers"], "valkey"))
	m = goTo(t, m, "space", "Collapse")
	m, _ = press(t, m, kt(tea.KeyEnter))
	if m.menu != nil || !m.collapsed["deploy"] || m.focus != paneContainers {
		t.Errorf("menu=%v collapsed=%v focus=%d", m.menu != nil, m.collapsed, m.focus)
	}
	if got := strings.Join(rowTitles(m), "|"); !strings.HasPrefix(got, "▸ deploy|") {
		t.Errorf("rows = %s", got)
	}
}

func TestMenuEnterOnNextTabSwitchesViewAndChainsCommand(t *testing.T) {
	fv := &fakeVolumes{all: sampleVolumes()}
	m := imagesModel(&fakeImages{all: sampleImages()})
	m.listVolumes = fv.list
	m.volumeTable = volumesModel(fv).volumeTable
	m = openMenu(t, m)
	m = goTo(t, m, "]", "Next tab")
	next, cmd := m.Update(kt(tea.KeyEnter))
	m = next.(model)
	if m.menu != nil || !isVolumes(m) || m.focus != paneImages || cmd == nil {
		t.Fatalf("menu=%v volumes=%v focus=%d cmd=%v", m.menu != nil, isVolumes(m), m.focus, cmd != nil)
	}
	m = feedVol(m, cmd)
	if len(m.volumes) != 4 || fv.listCalls == 0 {
		t.Errorf("the async list must run: volumes=%d calls=%d", len(m.volumes), fv.listCalls)
	}
}

func TestMenuHasNoVRowAndListsTabRowsInTheRightContexts(t *testing.T) {
	ms := menuModels(t)
	has := func(m model, section, keys string) bool {
		for _, it := range buildMenuItems(m, "") {
			if !it.header && it.cmd.section == section && it.cmd.keys == keys {
				return true
			}
		}
		return false
	}
	for name, m := range ms {
		for _, it := range buildMenuItems(m, "") {
			if !it.header && it.cmd.keys == "v" {
				t.Errorf("%s: menu still has a v row", name)
			}
		}
	}
	for name, sec := range map[string]string{"images": "Images", "volumes": "Volumes", "networks": "Networks"} {
		for _, k := range []string{"[", "]", "click tab"} {
			if !has(ms[name], sec, k) {
				t.Errorf("%s lacks %q", name, k)
			}
		}
	}
	for _, k := range []string{"[", "]"} {
		if !has(ms["details-cont"], "Details", k) {
			t.Errorf("container details lack %q", k)
		}
		for _, n := range []string{"details-image", "details-vol", "details-net"} {
			if has(ms[n], "Details", k) {
				t.Errorf("%s must not list %q", n, k)
			}
		}
		if has(ms["containers"], "Containers", k) {
			t.Errorf("pane 1 has no tabs: it must not list %q", k)
		}
	}
	for _, n := range []string{"containers", "details-cont"} {
		if has(ms[n], "Images", "[") || has(ms[n], "Volumes", "]") {
			t.Errorf("%s shows pane 2 tab rows", n)
		}
	}
}

func TestMenuClickTabRowIsInformational(t *testing.T) {
	for _, sec := range []string{"Images", "Volumes", "Networks"} {
		found := false
		for _, c := range commands {
			if c.section == sec && c.keys == "click tab" {
				found = true
				if c.executable() || !strings.Contains(c.desc, "Click a tab to switch") {
					t.Errorf("%s: %+v", sec, c)
				}
			}
		}
		if !found {
			t.Errorf("%s lacks the click-a-tab row", sec)
		}
	}
}

func TestMenuExecuteKeepsLogStreamInSync(t *testing.T) {
	f := newFakeFollow()
	m := logsModel(f)
	m.containerTab = containerInfoTab
	m = selectNamed(m, "valkey")
	m = openMenu(t, m)
	m = goTo(t, m, "[ / ]", "Prev / next")
	next, cmd := m.Update(kt(tea.KeyEnter))
	m = next.(model)
	if m.containerTab != containerLogsTab || m.menu != nil {
		t.Fatalf("tab=%s menu=%v", m.containerTab, m.menu != nil)
	}
	runCmd(cmd, 50*time.Millisecond)
	waitFor(t, "logs stream opened by the executed key", func() bool { return f.openCount() == 1 })
	m.stopLogs()
}

func TestMenuExecuteQuitStopsLogs(t *testing.T) {
	f := newFakeFollow()
	m := logsModel(f)
	m = selectNamed(m, "valkey")
	runCmd(m.syncLogs(), 20*time.Millisecond)
	waitFor(t, "open", func() bool { return f.openCount() == 1 })
	m = openMenu(t, m)
	m = goTo(t, m, "q, ctrl+c", "Quit")
	_, cmd := m.Update(kt(tea.KeyEnter))
	if !isQuit(cmd) {
		t.Error("executing Quit must quit")
	}
	waitFor(t, "cancel on quit", func() bool { return f.cancelCount() == 1 })
}

// --- rule 5: disabled ---

func TestCommandStateIsPureAndGivesReasons(t *testing.T) {
	find := func(m model, shortcut, desc string) command {
		for _, c := range commands {
			if c.keys == shortcut && strings.HasPrefix(c.desc, desc) && (c.when == nil || c.when(m)) {
				return c
			}
		}
		t.Fatalf("no command %q %q for this context", shortcut, desc)
		return command{}
	}
	fi := &fakeImages{all: sampleImages()}
	img := imagesModel(fi)
	img.setContainers([]container.Container{{ID: "used", Name: "used", Image: sampleImages()[3].Reference, State: "running"}})
	empty := imagesModel(&fakeImages{all: []image.Image{sampleImages()[0], sampleImages()[2]}})
	fv := &fakeVolumes{all: sampleVolumes()}
	vol := selectVolume(volumesModel(fv), "pgdata")
	noCont := newTestModel()
	noCont.setContainers(nil)
	run := runningModel()

	cases := []struct {
		name    string
		m       model
		cmd     command
		enabled bool
		reason  string
	}{
		{"start none", noCont, find(noCont, "u", "Start"), false, "No container selected"},
		{"start ok", run, find(run, "u", "Start"), true, ""},
		{"d tagged", selectImage(img, sampleImages()[0].Reference), find(img, "d", "Delete selected"), false, "Only dangling images can be deleted"},
		{"d dangling ok", selectImage(img, sampleImages()[1].Reference), find(img, "d", "Delete selected"), true, ""},
		{"d in use", selectImage(img, sampleImages()[3].Reference), find(img, "d", "Delete selected"), false, "In use by used"},
		{"p none", empty, find(empty, "p", "Delete all"), false, "No dangling images"},
		{"p ok", img, find(img, "p", "Delete all"), true, ""},
		{"vol d in use", vol, find(vol, "d", "Delete marked"), false, "pgdata is in use by db"},
		{"vol d ok", selectVolume(vol, "scratch"), find(vol, "d", "Delete marked"), true, ""},
		{"quit", run, find(run, "q, ctrl+c", "Quit"), true, ""},
	}
	for _, c := range cases {
		info, conf, vconf := c.m.infoBox, c.m.confirm, c.m.volConfirm
		en, reason := c.m.commandState(c.cmd)
		if en != c.enabled || reason != c.reason {
			t.Errorf("%s: got (%v, %q), want (%v, %q)", c.name, en, reason, c.enabled, c.reason)
		}
		if c.m.infoBox != info || c.m.confirm != conf || c.m.volConfirm != vconf || len(fi.deletedRefs()) != 0 || len(fv.calls()) != 0 {
			t.Errorf("%s: commandState had side effects", c.name)
		}
	}
}

func TestMenuDisabledCommandShowsReasonAndKeepsMenuOpen(t *testing.T) {
	fi := &fakeImages{all: sampleImages()}
	m := selectImage(imagesModel(fi), sampleImages()[0].Reference) // tagged: not deletable
	m = openMenu(t, m)
	m = goTo(t, m, "d", "Delete selected dangling image")
	next, cmd := m.Update(kt(tea.KeyEnter))
	got := next.(model)
	if got.menu == nil || got.confirm != nil || cmd != nil || got.infoBox != m.infoBox || got.source != m.source {
		t.Fatalf("a disabled command must do nothing: menu=%v confirm=%v info=%q", got.menu != nil, got.confirm != nil, got.infoBox)
	}
	if out := menuText(got); !strings.Contains(out, "Only dangling images can be deleted") {
		t.Errorf("reason not shown:\n%s", out)
	}
	if len(fi.deletedRefs()) != 0 {
		t.Error("no CLI call")
	}
	got, _ = press(t, got, kt(tea.KeyDown))
	if strings.Contains(menuText(got), "Only dangling images can be deleted") {
		t.Error("the reason must go when the cursor moves")
	}
}

func TestMenuDisabledOnVolumeInUseAndNoContainer(t *testing.T) {
	fv := &fakeVolumes{all: sampleVolumes()}
	m := selectVolume(volumesModel(fv), "pgdata")
	m = goTo(t, openMenu(t, m), "d", "Delete marked")
	m, _ = press(t, m, kt(tea.KeyEnter))
	if m.menu == nil || m.volConfirm != nil || !strings.Contains(menuText(m), "pgdata is in use by db") || len(fv.calls()) != 0 {
		t.Error("in-use volume: reason, no modal, no call")
	}
	n := newTestModel()
	n.setContainers(nil)
	n = goTo(t, openMenu(t, n), "u", "Start")
	n, cmd := press(t, n, kt(tea.KeyEnter))
	// the reconciliation after the keypress shows the empty selection in the details
	if n.menu == nil || cmd != nil || !strings.Contains(menuText(n), "No container selected") || n.infoBox != "No container selected" {
		t.Errorf("no container: menu=%v info=%q", n.menu != nil, n.infoBox)
	}
}

// --- rule 6: filter ---

func typeText(t *testing.T, m model, s string) model {
	t.Helper()
	for _, r := range s {
		if r == ' ' {
			m, _ = press(t, m, tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
			continue
		}
		m, _ = press(t, m, key(string(r)))
	}
	return m
}

func matchCount(m model, filter string) (rows int, headers []string) {
	for _, it := range buildMenuItems(m, filter) {
		if it.header {
			headers = append(headers, it.label)
		} else {
			rows++
		}
	}
	return
}

func TestMenuFilterTypesEveryRuneAndNarrowsLive(t *testing.T) {
	m := menuModels(t)["containers"]
	m.resize(120, 60)
	m = openMenu(t, m)
	all, _ := matchCount(m, "")
	m, _ = press(t, m, key("/"))
	if !strings.Contains(menuText(m), "Filter: █") {
		t.Errorf("filter prompt missing:\n%s", menuText(m))
	}
	m = typeText(t, m, "q")
	if m.menu == nil || !strings.Contains(menuText(m), "Filter: q█") {
		t.Fatalf("q must be typed:\n%s", menuText(m))
	}
	rows, _ := matchCount(m, "q")
	if rows == 0 || rows >= all {
		t.Errorf("q narrows %d -> %d", all, rows)
	}
	for _, it := range buildMenuItems(m, "q") {
		if it.header {
			continue
		}
		if hay := strings.ToLower(it.cmd.keys + " " + it.cmd.desc + " " + it.cmd.section); !strings.Contains(hay, "q") {
			t.Errorf("%q does not match q", hay)
		}
	}
	m = typeText(t, m, "uit")
	out := menuText(m)
	if !strings.Contains(out, "Filter: quit█") || !strings.Contains(out, "Quit") || strings.Contains(out, "Next panel") {
		t.Errorf("quit filter:\n%s", out)
	}
	if _, hs := matchCount(m, "quit"); strings.Join(hs, ",") != "Global" {
		t.Errorf("headers = %v", hs)
	}
	if it := selCmd(t, m); it.cmd.keys != "q, ctrl+c" {
		t.Errorf("cursor not on the first match: %q", it.cmd.keys)
	}
	m = typeText(t, m, " jk/")
	if !strings.Contains(menuText(m), "Filter: quit jk/█") {
		t.Errorf("j k / space must be text:\n%s", menuText(m))
	}
	for i := 0; i < 5; i++ {
		m, _ = press(t, m, kt(tea.KeyBackspace))
	}
	if !strings.Contains(menuText(m), "Filter: qui█") {
		t.Errorf("backspace:\n%s", menuText(m))
	}
	if rows, _ := matchCount(m, "qui"); rows == 0 {
		t.Error("still matches")
	}
}

func TestMenuFilterIsCaseInsensitiveOverKeyDescAndSection(t *testing.T) {
	m := menuModels(t)["containers"]
	m.resize(120, 60)
	m = openMenu(t, m)
	if rows, hs := matchCount(m, "GLOBAL"); rows < 5 || strings.Join(hs, ",") != "Global" {
		t.Errorf("section match: rows=%d headers=%v", rows, hs)
	}
	if rows, _ := matchCount(m, "SHIFT+TAB"); rows != 1 {
		t.Errorf("key match: %d", rows)
	}
	if rows, _ := matchCount(m, "restart cont"); rows != 1 {
		t.Errorf("desc match: %d", rows)
	}
}

func TestMenuFilterNoMatchShowsDimmedLine(t *testing.T) {
	m := openMenu(t, runningModel())
	m, _ = press(t, m, key("/"))
	m = typeText(t, m, "zzzz")
	out := menuText(m)
	if !strings.Contains(out, "No matching commands") || strings.Contains(out, "Global") {
		t.Errorf("no-match view:\n%s", out)
	}
	if _, ok := m.menuSelected(); ok {
		t.Error("nothing is selectable")
	}
	m, _ = press(t, m, kt(tea.KeyEnter))
	if m.menu == nil {
		t.Fatal("enter keeps the menu")
	}
	m, cmd := press(t, m, kt(tea.KeyEnter))
	if cmd != nil || m.menu == nil || !strings.Contains(menuText(m), "No matching commands") {
		t.Error("enter on no match must do nothing")
	}
}

func TestMenuFilterEnterKeepsItAndEscClearsThenCloses(t *testing.T) {
	m := openMenu(t, runningModel())
	m, _ = press(t, m, key("/"))
	m = typeText(t, m, "tab")
	m, cmd := press(t, m, kt(tea.KeyEnter))
	if cmd != nil || m.menu == nil || m.menu.filtering || m.menu.filter != "tab" {
		t.Fatalf("enter validates: %+v", m.menu)
	}
	if out := menuText(m); !strings.Contains(out, "Filter: tab (esc to clear)") {
		t.Errorf("hint missing:\n%s", out)
	}
	m, _ = press(t, m, key("j"))
	if m.menu == nil || m.menu.filter != "tab" {
		t.Error("j must navigate, not type")
	}
	m, _ = press(t, m, kt(tea.KeyEsc))
	if m.menu == nil || m.menu.filter != "" || m.menu.filtering {
		t.Fatalf("first esc clears: %+v", m.menu)
	}
	if rows, _ := matchCount(m, ""); rows < 10 {
		t.Error("full list back")
	}
	m, _ = press(t, m, kt(tea.KeyEsc))
	if m.menu != nil {
		t.Error("second esc closes")
	}
	m = openMenu(t, runningModel())
	m, _ = press(t, m, key("/"))
	m = typeText(t, m, "abc")
	m, _ = press(t, m, kt(tea.KeyEsc))
	if m.menu == nil || m.menu.filter != "" || m.menu.filtering {
		t.Errorf("esc in filter mode clears: %+v", m.menu)
	}
	m = openMenu(t, runningModel())
	m, _ = press(t, m, key("/"))
	m = typeText(t, m, "tab")
	m, _ = press(t, m, kt(tea.KeyEnter))
	m, _ = press(t, m, key("q"))
	if m.menu != nil {
		t.Error("q closes in navigation mode")
	}
}

func TestMenuFilteredEnterExecutesTheMatch(t *testing.T) {
	m := openMenu(t, runningModel())
	m, _ = press(t, m, key("/"))
	m = typeText(t, m, "next panel")
	m, _ = press(t, m, kt(tea.KeyEnter))
	m, _ = press(t, m, kt(tea.KeyEnter))
	if m.menu != nil || m.focus != paneImages {
		t.Errorf("menu=%v focus=%d", m.menu != nil, m.focus)
	}
}

func TestMenuCtrlCQuitsWhileFiltering(t *testing.T) {
	m := openMenu(t, runningModel())
	m, _ = press(t, m, key("/"))
	m = typeText(t, m, "x")
	_, cmd := m.Update(kt(tea.KeyCtrlC))
	if !isQuit(cmd) {
		t.Error("ctrl+c must quit while filtering")
	}
}

// --- rule 8: mouse ---

func TestMenuClickOnRowExecutes(t *testing.T) {
	f := &fakeImages{all: sampleImages()}
	m := selectImage(imagesModel(f), sampleImages()[1].Reference)
	m = openMenu(t, m)
	x, y := menuPos(t, m, "d ", "Delete selected")
	got, _ := press(t, m, click(x, y))
	if got.menu != nil || got.confirm == nil || got.focus != paneImages {
		t.Errorf("click must execute: menu=%v confirm=%v focus=%d", got.menu != nil, got.confirm != nil, got.focus)
	}
}

func TestMenuClickOnDisabledRowShowsReasonAndStays(t *testing.T) {
	m := selectImage(imagesModel(&fakeImages{all: sampleImages()}), sampleImages()[0].Reference)
	m = openMenu(t, m)
	x, y := menuPos(t, m, "d ", "Delete selected")
	got, cmd := press(t, m, click(x, y))
	if got.menu == nil || got.confirm != nil || cmd != nil || !strings.Contains(menuText(got), "Only dangling images can be deleted") {
		t.Error("disabled click: reason, stays open")
	}
}

func TestMenuClickOnHeaderInfoRowAndTitleDoNothing(t *testing.T) {
	m := openMenu(t, runningModel())
	for name, row := range map[string][2]string{
		"header": {"Containers", ""},
		"info":   {"click", "Click a row"},
		"title":  {"Keybindings", ""},
	} {
		x, y := menuPos(t, m, row[0], row[1])
		got, cmd := press(t, m, click(x+1, y))
		if got.menu == nil || cmd != nil || got.focus != m.focus || got.infoBox != m.infoBox || got.source != m.source {
			t.Errorf("%s click must do nothing", name)
		}
	}
}

func TestMenuClickOutsideCloses(t *testing.T) {
	m := openMenu(t, runningModel())
	got, cmd := press(t, m, click(0, 0))
	if got.menu != nil || cmd != nil || got.focus != paneContainers || got.source != m.source || got.infoBox != m.infoBox {
		t.Error("click outside closes without touching the panels")
	}
}

func TestMenuWheelMovesSelection(t *testing.T) {
	m := openMenu(t, runningModel())
	first := selCmd(t, m).cmd.keys
	wheel := func(b tea.MouseButton) tea.Msg {
		return tea.MouseMsg{X: 60, Y: 20, Button: b, Action: tea.MouseActionPress}
	}
	m, _ = press(t, m, wheel(tea.MouseButtonWheelDown))
	if selCmd(t, m).cmd.keys == first {
		t.Error("wheel down must move")
	}
	m, _ = press(t, m, wheel(tea.MouseButtonWheelUp))
	if selCmd(t, m).cmd.keys != first {
		t.Error("wheel up must come back")
	}
	if m.menu == nil || m.focus != paneContainers {
		t.Error("wheel keeps the menu and the focus")
	}
}

func TestMenuMotionAndReleaseAreIgnored(t *testing.T) {
	m := openMenu(t, runningModel())
	for _, a := range []tea.MouseAction{tea.MouseActionMotion, tea.MouseActionRelease} {
		got, cmd := press(t, m, tea.MouseMsg{X: 0, Y: 0, Button: tea.MouseButtonLeft, Action: a})
		if got.menu == nil || cmd != nil {
			t.Errorf("action %v must be ignored", a)
		}
	}
}

// --- rule 9 ---

func TestTabBarShowsKeysHint(t *testing.T) {
	out := ansi.Strip(uiModel(3).View())
	if !strings.Contains(out, "? keys") || strings.Contains(out, "? help") {
		t.Errorf("tab bar:\n%s", out)
	}
}

// --- consistency guard (rule 7) ---

// effectCase prepares a model where the command is enabled and says what must
// be observable after its key goes through the real Update.
type effectCase struct {
	model func(t *testing.T) model
	check func(t *testing.T, before, after model, cmd tea.Cmd)
}

func checkPending(state string) func(*testing.T, model, model, tea.Cmd) {
	return func(t *testing.T, b, a model, cmd tea.Cmd) {
		if a.pending["valkey.deploy"] != state || cmd == nil {
			t.Errorf("pending=%v cmd=%v", a.pending, cmd != nil)
		}
	}
}

func effectCases() map[string]effectCase {
	img := func(*testing.T) model {
		return selectImage(imagesModel(&fakeImages{all: sampleImages()}), sampleImages()[1].Reference)
	}
	vol := func(*testing.T) model {
		return selectVolume(volumesModel(&fakeVolumes{all: sampleVolumes()}), "scratch")
	}
	run := func(*testing.T) model { m := runningModel(); m.getContainer = fakeContainerDetails; return m }
	details := func(*testing.T) model {
		m := run(nil)
		m.infoBox = "before"
		m.focusPane(paneInfo)
		return m
	}
	tabChanged := func(t *testing.T, b, a model, _ tea.Cmd) {
		if a.containerTab == b.containerTab {
			t.Error("tab must change")
		}
	}
	net := func(*testing.T) model {
		return selectNetwork(networksModel(&fakeNetworks{all: sampleNetworks()}), "platform")
	}
	toVolumes := func(t *testing.T, b, a model, cmd tea.Cmd) {
		if !isVolumes(a) || cmd == nil || a.focus != paneImages || !a.volumeTable.Focused() {
			t.Error("view must switch to volumes and list them")
		}
	}
	toImages := func(t *testing.T, b, a model, cmd tea.Cmd) {
		if a.pane2 != tabImages || a.focus != paneImages || !a.imageTable.Focused() || cmd != nil {
			t.Error("must go to images")
		}
	}
	toNetworks := func(t *testing.T, b, a model, cmd tea.Cmd) {
		if a.pane2 != tabNetworks || cmd == nil || a.focus != paneImages || !a.networkTable.Focused() {
			t.Error("view must switch to networks and list them")
		}
	}
	return map[string]effectCase{
		"Containers|enter": {run, func(t *testing.T, b, a model, _ tea.Cmd) {
			if a.focus != paneInfo || a.source != paneContainers {
				t.Errorf("focus=%d", a.focus)
			}
		}},
		"Containers|space": {run, func(t *testing.T, b, a model, _ tea.Cmd) {
			if !a.collapsed["deploy"] {
				t.Error("group must collapse")
			}
		}},
		"Containers|u": {run, checkPending("starting")},
		"Containers|s": {run, checkPending("stopping")},
		"Containers|r": {run, checkPending("restarting")},
		"Containers|[ / ]": {run, func(t *testing.T, b, a model, _ tea.Cmd) {
			if a.containerTab == b.containerTab || a.source != paneContainers || a.focus != paneContainers {
				t.Errorf("] from pane 1 must advance the container tab only (tab=%s focus=%d)", a.containerTab, a.focus)
			}
		}},
		"Images|enter": {img, func(t *testing.T, b, a model, _ tea.Cmd) {
			if a.source != paneImages || a.infoBox == "" {
				t.Errorf("source=%d info=%q", a.source, a.infoBox)
			}
		}},
		"Images|d": {img, func(t *testing.T, b, a model, _ tea.Cmd) {
			if a.confirm == nil {
				t.Error("confirm must open")
			}
		}},
		"Images|p": {img, func(t *testing.T, b, a model, _ tea.Cmd) {
			if a.confirm == nil || len(a.confirm.refs) != 2 {
				t.Error("confirm must open for both dangling images")
			}
		}},
		"Images|[": {img, toNetworks},
		"Images|]": {img, toVolumes},
		"Volumes|enter": {vol, func(t *testing.T, b, a model, _ tea.Cmd) {
			if a.source != paneVolumes || !strings.Contains(a.infoBox, "scratch") {
				t.Errorf("source=%d info=%q", a.source, a.infoBox)
			}
		}},
		"Volumes|space": {vol, func(t *testing.T, b, a model, _ tea.Cmd) {
			if !a.marked["scratch"] {
				t.Error("volume must be marked")
			}
		}},
		"Volumes|d": {vol, func(t *testing.T, b, a model, _ tea.Cmd) {
			if a.volConfirm == nil {
				t.Error("volume confirm must open")
			}
		}},
		"Volumes|[": {vol, toImages},
		"Volumes|]": {vol, toNetworks},
		"Networks|enter": {net, func(t *testing.T, b, a model, _ tea.Cmd) {
			if a.source != paneNetworks || !strings.Contains(a.infoBox, "Name: platform") {
				t.Errorf("source=%d info=%q", a.source, a.infoBox)
			}
		}},
		"Networks|[": {net, toVolumes},
		"Networks|]": {net, toImages},
		"Details|[":  {details, tabChanged},
		"Details|]":  {details, tabChanged},
		"Details|enter": {details, func(t *testing.T, b, a model, cmd tea.Cmd) {
			a = settle(a, cmd) // the reload is a command
			if a.infoBox == "before" || !strings.Contains(a.infoBox, "valkey") {
				t.Errorf("tab must reload: %q", a.infoBox)
			}
		}},
		"Details|esc": {func(t *testing.T) model {
			m := run(nil)
			m.focusPane(paneInfo)
			return m
		}, func(t *testing.T, b, a model, _ tea.Cmd) {
			if a.focus != paneContainers || !a.containersTable.Focused() {
				t.Errorf("esc must return to the containers list (focus=%d)", a.focus)
			}
		}},
		"Global|1 2 3 / 0": {run, func(t *testing.T, b, a model, _ tea.Cmd) {
			if a.focus != paneImages || !a.imageTable.Focused() {
				t.Errorf("2 must focus panel 2 (focus=%d)", a.focus)
			}
		}},
		"Global|h": {run, func(t *testing.T, b, a model, _ tea.Cmd) {
			if a.focus != paneInfo {
				t.Errorf("h from panel 1 wraps to panel 3 (focus=%d)", a.focus)
			}
		}},
		"Global|l": {run, func(t *testing.T, b, a model, _ tea.Cmd) {
			if a.focus != paneImages {
				t.Errorf("l from panel 1 goes to panel 2 (focus=%d)", a.focus)
			}
		}},
		"Global|tab": {run, func(t *testing.T, b, a model, _ tea.Cmd) {
			if a.focus != paneImages {
				t.Errorf("focus=%d", a.focus)
			}
		}},
		"Global|shift+tab": {run, func(t *testing.T, b, a model, _ tea.Cmd) {
			if a.focus != paneInfo {
				t.Errorf("focus=%d", a.focus)
			}
		}},
		"Global|q, ctrl+c": {run, func(t *testing.T, b, a model, cmd tea.Cmd) {
			if !isQuit(cmd) {
				t.Error("must quit")
			}
		}},
	}
}

// TestRegistryMatchesRealKeyDispatch guards against drift: every executable
// command, enabled in its context, must do something observable when its key
// goes through the real Update, and be listed (enabled) in that context.
func TestRegistryMatchesRealKeyDispatch(t *testing.T) {
	cases := effectCases()
	used := map[string]bool{}
	for _, c := range commands {
		if !c.executable() {
			continue
		}
		id := c.section + "|" + c.keys
		ec, ok := cases[id]
		if !ok {
			t.Errorf("executable command %q has no effect case: add one to effectCases", id)
			continue
		}
		used[id] = true
		t.Run(id, func(t *testing.T) {
			m := ec.model(t)
			found := false
			for _, it := range buildMenuItems(m, "") {
				if !it.header && it.cmd.section == c.section && it.cmd.keys == c.keys {
					found = true
					if !it.enabled {
						t.Errorf("not enabled in its context: %s", it.reason)
					}
				}
			}
			if !found {
				t.Fatalf("not listed in the menu of its context")
			}
			if en, reason := m.commandState(c); !en {
				t.Fatalf("test context must enable the command: %s", reason)
			}
			next, cmd := m.Update(c.msg)
			ec.check(t, m, next.(model), cmd)
		})
	}
	for id := range cases {
		if !used[id] {
			t.Errorf("effect case %q matches no executable command", id)
		}
	}
}

func TestRegistryEntriesAreWellFormed(t *testing.T) {
	for _, c := range commands {
		if c.executable() && c.msg.String() == "" {
			t.Errorf("%q %q: executable with an empty key", c.keys, c.desc)
		}
		if !c.executable() && len(c.msg.Runes) > 0 {
			t.Errorf("%q %q: informational with a key", c.keys, c.desc)
		}
		if c.section == "" || c.desc == "" || c.keys == "" {
			t.Errorf("incomplete command %+v", c)
		}
	}
}

// --- pane 2 tabs drawn in the top border ---

func withANSI256(t *testing.T) {
	t.Helper()
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.ANSI256)
	t.Cleanup(func() { lipgloss.SetColorProfile(prev) })
}

func TestBorderTabsLineHasExactWidthAndNeverPanics(t *testing.T) {
	tabSets := [][]string{{"Images", "Volumes"}, {"A"}, {"Images", "Volumes", "Networks"}, nil, {"日本語", "ボリューム"}}
	for _, tabs := range tabSets {
		for w := 1; w <= 80; w++ {
			for active := -1; active <= len(tabs); active++ {
				for _, focused := range []bool{true, false} {
					line := borderTabsLine(w, tabs, active, focused)
					if got := lipgloss.Width(line); got != w {
						t.Fatalf("tabs=%v w=%d active=%d focused=%v: width %d: %q", tabs, w, active, focused, got, ansi.Strip(line))
					}
					if strings.Contains(line, "\n") {
						t.Fatalf("w=%d: multi-line", w)
					}
				}
			}
		}
	}
	if got := borderTabsLine(0, []string{"A"}, 0, true); got != "" {
		t.Errorf("width 0 = %q", got)
	}
}

func TestBorderTabsLineGlyphsCornersAndLabels(t *testing.T) {
	tabs := []string{"Images", "Volumes"}
	th := ansi.Strip(borderTabsLine(30, tabs, 0, true))
	if want := "┏━Images━Volumes━━━━━━━━━━━━━┓"; th != want {
		t.Errorf("focused = %q, want %q", th, want)
	}
	tn := ansi.Strip(borderTabsLine(30, tabs, 1, false))
	if want := "┌─Images─Volumes─────────────┐"; tn != want {
		t.Errorf("unfocused = %q, want %q", tn, want)
	}
	// tiny widths: corners stay, labels are cut or dropped
	if got := ansi.Strip(borderTabsLine(2, tabs, 0, true)); got != "┏┓" {
		t.Errorf("w=2 = %q", got)
	}
	if got := ansi.Strip(borderTabsLine(1, tabs, 0, false)); got != "┌" {
		t.Errorf("w=1 = %q", got)
	}
	for w := 3; w <= 17; w++ {
		got := ansi.Strip(borderTabsLine(w, tabs, 1, true))
		if !strings.HasPrefix(got, "┏") || !strings.HasSuffix(got, "┓") {
			t.Errorf("w=%d corners: %q", w, got)
		}
		if w < 17 && strings.Contains(got, "Images") && strings.Contains(got, "Volumes") {
			t.Errorf("w=%d cannot hold both labels: %q", w, got)
		}
	}
	if got := ansi.Strip(borderTabsLine(12, tabs, 1, true)); !strings.Contains(got, "…") {
		t.Errorf("w=12 should cut labels with an ellipsis: %q", got)
	}
}

func TestBorderTabsLineStylesActiveAndInactiveDifferently(t *testing.T) {
	withANSI256(t)
	tabs := []string{"Images", "Volumes"}
	for _, focused := range []bool{true, false} {
		first := borderTabsLine(30, tabs, 0, focused)
		second := borderTabsLine(30, tabs, 1, focused)
		if first == second {
			t.Fatal("changing the active tab must change the styling")
		}
		for _, c := range []struct {
			line, active, inactive string
		}{{first, "Images", "Volumes"}, {second, "Volumes", "Images"}} {
			ia, ii := strings.Index(c.line, c.active), strings.Index(c.line, c.inactive)
			if ia < 0 || ii < 0 {
				t.Fatalf("labels missing: %q", c.line)
			}
			// the escape sequences right before each label
			pre := func(i int) string { return c.line[strings.LastIndex(c.line[:i], "\x1b["):i] }
			if p := pre(ia); !strings.Contains(p, "48;5;57") || !strings.Contains(p, "38;5;229") || !strings.Contains(p, ";1") && !strings.Contains(p, "[1;") {
				t.Errorf("active %q lacks the highlight: %q", c.active, p)
			}
			if p := pre(ii); !strings.Contains(p, "38;5;240") || strings.Contains(p, "48;5;57") {
				t.Errorf("inactive %q is not dim: %q", c.inactive, p)
			}
		}
	}
	// the border keeps the pane colors: blue when focused, grey when not
	if l := borderTabsLine(30, tabs, 0, true); !strings.Contains(l, "38;5;39") || !strings.HasPrefix(l, "\x1b[38;5;39m┏") {
		t.Errorf("focused border is not blue: %q", l)
	}
	if l := borderTabsLine(30, tabs, 0, false); !strings.HasPrefix(l, "\x1b[38;5;240m┌") {
		t.Errorf("unfocused border is not grey: %q", l)
	}
}

func TestBorderTabSpansMatchRenderedLabels(t *testing.T) {
	tabs := []string{"Images", "Volumes"}
	for w := 1; w <= 80; w++ {
		for active := 0; active < 2; active++ {
			plain := []rune(ansi.Strip(borderTabsLine(w, tabs, active, true)))
			spans := borderTabSpans(w, tabs, active)
			prevEnd := 1
			for _, sp := range spans {
				if sp.start < prevEnd+1 && sp.start != 2 || sp.end > w-1 || sp.end <= sp.start {
					t.Fatalf("w=%d: bad span %+v", w, sp)
				}
				if got := string(plain[sp.start:sp.end]); got != sp.text {
					t.Fatalf("w=%d: rendered %q at %d..%d, span says %q", w, got, sp.start, sp.end, sp.text)
				}
				for x := sp.start; x < sp.end; x++ {
					if idx, ok := tabAt(spans, x); !ok || idx != sp.idx {
						t.Fatalf("w=%d: tabAt(%d) = %d,%v", w, x, idx, ok)
					}
				}
				prevEnd = sp.end
			}
			for _, x := range []int{-1, 0, 1, w - 1, w, w + 5} {
				if _, ok := tabAt(spans, x); ok {
					t.Errorf("w=%d: border cell %d must not hit a tab", w, x)
				}
			}
		}
	}
	// the usual layout: Images at 2..8, Volumes at 9..16
	spans := borderTabSpans(40, tabs, 0)
	if len(spans) != 2 || spans[0].start != 2 || spans[0].end != 8 || spans[1].start != 9 || spans[1].end != 16 {
		t.Errorf("spans = %+v", spans)
	}
	if _, ok := tabAt(spans, 8); ok {
		t.Error("the separator between labels is not a tab")
	}
}

func tabsModel(t *testing.T) model {
	t.Helper()
	f := &fakeVolumes{all: sampleVolumes()}
	m := imagesModel(&fakeImages{all: sampleImages()})
	m.listVolumes = f.list
	m.volumeTable = volumesModel(f).volumeTable
	m.setContainers(volContainers())
	m.setVolumes(sampleVolumes())
	fn := &fakeNetworks{all: sampleNetworks()}
	m.listNetworks = fn.list
	m.networkTable = networksModel(fn).networkTable
	m.setNetworks(sampleNetworks())
	return m
}

func TestPane2TopBorderShowsTabs(t *testing.T) {
	m := tabsModel(t)
	_, _, topH, _ := m.layout()
	lines := strings.Split(ansi.Strip(m.View()), "\n")
	leftW, _, _, _ := m.layout()
	top := ansi.Truncate(lines[topH], leftW, "")
	if !strings.HasPrefix(top, "┏━Images━Volumes") || !strings.HasSuffix(top, "┓") {
		t.Errorf("focused pane 2 top line = %q", top)
	}
	// header row says Name, not the view
	hdr := ansi.Truncate(lines[topH+1], leftW, "")
	if !strings.Contains(hdr, "Name · 2 dangling") || strings.Contains(hdr, "Images") || strings.Contains(hdr, "Volumes") {
		t.Errorf("images header = %q", hdr)
	}
	m.focusPane(paneContainers)
	lines = strings.Split(ansi.Strip(m.View()), "\n")
	if top := ansi.Truncate(lines[topH], leftW, ""); !strings.HasPrefix(top, "┌─Images─Volumes") || !strings.HasSuffix(top, "┐") {
		t.Errorf("unfocused pane 2 top line = %q", top)
	}
	// volumes view
	m.focusPane(paneImages)
	m.pane2 = tabVolumes
	m.focusPane(paneImages)
	m.setVolumes(sampleVolumes())
	lines = strings.Split(ansi.Strip(m.View()), "\n")
	if hdr := ansi.Truncate(lines[topH+1], leftW, ""); !strings.Contains(hdr, "Name · 2 unused") || strings.Contains(hdr, "Volumes") || strings.Contains(hdr, "Images") {
		t.Errorf("volumes header = %q", hdr)
	}
}

func TestPane2ActiveTabIsHighlightedInView(t *testing.T) {
	withANSI256(t)
	m := tabsModel(t)
	_, _, topH, _ := m.layout()
	has := func(m model, label string) bool {
		line := strings.Split(m.View(), "\n")[topH]
		i := strings.Index(line, label)
		if i < 0 {
			t.Fatalf("%s not drawn", label)
		}
		return strings.Contains(line[strings.LastIndex(line[:i], "\x1b["):i], "48;5;57")
	}
	if !has(m, "Images") || has(m, "Volumes") {
		t.Error("images view: Images must be the highlighted tab")
	}
	m.pane2 = tabVolumes
	if has(m, "Images") || !has(m, "Volumes") {
		t.Error("volumes view: Volumes must be the highlighted tab")
	}
}

func TestViewFillsTerminalWithTabsInBothViewsAndFocusStates(t *testing.T) {
	for _, size := range [][2]int{{40, 10}, {80, 24}, {120, 40}, {200, 60}} {
		for _, vols := range []pane2Tab{tabImages, tabVolumes, tabNetworks} {
			for _, p := range []pane{paneContainers, paneImages, paneInfo} {
				m := tabsModel(t)
				m.pane2 = vols
				m.resize(size[0], size[1])
				m.focusPane(p)
				out := m.View()
				if w, h := lipgloss.Width(out), lipgloss.Height(out); w != size[0] || h != size[1] {
					t.Errorf("%v vols=%v focus=%d: %dx%d", size, vols, p, w, h)
				}
			}
		}
	}
}

func TestPane1AndPane3RenderUnchangedByTabs(t *testing.T) {
	m := runningModel()
	m.getContainer = fakeContainerDetails
	m.focusPane(paneInfo)
	out := strings.Split(ansi.Strip(m.View()), "\n")
	leftW, _, topH, _ := m.layout()
	if top := ansi.Truncate(out[0], leftW, ""); !strings.HasPrefix(top, "┌") || !strings.Contains(top, "─") || strings.Contains(top, "Images") || strings.Contains(top, "Volumes") {
		t.Errorf("pane 1 top = %q", top)
	}
	if !strings.Contains(out[0][len(ansi.Truncate(out[0], leftW, "")):], "┏") {
		t.Error("pane 3 keeps its own top border")
	}
	if strings.Contains(strings.Join(out[:topH], "\n"), "Images") {
		t.Error("pane 1 must not show pane 2 tabs")
	}
}

func TestClickOnPane2TabLabelsSwitchesAndFocuses(t *testing.T) {
	fv := &fakeVolumes{all: sampleVolumes()}
	m := tabsModel(t)
	m.listVolumes = fv.list
	m.focusPane(paneContainers)
	_, _, topH, _ := m.layout()
	spans := m.pane2Spans()
	if len(spans) != 3 {
		t.Fatalf("spans = %+v", spans)
	}
	next, cmd := m.Update(click(spans[1].start+1, topH))
	m = next.(model)
	if !isVolumes(m) || m.focus != paneImages || !m.volumeTable.Focused() || cmd == nil {
		t.Fatalf("click Volumes: volumes=%v focus=%d cmd=%v", isVolumes(m), m.focus, cmd != nil)
	}
	if fv.listCalls != 0 {
		t.Error("listing must be a command")
	}
	m = feedVol(m, cmd)
	if fv.listCalls != 1 {
		t.Errorf("listCalls = %d", fv.listCalls)
	}
	// click Images from another pane: switch back and focus
	m.focusPane(paneInfo)
	next, cmd = m.Update(click(spans[0].start, topH))
	m = next.(model)
	if isVolumes(m) || m.focus != paneImages || !m.imageTable.Focused() || cmd != nil {
		t.Errorf("click Images: volumes=%v focus=%d", isVolumes(m), m.focus)
	}
	// clicking the active tab keeps the view, only focuses
	m.focusPane(paneContainers)
	next, cmd = m.Update(click(spans[0].start, topH))
	m = next.(model)
	if isVolumes(m) || m.focus != paneImages || cmd != nil {
		t.Errorf("click active tab: volumes=%v focus=%d", isVolumes(m), m.focus)
	}
	// rest of the border (corner, separator, past the labels): focus only
	for _, x := range []int{0, 1, spans[0].end, spans[1].end, spans[2].end, 28} {
		m.focusPane(paneContainers)
		next, cmd = m.Update(click(x, topH))
		got := next.(model)
		if isVolumes(got) || got.focus != paneImages || cmd != nil || got.source != m.source {
			t.Errorf("click x=%d on the border: volumes=%v focus=%d", x, isVolumes(got), got.focus)
		}
	}
	// the border of pane 3 and pane 1 never switch anything
	leftW, _, _, _ := m.layout()
	for _, c := range []tea.MouseMsg{click(leftW+spans[1].start, topH), click(leftW+3, 0), click(spans[1].start, 0)} {
		m.focusPane(paneImages)
		next, _ = m.Update(c)
		if isVolumes(next.(model)) {
			t.Errorf("click %+v switched the view", c)
		}
	}
}

func TestTabClicksAreBlockedByMenuAndModals(t *testing.T) {
	m := tabsModel(t)
	m.syncDetails() // the initial details load is not under test
	m.focusPane(paneContainers)
	_, _, topH, _ := m.layout()
	x := m.pane2Spans()[1].start
	// confirm modal
	c := m
	c.confirm = &confirmState{refs: []string{sampleImages()[1].Reference}}
	next, cmd := c.Update(click(x, topH))
	if got := next.(model); isVolumes(got) || got.focus != paneContainers || cmd != nil {
		t.Error("confirm modal must ignore the click")
	}
	v := m
	v.volConfirm = &volConfirmState{}
	next, cmd = v.Update(click(x, topH))
	if got := next.(model); isVolumes(got) || got.focus != paneContainers || cmd != nil {
		t.Error("volume modal must ignore the click")
	}
	// menu: the click goes to the menu, never to the panel underneath
	o := openMenu(t, m)
	next, cmd = o.Update(click(x, topH))
	if got := next.(model); isVolumes(got) || got.focus != paneContainers || cmd != nil {
		t.Errorf("menu: volumes=%v focus=%d cmd=%v", isVolumes(got), got.focus, cmd != nil)
	}
}

func TestFirstDataRowOfEachViewKeepsItsClickY(t *testing.T) {
	// header row kept: with the real header style (title + border line) the
	// first data row is 3 lines below the pane top, as before the tabs
	m := tabsModel(t)
	st := table.DefaultStyles()
	st.Header = st.Header.BorderStyle(lipgloss.NormalBorder()).BorderBottom(true)
	m.imageTable.SetStyles(st)
	m.volumeTable.SetStyles(st)
	_, _, topH, _ := m.layout()
	y := topH + 3
	if got := leftLine(m, y); !strings.Contains(got, "alpine") {
		t.Fatalf("first image row not at y=%d: %q", y, got)
	}
	next, _ := m.Update(click(5, y))
	got := next.(model)
	if selectedRef(got) != sampleImages()[0].Reference || got.source != paneImages || got.imageTable.Cursor() != 0 {
		t.Errorf("image click: sel=%q source=%d", selectedRef(got), got.source)
	}
	m.pane2 = tabVolumes
	m.focusPane(paneImages)
	if got := leftLine(m, y); !strings.Contains(got, "pgdata") {
		t.Fatalf("first volume row not at y=%d: %q", y, got)
	}
	next, _ = m.Update(click(5, y+1))
	got = next.(model)
	if volCursorName(got) != "cache" || got.source != paneVolumes {
		t.Errorf("volume click: sel=%q source=%d", volCursorName(got), got.source)
	}
}

// --- live details (Info / Config) ---

// fakeDetails replaces the inspect CLI for the Info and Config tabs. It
// counts the calls: they only happen when a command runs, never in Update or
// View.
type fakeDetails struct {
	mu    sync.Mutex
	info  []string
	cfg   []string
	fail  map[string]error
	cfgOf func(id string) string
}

func (f *fakeDetails) details(id string) (container.ContainerDetails, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.info = append(f.info, id)
	if err := f.fail[id]; err != nil {
		return container.ContainerDetails{}, err
	}
	return container.ContainerDetails{ID: id, Image: "img-" + id}, nil
}

func (f *fakeDetails) config(id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cfg = append(f.cfg, id)
	if err := f.fail["cfg:"+id]; err != nil {
		return "", err
	}
	if f.cfgOf != nil {
		return f.cfgOf(id), nil
	}
	return fakeConfigText(id, 40), nil
}

func (f *fakeDetails) infoCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.info...)
}

func (f *fakeDetails) cfgCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.cfg...)
}

const longEnv = 400

// fakeConfigText is an indented inspect-like JSON with a 400 character line
// near the top and filler entries to scroll. It never contains the letter Z
// outside of that long line.
func fakeConfigText(id string, filler int) string {
	var b strings.Builder
	b.WriteString("[\n  {\n")
	fmt.Fprintf(&b, "    \"id\": \"%s\",\n", id)
	fmt.Fprintf(&b, "    \"env\": \"A=%s\",\n", strings.Repeat("Z", longEnv))
	b.WriteString("    \"flags\": {\n      \"on\": true,\n      \"off\": false,\n      \"none\": null,\n      \"ratio\": -1.5,\n      \"empty\": []\n    },\n")
	for i := 0; i < filler; i++ {
		fmt.Fprintf(&b, "    \"f%02d\": %d,\n", i, i)
	}
	b.WriteString("    \"last\": 1\n  }\n]")
	return b.String()
}

func detailsModel(f *fakeDetails) model {
	m := newTestModel()
	m.getContainer = f.details
	m.getConfig = f.config
	m.setContainers(sampleContainers())
	return selectNamed(m, "valkey")
}

// settle runs a command and feeds the details answers back through Update.
func settle(m model, cmd tea.Cmd) model {
	for _, msg := range runCmd(cmd, 200*time.Millisecond) {
		if _, ok := msg.(detailsMsg); ok {
			next, _ := m.Update(msg)
			m = next.(model)
		}
	}
	return m
}

// answers runs a command and returns the details answers it produced.
func answers(cmd tea.Cmd) []tea.Msg {
	var out []tea.Msg
	for _, msg := range runCmd(cmd, 200*time.Millisecond) {
		if _, ok := msg.(detailsMsg); ok {
			out = append(out, msg)
		}
	}
	return out
}

// primed is a model whose details of the selected container already loaded.
func primed(t *testing.T, f *fakeDetails, tab string) model {
	t.Helper()
	m := detailsModel(f)
	m.containerTab = tab
	next, cmd := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m = settle(next.(model), cmd)
	return m
}

func upd(m model, msg tea.Msg) (model, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next.(model), cmd
}

func TestInfoLoadsForTheSelectionWithoutEnter(t *testing.T) {
	f := &fakeDetails{}
	m := detailsModel(f)
	next, cmd := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m = next.(model)
	if n := len(f.infoCalls()); n != 0 {
		t.Fatalf("Update must not call the CLI itself, calls=%d", n)
	}
	if cmd == nil {
		t.Fatal("the selected container must be loaded by a command")
	}
	m = settle(m, cmd)
	if !strings.Contains(m.infoBox, "ID: valkey.deploy") || len(f.infoCalls()) != 1 {
		t.Errorf("info=%q calls=%v", m.infoBox, f.infoCalls())
	}
	_ = m.View()
	if n := len(f.infoCalls()); n != 1 {
		t.Errorf("View must not call the CLI, calls=%d", n)
	}
}

func TestInfoFollowsCursorKeysUpAndDown(t *testing.T) {
	f := &fakeDetails{}
	m := primed(t, f, containerInfoTab)
	before := len(f.infoCalls())
	m, cmd := upd(m, tea.KeyMsg{Type: tea.KeyDown})
	if len(f.infoCalls()) != before {
		t.Fatal("Update must not call the CLI")
	}
	if !strings.Contains(m.infoBox, "valkey.deploy") {
		t.Errorf("previous content stays while the answer is pending: %q", m.infoBox)
	}
	m = settle(m, cmd)
	if !strings.Contains(m.infoBox, "ID: platform_postgres") {
		t.Errorf("down: %q", m.infoBox)
	}
	m, cmd = upd(m, tea.KeyMsg{Type: tea.KeyUp})
	m = settle(m, cmd)
	if !strings.Contains(m.infoBox, "ID: valkey.deploy") {
		t.Errorf("up: %q", m.infoBox)
	}
	want := []string{"valkey.deploy", "platform_postgres", "valkey.deploy"}
	if got := f.infoCalls(); !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %v, want %v", got, want)
	}
}

func TestInfoHoldingTheKeyEndsOnTheLastContainerAndDropsStaleAnswers(t *testing.T) {
	f := &fakeDetails{}
	m := primed(t, f, containerInfoTab)
	var all [][]tea.Msg
	for i := 0; i < 2; i++ { // valkey -> postgres -> buildkit
		var cmd tea.Cmd
		m, cmd = upd(m, tea.KeyMsg{Type: tea.KeyDown})
		all = append(all, answers(cmd))
	}
	if selectedName(m) != "buildkit" || len(all[0]) != 1 || len(all[1]) != 1 {
		t.Fatalf("selected=%s answers=%v", selectedName(m), all)
	}
	// the answer of the last row arrives first, the stale one after it
	m, _ = upd(m, all[1][0])
	m, _ = upd(m, all[0][0])
	if !strings.Contains(m.infoBox, "ID: buildkit") || strings.Contains(m.infoBox, "platform") {
		t.Errorf("stale answer replaced the final content: %q", m.infoBox)
	}
	// the other order too
	m2 := primed(t, f, containerInfoTab)
	all = nil
	for i := 0; i < 2; i++ {
		var cmd tea.Cmd
		m2, cmd = upd(m2, tea.KeyMsg{Type: tea.KeyDown})
		all = append(all, answers(cmd))
	}
	m2, _ = upd(m2, all[0][0])
	m2, _ = upd(m2, all[1][0])
	if !strings.Contains(m2.infoBox, "ID: buildkit") {
		t.Errorf("in-order answers: %q", m2.infoBox)
	}
}

func TestInfoIdenticalListRefreshDoesNotCallTheCLI(t *testing.T) {
	f := &fakeDetails{}
	m := primed(t, f, containerInfoTab)
	calls := len(f.infoCalls())
	for i := 0; i < 3; i++ {
		var cmd tea.Cmd
		m, cmd = upd(m, listMsg{gen: m.listGen, containers: sampleContainers()})
		if got := answers(cmd); len(got) != 0 {
			t.Fatalf("identical list spawned %d answers", len(got))
		}
	}
	if len(f.infoCalls()) != calls {
		t.Errorf("calls %d -> %d", calls, len(f.infoCalls()))
	}
}

func TestInfoReloadsOnceWhenSelectedStartedAtOrStateChange(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(c *container.Container)
	}{
		{"StartedAt", func(c *container.Container) { c.StartedAt = "2026-02-02T00:00:00Z" }},
		{"State", func(c *container.Container) { c.State = "stopped" }},
	} {
		f := &fakeDetails{}
		m := primed(t, f, containerInfoTab)
		list := sampleContainers()
		for i := range list {
			if list[i].ID == "valkey.deploy" {
				tc.change(&list[i])
			}
		}
		m, cmd := upd(m, listMsg{gen: m.listGen, containers: list})
		m = settle(m, cmd)
		if got := f.infoCalls(); len(got) != 2 || got[1] != "valkey.deploy" {
			t.Fatalf("%s: calls = %v", tc.name, got)
		}
		// the same changed list again: nothing more
		m, cmd = upd(m, listMsg{gen: m.listGen, containers: list})
		settle(m, cmd)
		if len(f.infoCalls()) != 2 {
			t.Errorf("%s: second identical list called again: %v", tc.name, f.infoCalls())
		}
	}
}

func TestInfoIgnoresChangesOfOtherContainers(t *testing.T) {
	f := &fakeDetails{}
	m := primed(t, f, containerInfoTab)
	list := sampleContainers()
	for i := range list {
		if list[i].ID == "buildkit" {
			list[i].State, list[i].StartedAt = "stopped", "later"
		}
	}
	m, cmd := upd(m, listMsg{gen: m.listGen, containers: list})
	settle(m, cmd)
	if len(f.infoCalls()) != 1 {
		t.Errorf("calls = %v", f.infoCalls())
	}
}

func TestInfoOnProjectHeaderShowsNoContainerSelectedAndCallsNothing(t *testing.T) {
	f := &fakeDetails{}
	m := primed(t, f, containerInfoTab)
	m, cmd := upd(m, spaceKey()) // collapses "deploy": the cursor lands on its header
	if _, ok := m.selectedContainer(); ok {
		t.Fatal("test needs the cursor on a header")
	}
	if got := answers(cmd); len(got) != 0 {
		t.Errorf("a header must not load anything: %v", got)
	}
	if m.infoBox != "No container selected" || len(f.infoCalls()) != 1 {
		t.Errorf("info=%q calls=%v", m.infoBox, f.infoCalls())
	}
	// expanding again selects a container and loads it
	m, cmd = upd(m, spaceKey())
	m = settle(m, cmd)
	if !strings.Contains(m.infoBox, "ID: valkey.deploy") {
		t.Errorf("after expanding: %q", m.infoBox)
	}
}

func TestInfoWhenSelectedContainerDisappearsLoadsTheNewSelection(t *testing.T) {
	f := &fakeDetails{}
	m := primed(t, f, containerInfoTab)
	var list []container.Container
	for _, c := range sampleContainers() {
		if c.ID != "valkey.deploy" {
			list = append(list, c)
		}
	}
	m, cmd := upd(m, listMsg{gen: m.listGen, containers: list})
	sel, ok := m.selectedContainer()
	if !ok {
		t.Fatal("a container must be selected")
	}
	m = settle(m, cmd)
	if !strings.Contains(m.infoBox, "ID: "+sel.ID) || sel.ID == "valkey.deploy" {
		t.Errorf("selected=%s info=%q", sel.ID, m.infoBox)
	}
	// every container gone: the message replaces the old content, no call
	calls := len(f.infoCalls())
	m, cmd = upd(m, listMsg{gen: m.listGen, containers: nil})
	settle(m, cmd)
	if m.infoBox != "No container selected" || len(f.infoCalls()) != calls {
		t.Errorf("empty list: info=%q calls=%d->%d", m.infoBox, calls, len(f.infoCalls()))
	}
}

func TestInfoEnterAndClickLoadThroughACommand(t *testing.T) {
	f := &fakeDetails{}
	m := primed(t, f, containerInfoTab)
	m = selectNamed(m, "buildkit")
	e, cmd := upd(m, tea.KeyMsg{Type: tea.KeyEnter})
	if len(f.infoCalls()) != 1 {
		t.Fatal("enter must not call the CLI inside Update")
	}
	e = settle(e, cmd)
	if e.focus != paneInfo || !strings.Contains(e.infoBox, "ID: buildkit") {
		t.Errorf("enter: focus=%d info=%q", e.focus, e.infoBox)
	}
	// enter on the details pane reloads the same container
	n := len(f.infoCalls())
	e, cmd = upd(e, tea.KeyMsg{Type: tea.KeyEnter})
	e = settle(e, cmd)
	if len(f.infoCalls()) != n+1 {
		t.Errorf("enter in details must reload: %d -> %d", n, len(f.infoCalls()))
	}
	c := primed(t, &fakeDetails{}, containerInfoTab)
	g := &fakeDetails{}
	c.getContainer = g.details
	c, cmd = upd(c, click(5, yOf(t, c, "billing-api")))
	c = settle(c, cmd)
	if c.focus != paneInfo || !strings.Contains(c.infoBox, "ID: billing-api.deploy") || len(g.infoCalls()) != 1 {
		t.Errorf("click: focus=%d info=%q calls=%v", c.focus, c.infoBox, g.infoCalls())
	}
}

func TestInfoTabSwitchAwayAndBackReloads(t *testing.T) {
	f := &fakeDetails{}
	m := primed(t, f, containerInfoTab)
	m.focusPane(paneInfo)
	m, cmd := upd(m, key("]")) // Logs
	if got := answers(cmd); len(got) != 0 || m.containerTab != containerLogsTab {
		t.Fatalf("logs tab must not load info: tab=%s answers=%d", m.containerTab, len(got))
	}
	m, cmd = upd(m, key("[")) // Info again
	m = settle(m, cmd)
	if len(f.infoCalls()) != 2 || !strings.Contains(m.infoBox, "ID: valkey.deploy") {
		t.Errorf("calls=%v info=%q", f.infoCalls(), m.infoBox)
	}
}

func TestInfoErrorAnswerIsShown(t *testing.T) {
	f := &fakeDetails{fail: map[string]error{"platform_postgres": errors.New("boom")}}
	m := primed(t, f, containerInfoTab)
	m, cmd := upd(m, tea.KeyMsg{Type: tea.KeyDown})
	m = settle(m, cmd)
	if m.infoBox != "Error inspecting container platform_postgres: boom" {
		t.Errorf("info = %q", m.infoBox)
	}
}

func TestInfoActionMessagesSurviveUntilTheStateChanges(t *testing.T) {
	f := &fakeDetails{}
	m := primed(t, f, containerInfoTab)
	m, cmd := upd(m, key("r"))
	if m.infoBox != "Running restart on valkey.deploy..." {
		t.Fatalf("info = %q", m.infoBox)
	}
	m, _ = upd(m, actionDoneMsg{label: "restart", id: "valkey.deploy"})
	if m.infoBox != "Container valkey.deploy: restart done" {
		t.Fatalf("info = %q", m.infoBox)
	}
	_ = cmd
	// the fresh list still has the same run: the message stays
	m, c2 := upd(m, listMsg{gen: m.listGen, containers: sampleContainers()})
	m = settle(m, c2)
	if m.infoBox != "Container valkey.deploy: restart done" || len(f.infoCalls()) != 1 {
		t.Errorf("info=%q calls=%v", m.infoBox, f.infoCalls())
	}
	// the container really restarted: the real details replace the message
	list := sampleContainers()
	for i := range list {
		if list[i].ID == "valkey.deploy" {
			list[i].StartedAt = "new-run"
		}
	}
	m, c2 = upd(m, listMsg{gen: m.listGen, containers: list})
	m = settle(m, c2)
	if !strings.Contains(m.infoBox, "ID: valkey.deploy") || len(f.infoCalls()) != 2 {
		t.Errorf("info=%q calls=%v", m.infoBox, f.infoCalls())
	}
	// a failure that leaves the state alone stays
	m, _ = upd(m, actionDoneMsg{label: "stop", id: "valkey.deploy", err: errors.New("nope")})
	m, c2 = upd(m, listMsg{gen: m.listGen, containers: list})
	m = settle(m, c2)
	if !strings.Contains(m.infoBox, "Failed to stop valkey.deploy: nope") {
		t.Errorf("failure message lost: %q", m.infoBox)
	}
}

func TestDetailsNotLoadedForImagesOrVolumes(t *testing.T) {
	f := &fakeDetails{}
	m := primed(t, f, containerInfoTab)
	m.imageNotice("image text")
	m, cmd := upd(m, tea.KeyMsg{Type: tea.KeyDown})
	if got := answers(cmd); len(got) != 0 || m.infoBox != "image text" {
		t.Errorf("images details must be untouched: info=%q answers=%d", m.infoBox, len(got))
	}
}

// --- Config tab ---

func TestContainerTabsIncludeConfigLast(t *testing.T) {
	if got := strings.Join(containerTabs, ","); got != "Info,Logs,Stats,Config" {
		t.Fatalf("tabs = %s", got)
	}
	m := newTestModel()
	if !strings.Contains(ansi.Strip(m.View()), "Config") {
		t.Error("the tab bar must show Config")
	}
	for _, dir := range []int{1, -1} {
		m := newTestModel()
		var seen []string
		for i := 0; i < 5; i++ {
			m.cycleTab(dir)
			seen = append(seen, m.containerTab)
		}
		want := "Logs,Stats,Config,Info,Logs"
		if dir < 0 {
			want = "Config,Stats,Logs,Info,Config"
		}
		if strings.Join(seen, ",") != want {
			t.Errorf("dir %d: %v, want %s", dir, seen, want)
		}
	}
}

func TestConfigTabKeysCycleFourTabsFromEveryPane(t *testing.T) {
	f := &fakeDetails{}
	m := primed(t, f, containerInfoTab)
	var seen []string
	for i := 0; i < 4; i++ { // pane 1: ]
		m, _ = upd(m, key("]"))
		seen = append(seen, m.containerTab)
	}
	if strings.Join(seen, ",") != "Logs,Stats,Config,Info" {
		t.Errorf("] from pane 1: %v", seen)
	}
	m.focusPane(paneInfo)
	seen = nil
	for _, k := range []string{"[", "[", "[", "[", "]"} {
		m, _ = upd(m, key(k))
		seen = append(seen, m.containerTab)
	}
	if strings.Join(seen, ",") != "Config,Stats,Logs,Info,Logs" {
		t.Errorf("brackets in pane 3: %v", seen)
	}
	m, _ = upd(m, key("["))
	m, _ = upd(m, key("["))
	if m.containerTab != containerConfigTab {
		t.Errorf("[ twice from Logs = %s", m.containerTab)
	}
}

func configModel(t *testing.T, f *fakeDetails, w, h int) model {
	t.Helper()
	m := detailsModel(f)
	m.containerTab = containerConfigTab
	next, cmd := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	m = settle(next.(model), cmd)
	return m
}

func TestConfigShowsFormattedJSONOfTheSelection(t *testing.T) {
	f := &fakeDetails{}
	m := configModel(t, f, 120, 40)
	out := ansi.Strip(m.View())
	for _, want := range []string{`"id": "valkey.deploy"`, `"on": true`, `"none": null`, `"ratio": -1.5`, `"empty": []`} {
		if !strings.Contains(out, want) {
			t.Errorf("config lacks %q:\n%s", want, out)
		}
	}
	if got := f.cfgCalls(); len(got) != 1 || got[0] != "valkey.deploy" {
		t.Errorf("getConfig calls = %v", got)
	}
	if len(f.infoCalls()) != 0 {
		t.Errorf("Info must not load on the Config tab: %v", f.infoCalls())
	}
}

func TestConfigIsSyntaxColored(t *testing.T) {
	withANSI256(t)
	f := &fakeDetails{}
	m := configModel(t, f, 120, 40)
	out := m.View()
	sty := func(c string, s string) string { return lipgloss.NewStyle().Foreground(lipgloss.Color(c)).Render(s) }
	for _, want := range []string{sty("75", `"id"`), sty("114", `"valkey.deploy"`), sty("203", "true"), sty("203", "null"), sty("180", "-1.5")} {
		if !strings.Contains(out, want) {
			t.Errorf("missing colored token %q", want)
		}
	}
}

func TestConfigWrapsLongLinesKeepingEveryCharacterAndColor(t *testing.T) {
	withANSI256(t)
	f := &fakeDetails{}
	m := configModel(t, f, 80, 24)
	out := m.View()
	if n := strings.Count(ansi.Strip(out), "Z"); n != longEnv {
		t.Errorf("Z count = %d, want %d", n, longEnv)
	}
	w := m.cfgViewport.Width
	full := lipgloss.NewStyle().Foreground(lipgloss.Color("114")).Render(strings.Repeat("Z", w))
	if !strings.Contains(out, full) {
		t.Error("continuation rows must keep the string color")
	}
	for _, line := range strings.Split(ansi.Strip(out), "\n") {
		if lipgloss.Width(line) != 80 {
			t.Fatalf("line width %d: %q", lipgloss.Width(line), line)
		}
	}
}

func wrappedRows(text string, w int) int {
	n := 0
	for _, l := range strings.Split(text, "\n") {
		n += max(1, (len([]rune(l))+w-1)/w)
	}
	return n
}

func TestConfigScrollbarThumbReflectsWrappedRows(t *testing.T) {
	f := &fakeDetails{}
	m := configModel(t, f, 80, 24)
	w, h := m.cfgViewport.Width, m.cfgViewport.Height
	total := wrappedRows(fakeConfigText("valkey.deploy", 40), w)
	if got := m.cfgViewport.TotalLineCount(); got != total {
		t.Fatalf("total rows = %d, want %d", got, total)
	}
	thumb := strings.Count(ansi.Strip(m.View()), "█")
	if want := max(1, h*h/total); thumb != want {
		t.Errorf("thumb = %d rows, want %d (total %d, height %d)", thumb, want, total, h)
	}
}

func TestConfigScrollKeysAndWheel(t *testing.T) {
	f := &fakeDetails{}
	m := configModel(t, f, 80, 24)
	m.focusPane(paneInfo)
	if m.cfgViewport.YOffset != 0 {
		t.Fatal("must start at the top")
	}
	m, _ = upd(m, tea.KeyMsg{Type: tea.KeyDown})
	if m.cfgViewport.YOffset != 1 {
		t.Errorf("down: %d", m.cfgViewport.YOffset)
	}
	m, _ = upd(m, tea.KeyMsg{Type: tea.KeyUp})
	if m.cfgViewport.YOffset != 0 {
		t.Errorf("up: %d", m.cfgViewport.YOffset)
	}
	m, _ = upd(m, tea.KeyMsg{Type: tea.KeyPgDown})
	if m.cfgViewport.YOffset != m.cfgViewport.Height {
		t.Errorf("pgdown: %d", m.cfgViewport.YOffset)
	}
	m, _ = upd(m, tea.KeyMsg{Type: tea.KeyPgUp})
	if m.cfgViewport.YOffset != 0 {
		t.Errorf("pgup: %d", m.cfgViewport.YOffset)
	}
	m, _ = upd(m, tea.KeyMsg{Type: tea.KeyEnd})
	if !m.cfgViewport.AtBottom() {
		t.Errorf("end: %d", m.cfgViewport.YOffset)
	}
	m, _ = upd(m, tea.KeyMsg{Type: tea.KeyHome})
	if m.cfgViewport.YOffset != 0 {
		t.Errorf("home: %d", m.cfgViewport.YOffset)
	}
	leftW, _, _, _ := m.layout()
	wheel := func(b tea.MouseButton) tea.MouseMsg {
		return tea.MouseMsg{X: leftW + 5, Y: 5, Button: b, Action: tea.MouseActionPress}
	}
	m, _ = upd(m, wheel(tea.MouseButtonWheelDown))
	if m.cfgViewport.YOffset == 0 {
		t.Error("wheel down over pane 3 must scroll")
	}
	m, _ = upd(m, wheel(tea.MouseButtonWheelUp))
	if m.cfgViewport.YOffset != 0 {
		t.Errorf("wheel up: %d", m.cfgViewport.YOffset)
	}
	// the wheel over another pane does not scroll the config
	m, _ = upd(m, tea.MouseMsg{X: 3, Y: 3, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	if m.cfgViewport.YOffset != 0 {
		t.Error("wheel over pane 1 must not scroll the config")
	}
}

func TestConfigGoesToTopOnContainerChangeAndKeepsOffsetOnRefresh(t *testing.T) {
	f := &fakeDetails{}
	m := configModel(t, f, 80, 24)
	m.focusPane(paneInfo)
	for i := 0; i < 6; i++ {
		m, _ = upd(m, tea.KeyMsg{Type: tea.KeyDown})
	}
	if m.cfgViewport.YOffset != 6 {
		t.Fatalf("offset = %d", m.cfgViewport.YOffset)
	}
	// same container, new run: reload keeps the offset
	list := sampleContainers()
	for i := range list {
		if list[i].ID == "valkey.deploy" {
			list[i].StartedAt = "new-run"
		}
	}
	m, cmd := upd(m, listMsg{gen: m.listGen, containers: list})
	m = settle(m, cmd)
	if m.cfgViewport.YOffset != 6 || len(f.cfgCalls()) != 2 {
		t.Errorf("refresh: offset=%d calls=%v", m.cfgViewport.YOffset, f.cfgCalls())
	}
	// another container: top
	m.focusPane(paneContainers)
	m, cmd = upd(m, tea.KeyMsg{Type: tea.KeyDown})
	m = settle(m, cmd)
	if m.cfgViewport.YOffset != 0 || !strings.Contains(ansi.Strip(m.View()), `"id": "platform_postgres"`) {
		t.Errorf("container change: offset=%d", m.cfgViewport.YOffset)
	}
}

func TestConfigViewKeepsTerminalSize(t *testing.T) {
	for _, size := range [][2]int{{40, 10}, {80, 24}, {120, 40}, {200, 60}} {
		for _, p := range []pane{paneContainers, paneInfo} {
			f := &fakeDetails{}
			m := configModel(t, f, size[0], size[1])
			m.focusPane(p)
			out := m.View()
			if lipgloss.Width(out) != size[0] || lipgloss.Height(out) != size[1] {
				t.Errorf("%v focus %d: %dx%d", size, p, lipgloss.Width(out), lipgloss.Height(out))
			}
			// at 40 columns the pre-existing tab bar wraps over the whole pane
			if size[0] >= 80 && !strings.Contains(out, "█") {
				t.Errorf("%v: no scrollbar thumb", size)
			}
		}
	}
}

func TestConfigLoadingEmptyAndErrorStates(t *testing.T) {
	f := &fakeDetails{}
	m := detailsModel(f)
	m.containerTab = containerConfigTab
	next, cmd := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = next.(model)
	out := ansi.Strip(m.View())
	if !strings.Contains(out, "Loading config...") || strings.Contains(out, "█") {
		t.Errorf("loading state:\n%s", out)
	}
	if lipgloss.Height(m.View()) != 24 {
		t.Error("loading view size")
	}
	_ = cmd

	// no container: message, no scrollbar, no call
	e := newTestModel()
	e.getConfig = f.config
	e.containerTab = containerConfigTab
	e, c := upd(e, tea.KeyMsg{Type: tea.KeyDown})
	settle(e, c)
	eo := ansi.Strip(e.View())
	if !strings.Contains(eo, "No container selected") || strings.Contains(eo, "█") || len(f.cfgCalls()) != 0 {
		t.Errorf("empty state:\n%s calls=%v", eo, f.cfgCalls())
	}

	// error
	g := &fakeDetails{fail: map[string]error{"cfg:valkey.deploy": errors.New("boom")}}
	m = configModel(t, g, 80, 24)
	eo = ansi.Strip(m.View())
	if !strings.Contains(eo, "Error inspecting container valkey.deploy:") || !strings.Contains(eo, "boom") || strings.Contains(eo, "█") {
		t.Errorf("error state:\n%s", eo)
	}
	if lipgloss.Height(m.View()) != 24 || lipgloss.Width(m.View()) != 80 {
		t.Error("error view size")
	}
}

func TestConfigOnHeaderShowsNoContainerSelected(t *testing.T) {
	f := &fakeDetails{}
	m := configModel(t, f, 80, 24)
	m, cmd := upd(m, spaceKey())
	settle(m, cmd)
	if out := ansi.Strip(m.View()); !strings.Contains(out, "No container selected") || strings.Contains(out, `"id"`) || len(f.cfgCalls()) != 1 {
		t.Errorf("header: calls=%v\n%s", f.cfgCalls(), out)
	}
}

func TestConfigStaleAnswersAreDropped(t *testing.T) {
	f := &fakeDetails{}
	m := configModel(t, f, 120, 40)
	var all [][]tea.Msg
	for i := 0; i < 2; i++ {
		var cmd tea.Cmd
		m, cmd = upd(m, tea.KeyMsg{Type: tea.KeyDown})
		all = append(all, answers(cmd))
	}
	m, _ = upd(m, all[1][0])
	m, _ = upd(m, all[0][0])
	if out := ansi.Strip(m.View()); !strings.Contains(out, `"id": "buildkit"`) || strings.Contains(out, "platform") {
		t.Errorf("stale config shown:\n%s", out)
	}
}

func TestConfigIsOnlyLoadedWhileItsTabIsVisible(t *testing.T) {
	f := &fakeDetails{}
	m := primed(t, f, containerInfoTab)
	m.focusPane(paneInfo)
	for _, tab := range []string{containerLogsTab, containerStatsTab} {
		m.containerTab = tab
		for i := 0; i < 2; i++ {
			var cmd tea.Cmd
			m, cmd = upd(m, tea.KeyMsg{Type: tea.KeyEnter})
			settle(m, cmd)
		}
	}
	m.focusPane(paneContainers)
	m.containerTab = containerInfoTab
	m, cmd := upd(m, tea.KeyMsg{Type: tea.KeyDown})
	settle(m, cmd)
	if len(f.cfgCalls()) != 0 {
		t.Fatalf("config loaded while hidden: %v", f.cfgCalls())
	}
	m.focusPane(paneInfo)
	m, cmd = upd(m, key("["))
	m = settle(m, cmd)
	if m.containerTab != containerConfigTab || len(f.cfgCalls()) != 1 {
		t.Errorf("tab=%s calls=%v", m.containerTab, f.cfgCalls())
	}
}

func TestConfigNeverRunsTheRealCLIWhenNotInjected(t *testing.T) {
	m := detailsModel(&fakeDetails{})
	m.getConfig, m.getContainer = nil, nil
	for _, tab := range []string{containerConfigTab, containerInfoTab} {
		m.containerTab = tab
		_, cmd := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		if cmd != nil {
			t.Errorf("%s: no injected fetcher must mean no command", tab)
		}
	}
}

// --- menu ---

func TestMenuMentionsConfigWhereContainerTabsAreListed(t *testing.T) {
	ms := menuModels(t)
	for _, tc := range []struct{ model, section string }{{"containers", "Containers"}, {"details-cont", "Details"}} {
		n := 0
		for _, it := range buildMenuItems(ms[tc.model], "") {
			if !it.header && it.cmd.section == tc.section && strings.Contains(it.cmd.desc, "tab (Info / Logs / Stats") {
				n++
				if !strings.Contains(it.cmd.desc, "Info / Logs / Stats / Config") {
					t.Errorf("%s %q must mention Config", tc.model, it.cmd.desc)
				}
			}
		}
		if n == 0 {
			t.Errorf("%s lists no tab rows", tc.model)
		}
	}
	for _, c := range commands {
		if strings.Contains(c.desc, "Info / Logs / Stats") && !strings.Contains(c.desc, "Config") {
			t.Errorf("%q forgets Config", c.desc)
		}
	}
}

func TestMenuListsConfigScrollOnlyOnTheConfigTab(t *testing.T) {
	has := func(m model, text string) bool {
		for _, it := range buildMenuItems(m, "") {
			if !it.header && it.cmd.section == "Details" && strings.Contains(it.cmd.desc, text) {
				return true
			}
		}
		return false
	}
	ms := menuModels(t)
	cfg := ms["details-cont"]
	cfg.containerTab = containerConfigTab
	if !has(cfg, "Scroll the config") || has(cfg, "Scroll the logs") {
		t.Error("config tab: scroll row for the config only")
	}
	logs := ms["details-cont"]
	logs.containerTab = containerLogsTab
	if has(logs, "Scroll the config") || !has(logs, "Scroll the logs") {
		t.Error("logs tab: scroll row for the logs only")
	}
	info := ms["details-cont"]
	if has(info, "Scroll the config") {
		t.Error("info tab must not list config scrolling")
	}
	for _, c := range commands {
		if strings.Contains(c.desc, "Scroll the config") && c.executable() {
			t.Error("the scroll row is informational")
		}
	}
}

func TestMenuEnterOnPreviousTabReachesConfigAndLoadsIt(t *testing.T) {
	f := &fakeDetails{}
	m := primed(t, f, containerInfoTab)
	m.focusPane(paneInfo)
	m = openMenu(t, m)
	m = goTo(t, m, "[", "Previous tab")
	next, cmd := m.Update(kt(tea.KeyEnter))
	m = settle(next.(model), cmd)
	if m.containerTab != containerConfigTab || m.menu != nil || len(f.cfgCalls()) != 1 {
		t.Errorf("tab=%s menu=%v calls=%v", m.containerTab, m.menu != nil, f.cfgCalls())
	}
}

// --- networks (pane 2, third tab) ---

// fakeNetworks replaces the network CLI: nothing here ever runs the real one.
type fakeNetworks struct {
	mu        sync.Mutex
	all       []network.Network
	listCalls int
	listErr   error
}

func (f *fakeNetworks) list() ([]network.Network, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listCalls++
	if f.listErr != nil {
		return nil, f.listErr
	}
	return append([]network.Network(nil), f.all...), nil
}

func (f *fakeNetworks) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listCalls
}

const longNetName = "web-platform-shared-cores_platform_network"

func sampleNetworks() []network.Network {
	mk := func(name, subnet string) network.Network {
		return network.Network{Name: name, Mode: "nat", Plugin: "container-network-vmnet", Created: "2026-12-05T19:37:37Z",
			IPv4Subnet: subnet, IPv4Gateway: strings.TrimSuffix(subnet, "0/24") + "1", IPv6Subnet: "fd00:aaaa:bbbb:cccc::/64"}
	}
	def := mk("default", "192.168.64.0/24")
	def.Labels = map[string]string{builtinRoleLabel: "builtin"}
	return []network.Network{def, mk("platform", "192.168.65.0/24"), mk("platform_network", "192.168.67.0/24"), mk(longNetName, "192.168.66.0/24")}
}

// netContainers: default is used by a running and a stopped container,
// platform_network by one, the long one by one; platform by nobody.
func netContainers() []container.Container {
	return []container.Container{
		{ID: "buildkit", Name: "buildkit", State: "running", Image: "b", Networks: []string{"default"}},
		{ID: "front", Name: "front", State: "stopped", Image: "f", Networks: []string{"default"}},
		{ID: "api", Name: "api", State: "running", Image: "a", Networks: []string{"platform_network"}},
		{ID: "valkey", Name: "valkey", State: "running", Image: "v", Networks: []string{longNetName}},
		{ID: "lonely", Name: "lonely", State: "running", Image: "l"},
	}
}

// networksModel is a model with the networks tab open and loaded.
func networksModel(f *fakeNetworks) model {
	m := newTestModel()
	cols := []table.Column{{Title: "Networks", Width: 10}, {Title: "", Width: 15}}
	m.networkTable = table.New(table.WithColumns(cols))
	m.resize(120, 40)
	m.getContainer = fakeContainerDetails
	m.listNetworks = f.list
	m.setContainers(netContainers())
	m.setImages(nil)
	m.focusPane(paneImages)
	m.switchPane2Tab(int(tabNetworks))
	return feedNet(m, listNetworksCmd(m.netGen, f.list))
}

// feedNet runs a command and hands the network messages back to the model.
func feedNet(m model, cmd tea.Cmd) model {
	for _, msg := range runCmd(cmd, time.Second) {
		if _, ok := msg.(networksListMsg); ok {
			next, _ := m.Update(msg)
			m = next.(model)
		}
	}
	return m
}

func netRows(m model) []string {
	var out []string
	for _, r := range m.networkTable.Rows() {
		out = append(out, r[0]+"|"+r[1])
	}
	return out
}

func netCursorName(m model) string {
	if n, ok := m.selectedNetwork(); ok {
		return n.Name
	}
	return ""
}

func selectNetwork(m model, name string) model {
	for i, n := range m.networks {
		if n.Name == name {
			m.networkTable.SetCursor(i)
		}
	}
	return m
}

// bothModel has volumes and networks fakes and starts on the given tab.
func bothModel(start pane2Tab) (model, *fakeVolumes, *fakeNetworks) {
	fv := &fakeVolumes{all: sampleVolumes()}
	fn := &fakeNetworks{all: sampleNetworks()}
	m := networksModel(fn)
	m.listVolumes = fv.list
	m.volumeTable = volumesModel(fv).volumeTable
	m.setContainers(netContainers())
	m.setVolumes(sampleVolumes())
	fv.listCalls, fn.listCalls = 0, 0
	m.pane2 = start
	m.focusPane(paneImages)
	return m, fv, fn
}

func TestNetworkUsersIsPureSortedAndAnyState(t *testing.T) {
	cs := []container.Container{
		{ID: "z", State: "running", Networks: []string{"n"}},
		{ID: "a", State: "stopped", Networks: []string{"x", "n"}},
		{ID: "m", State: "running", Networks: []string{"w"}},
		{ID: "none", State: "running"},
	}
	before := fmt.Sprint(cs)
	if got := strings.Join(networkUsers(cs, "n"), ","); got != "a,z" {
		t.Errorf("users of n = %q", got)
	}
	if got := networkUsers(cs, "nobody"); len(got) != 0 {
		t.Errorf("users of nobody = %v", got)
	}
	if got := networkUsers(nil, "n"); len(got) != 0 {
		t.Errorf("no containers: %v", got)
	}
	if fmt.Sprint(cs) != before {
		t.Error("networkUsers must not reorder its input")
	}
}

func TestPane2TabsCycleThroughThreeTabsFromEveryStart(t *testing.T) {
	order := []pane2Tab{tabImages, tabVolumes, tabNetworks}
	for i, start := range order {
		for _, tc := range []struct {
			name string
			msg  tea.Msg
			want pane2Tab
		}{
			{"]", key("]"), order[(i+1)%3]},
			{"[", key("["), order[(i+2)%3]},
		} {
			m, _, _ := bothModel(start)
			got, _ := press(t, m, tc.msg)
			if got.pane2 != tc.want || got.focus != paneImages {
				t.Errorf("%s from %v: pane2=%v focus=%d, want %v", tc.name, start, got.pane2, got.focus, tc.want)
			}
		}
	}
	// ] three times is a full turn: Images -> Volumes -> Networks -> Images
	m, _, _ := bothModel(tabImages)
	var seq []pane2Tab
	for i := 0; i < 3; i++ {
		m, _ = press(t, m, key("]"))
		seq = append(seq, m.pane2)
	}
	if !reflect.DeepEqual(seq, []pane2Tab{tabVolumes, tabNetworks, tabImages}) {
		t.Errorf("sequence = %v", seq)
	}
	// and [ goes the other way round
	seq = nil
	for i := 0; i < 3; i++ {
		m, _ = press(t, m, key("["))
		seq = append(seq, m.pane2)
	}
	if !reflect.DeepEqual(seq, []pane2Tab{tabNetworks, tabVolumes, tabImages}) {
		t.Errorf("reverse sequence = %v", seq)
	}
}

func TestPane2TabKeysFollowTheFocusedTableAndOnlyPane2(t *testing.T) {
	m, _, _ := bothModel(tabVolumes)
	m, _ = press(t, m, key("]"))
	if m.pane2 != tabNetworks || !m.networkTable.Focused() || m.volumeTable.Focused() || m.imageTable.Focused() {
		t.Errorf("networks must own the keyboard: %v", m.pane2)
	}
	m, _ = press(t, m, key("]"))
	if m.pane2 != tabImages || !m.imageTable.Focused() || m.networkTable.Focused() {
		t.Errorf("images must own the keyboard: %v", m.pane2)
	}
	// with the focus elsewhere pane 2 does not move
	for _, start := range []pane2Tab{tabImages, tabVolumes, tabNetworks} {
		for _, k := range []string{"[", "]"} {
			m, fv, fn := bothModel(start)
			m.focusPane(paneContainers)
			got, cmd := press(t, m, key(k))
			if got.pane2 != start || cmd != nil || got.focus != paneContainers || fv.listCalls+fn.listCalls != 0 {
				t.Errorf("%s from %v with focus on pane 1 changed pane 2", k, start)
			}
		}
	}
	// pane 3 showing a container: [ ] still cycle the container tabs
	d := runningModel()
	d.getContainer = fakeContainerDetails
	d.pane2 = tabNetworks
	d.focusPane(paneInfo)
	got, _ := press(t, d, key("]"))
	if got.containerTab != containerLogsTab || got.pane2 != tabNetworks {
		t.Errorf("tab=%s pane2=%v", got.containerTab, got.pane2)
	}
	got.stopLogs()
}

func TestSwitchingToTabsRunsTheirLazyLoadOncePerSwitch(t *testing.T) {
	m, fv, fn := bothModel(tabImages)
	m, cmd := press(t, m, key("]")) // volumes
	if cmd == nil || fv.listCalls != 0 {
		t.Fatalf("volumes load must be a command: cmd=%v calls=%d", cmd != nil, fv.listCalls)
	}
	m = feedVol(m, cmd)
	m, cmd = press(t, m, key("]")) // networks
	if cmd == nil || fn.calls() != 0 {
		t.Fatalf("networks load must be a command: cmd=%v calls=%d", cmd != nil, fn.calls())
	}
	m = feedNet(m, cmd)
	if fv.listCalls != 1 || fn.calls() != 1 {
		t.Errorf("after the first turn: volumes=%d networks=%d", fv.listCalls, fn.calls())
	}
	m, cmd = press(t, m, key("]")) // images: nothing to load
	if cmd != nil || fv.listCalls != 1 || fn.calls() != 1 {
		t.Errorf("images must not load anything: cmd=%v volumes=%d networks=%d", cmd != nil, fv.listCalls, fn.calls())
	}
	m, cmd = press(t, m, key("[")) // networks again
	m = feedNet(m, cmd)
	m, cmd = press(t, m, key("[")) // volumes again, coming from networks
	m = feedVol(m, cmd)
	if fv.listCalls != 2 || fn.calls() != 2 {
		t.Errorf("after coming back: volumes=%d networks=%d", fv.listCalls, fn.calls())
	}
	// switching to the tab already shown loads nothing
	if cmd := m.switchPane2Tab(int(tabVolumes)); cmd != nil {
		t.Error("the active tab must not reload")
	}
}

func TestNetworksTabLoadingErrorEmptyAndStaleStates(t *testing.T) {
	// loading text until the answer arrives
	fn := &fakeNetworks{all: sampleNetworks()}
	m, _, _ := bothModel(tabVolumes)
	m.listNetworks = fn.list
	m.setNetworks(nil) // nothing known yet: the loading row shows
	m, cmd := press(t, m, key("]"))
	if got := netRows(m); len(got) != 1 || !strings.HasPrefix(got[0], "Loading networks...") {
		t.Errorf("while loading: %v", got)
	}
	m = feedNet(m, cmd)
	if len(m.networks) != 4 || len(m.networkTable.Rows()) != 4 {
		t.Errorf("loaded: %d networks, %d rows", len(m.networks), len(m.networkTable.Rows()))
	}

	// error: info box and a short row
	fe := &fakeNetworks{listErr: errors.New("boom")}
	e, _, _ := bothModel(tabVolumes)
	e.listNetworks = fe.list
	e.setNetworks(nil)
	e, cmd = press(t, e, key("]"))
	e = feedNet(e, cmd)
	if !strings.Contains(e.infoBox, "Error listing networks: boom") || e.source != paneNetworks {
		t.Errorf("info = %q source=%d", e.infoBox, e.source)
	}
	if got := netRows(e); len(got) != 1 || !strings.HasPrefix(got[0], "Could not list networks") {
		t.Errorf("error rows: %v", got)
	}

	// empty list: dimmed message row, no crash on enter
	f0 := &fakeNetworks{}
	z, _, _ := bothModel(tabVolumes)
	z.listNetworks = f0.list
	z, cmd = press(t, z, key("]"))
	z = feedNet(z, cmd)
	if got := netRows(z); len(got) != 1 || !strings.HasPrefix(got[0], "No networks") {
		t.Errorf("empty rows: %v", got)
	}
	z, _ = press(t, z, kt(tea.KeyEnter))
	if z.infoBox != "No network selected" || z.source != paneNetworks {
		t.Errorf("enter on empty: %q source=%d", z.infoBox, z.source)
	}

	// a stale answer (older generation) is ignored
	s, _, _ := bothModel(tabNetworks)
	before := netRows(s)
	next, _ := s.Update(networksListMsg{gen: s.netGen - 1, networks: []network.Network{{Name: "stale"}}})
	if got := next.(model); !reflect.DeepEqual(netRows(got), before) || len(got.networks) != 4 {
		t.Errorf("stale answer applied: %v", netRows(got))
	}
	next, _ = s.Update(networksListMsg{gen: s.netGen - 1, err: errors.New("late")})
	if got := next.(model); got.netErr != "" || got.infoBox != s.infoBox {
		t.Error("stale error applied")
	}
	// a nil injected function is an error, never a call
	n, _, _ := bothModel(tabVolumes)
	n.listNetworks = nil
	n, cmd = press(t, n, key("]"))
	n = feedNet(n, cmd)
	if !strings.Contains(n.infoBox, "Error listing networks") {
		t.Errorf("nil list: %q", n.infoBox)
	}
}

func TestNetworkRowsShowUseAndSubnetFromLiveContainers(t *testing.T) {
	f := &fakeNetworks{all: sampleNetworks()}
	m := networksModel(f)
	want := []string{
		"● default|192.168.64.0/24",
		"○ platform|192.168.65.0/24",
		"● platform_network|192.168.67.0/24",
		"● " + longNetName + "|192.168.66.0/24",
	}
	if got := netRows(m); !reflect.DeepEqual(got, want) {
		t.Fatalf("rows = %q\nwant %q", got, want)
	}
	// the cursor stays while the containers change, without reloading the list
	m = selectNetwork(m, "platform_network")
	calls := f.calls()
	m.setContainers(append(netContainers()[:2:2], container.Container{ID: "n", State: "running", Networks: []string{"platform"}}))
	want = []string{
		"● default|192.168.64.0/24",
		"● platform|192.168.65.0/24",
		"○ platform_network|192.168.67.0/24",
		"○ " + longNetName + "|192.168.66.0/24",
	}
	if got := netRows(m); !reflect.DeepEqual(got, want) {
		t.Errorf("after the containers changed: %q", got)
	}
	if netCursorName(m) != "platform_network" || f.calls() != calls {
		t.Errorf("cursor=%q calls=%d", netCursorName(m), f.calls())
	}
	// a container that stops stays a user (stopped containers count)
	cs := netContainers()
	cs[0].State = "stopped"
	m.setContainers(cs)
	if got := netRows(m)[0]; got != "● default|192.168.64.0/24" {
		t.Errorf("default after stop = %q", got)
	}
}

func TestNetworkHeaderCountsUnused(t *testing.T) {
	m := networksModel(&fakeNetworks{all: sampleNetworks()})
	if got := m.networkTable.Columns()[0].Title; got != "Name · 1 unused" {
		t.Errorf("title = %q", got)
	}
	cs := netContainers()
	cs = append(cs, container.Container{ID: "g", State: "running", Networks: []string{"platform"}})
	m.setContainers(cs)
	if got := m.networkTable.Columns()[0].Title; got != "Name" {
		t.Errorf("all in use: title = %q", got)
	}
	m.setContainers(nil)
	if got := m.networkTable.Columns()[0].Title; got != "Name · 4 unused" {
		t.Errorf("none in use: title = %q", got)
	}
}

func TestNetworkColumnsKeepTheNameAtAnyWidth(t *testing.T) {
	for inner := 2; inner <= 200; inner++ {
		cols := networkColumns([]table.Column{{Title: "Name", Width: 1}, {Title: "", Width: 1}}, inner)
		if cols[0].Width < 1 || cols[1].Width < 1 {
			t.Fatalf("inner=%d: widths %d %d", inner, cols[0].Width, cols[1].Width)
		}
		if inner >= 28 {
			if cols[0].Width+cols[1].Width+4 != inner || cols[0].Width < 12 {
				t.Fatalf("inner=%d: widths %d %d", inner, cols[0].Width, cols[1].Width)
			}
		}
		if inner >= 40 && cols[1].Width != 15 {
			t.Errorf("inner=%d: the subnet must show in full, got %d", inner, cols[1].Width)
		}
	}
}

func TestNetworksViewTruncatesLongNamesAndShowsMarkers(t *testing.T) {
	m, _, _ := bothModel(tabNetworks)
	for _, size := range [][2]int{{40, 10}, {80, 24}, {120, 40}, {200, 60}} {
		m.resize(size[0], size[1])
		out := m.View()
		if w, h := lipgloss.Width(out), lipgloss.Height(out); w != size[0] || h != size[1] {
			t.Errorf("%v: %dx%d", size, w, h)
		}
	}
	m.resize(80, 24)
	_, _, topH, _ := m.layout()
	var all []string
	for y := topH; y < m.height; y++ {
		all = append(all, leftLine(m, y))
	}
	text := strings.Join(all, "\n")
	for _, want := range []string{"┏━Images━Volumes━Networks", "Name · 1", "● default", "○ platform", "192.168.64.0", "192.168.67.0", "…"} {
		if !strings.Contains(text, want) {
			t.Errorf("left column lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, longNetName) {
		t.Error("the long name must be cut with an ellipsis")
	}
	// wide enough: header and subnets in full
	m.resize(200, 60)
	_, _, topH, _ = m.layout()
	wide := leftLine(m, topH+1) + leftLine(m, topH+2) + leftLine(m, topH+3)
	if !strings.Contains(wide, "Name · 1 unused") || !strings.Contains(wide, "192.168.64.0/24") {
		t.Errorf("wide left column: %q", wide)
	}
}

func TestBorderTabsLineSpansMatchTheRenderedLineWithThreeLabels(t *testing.T) {
	tabs := []string{"Images", "Volumes", "Networks"}
	for w := 1; w <= 80; w++ {
		for active := 0; active < 3; active++ {
			line := ansi.Strip(borderTabsLine(w, tabs, active, true))
			if lipgloss.Width(line) != w {
				t.Fatalf("w=%d active=%d: width %d", w, active, lipgloss.Width(line))
			}
			for _, sp := range borderTabSpans(w, tabs, active) {
				got := ansi.Truncate(ansi.TruncateLeft(line, sp.start, ""), sp.end-sp.start, "")
				if got != sp.text || sp.end > w-1 || sp.start < 1 {
					t.Fatalf("w=%d active=%d: span %+v draws %q in %q", w, active, sp, got, line)
				}
			}
		}
	}
	if got := ansi.Strip(borderTabsLine(30, tabs, 2, true)); got != "┏━Images━Volumes━Networks━━━━┓" {
		t.Errorf("30 wide = %q", got)
	}
	// the narrowest real left column fits the three labels in full
	if got := len(borderTabSpans(30, tabs, 0)); got != 3 {
		t.Errorf("spans at the minimum left width = %d", got)
	}
}

func TestEachOfTheThreeTabsIsHighlightedWhenActive(t *testing.T) {
	withANSI256(t)
	tabs := []string{"Images", "Volumes", "Networks"}
	for active := range tabs {
		line := borderTabsLine(40, tabs, active, true)
		for i, label := range tabs {
			at := strings.Index(line, label)
			if at < 0 {
				t.Fatalf("%s not drawn", label)
			}
			styled := strings.Contains(line[strings.LastIndex(line[:at], "\x1b["):at], "48;5;57")
			if styled != (i == active) {
				t.Errorf("active=%d label=%s highlighted=%v", active, label, styled)
			}
		}
	}
}

func TestClickOnEachOfTheThreeLabelsSwitchesAndFocusesPane2(t *testing.T) {
	for target := range pane2Tabs {
		m, fv, fn := bothModel(tabImages)
		m.focusPane(paneContainers)
		_, _, topH, _ := m.layout()
		sp := m.pane2Spans()
		if len(sp) != 3 {
			t.Fatalf("spans = %+v", sp)
		}
		got, cmd := press(t, m, click(sp[target].start+1, topH))
		if got.pane2 != pane2Tab(target) || got.focus != paneImages {
			t.Errorf("click %s: pane2=%v focus=%d", pane2Tabs[target], got.pane2, got.focus)
		}
		if (target != 0) != (cmd != nil) {
			t.Errorf("click %s: cmd=%v", pane2Tabs[target], cmd != nil)
		}
		switch target {
		case 1:
			got = feedVol(got, cmd)
		case 2:
			got = feedNet(got, cmd)
		}
		wantV, wantN := 0, 0
		if target == 1 {
			wantV = 1
		}
		if target == 2 {
			wantN = 1
		}
		if fv.listCalls != wantV || fn.calls() != wantN {
			t.Errorf("click %s: volumes=%d networks=%d", pane2Tabs[target], fv.listCalls, fn.calls())
		}
	}
	// the rest of the border only focuses
	m, _, _ := bothModel(tabNetworks)
	_, _, topH, _ := m.layout()
	sp := m.pane2Spans()
	for _, x := range []int{0, 1, sp[0].end, sp[1].end, sp[2].end, 28} {
		m.focusPane(paneContainers)
		got, cmd := press(t, m, click(x, topH))
		if got.pane2 != tabNetworks || got.focus != paneImages || cmd != nil {
			t.Errorf("click x=%d: pane2=%v focus=%d cmd=%v", x, got.pane2, got.focus, cmd != nil)
		}
	}
	// modals and the menu block the click
	m, _, _ = bothModel(tabImages)
	m.focusPane(paneContainers)
	x := m.pane2Spans()[2].start
	c := m
	c.confirm = &confirmState{refs: []string{"x"}}
	v := m
	v.volConfirm = &volConfirmState{}
	for name, blocked := range map[string]model{"confirm": c, "volume confirm": v, "menu": openMenu(t, m)} {
		got, cmd := press(t, blocked, click(x, topH))
		if got.pane2 != tabImages || got.focus != paneContainers || cmd != nil {
			t.Errorf("%s: pane2=%v focus=%d", name, got.pane2, got.focus)
		}
	}
}

func TestEachTabKeepsItsCursorAndVolumeMarksSurviveNetworks(t *testing.T) {
	m, fv, fn := bothModel(tabVolumes)
	m = selectVolume(m, "scratch")
	m, _ = press(t, m, spaceKey())
	m, cmd := press(t, m, key("]")) // networks
	m = feedNet(m, cmd)
	m = selectNetwork(m, "platform_network")
	m, cmd = press(t, m, key("[")) // volumes, coming from networks
	m = feedVol(m, cmd)
	if volCursorName(m) != "scratch" || !m.marked["scratch"] || len(m.marked) != 1 {
		t.Errorf("volumes: cursor=%q marks=%v", volCursorName(m), m.marked)
	}
	m, cmd = press(t, m, key("]"))
	m = feedNet(m, cmd)
	if netCursorName(m) != "platform_network" {
		t.Errorf("networks cursor = %q", netCursorName(m))
	}
	if fv.listCalls != 1 || fn.calls() != 2 {
		t.Errorf("volumes=%d networks=%d", fv.listCalls, fn.calls())
	}
}

func TestFirstNetworkRowIsClickableAtTheSameYAsTheOtherTabs(t *testing.T) {
	m := tabsModel(t)
	st := table.DefaultStyles()
	st.Header = st.Header.BorderStyle(lipgloss.NormalBorder()).BorderBottom(true)
	m.imageTable.SetStyles(st)
	m.volumeTable.SetStyles(st)
	m.networkTable.SetStyles(st)
	_, _, topH, _ := m.layout()
	y := topH + 3
	m.pane2 = tabNetworks
	m.focusPane(paneImages)
	if got := leftLine(m, y); !strings.Contains(got, "default") {
		t.Fatalf("first network row not at y=%d: %q", y, got)
	}
	got, cmd := press(t, m, click(5, y+1))
	if netCursorName(got) != "platform" || got.source != paneNetworks || cmd != nil || !strings.Contains(got.infoBox, "Name: platform") {
		t.Errorf("click: sel=%q source=%d info=%q", netCursorName(got), got.source, got.infoBox)
	}
	// the header, the title border and the empty space only focus
	for _, yy := range []int{topH, topH + 1, topH + 2, m.height - 1} {
		g, _ := press(t, m, click(5, yy))
		if g.source == paneNetworks && g.infoBox != m.infoBox {
			t.Errorf("click at y=%d opened details", yy)
		}
	}
}

func TestNetworkDetailsText(t *testing.T) {
	nets := sampleNetworks()
	cs := netContainers()
	def := networkDetails(nets[0], cs)
	for _, want := range []string{"Name: default", "Role: builtin", "Status: In use by: buildkit (running), front (stopped)", "Mode: nat",
		"IPv4 subnet: 192.168.64.0/24", "IPv4 gateway: 192.168.64.1", "IPv6 subnet: fd00:aaaa:bbbb:cccc::/64", "Plugin: container-network-vmnet", "Created: ", "Labels:", "  " + builtinRoleLabel + "=builtin"} {
		if !strings.Contains(def, want) {
			t.Errorf("default lacks %q:\n%s", want, def)
		}
	}
	if strings.Contains(def, "Options:") {
		t.Error("no options, no Options line")
	}
	un := networkDetails(nets[1], cs)
	if !strings.Contains(un, "Status: Unused") || strings.Contains(un, "builtin") || strings.Contains(un, "Labels:") {
		t.Errorf("unused:\n%s", un)
	}
	// missing fields are omitted, never printed empty
	min := networkDetails(network.Network{Name: "bare"}, nil)
	if min != "Name: bare\nStatus: Unused" {
		t.Errorf("bare = %q", min)
	}
	opts := networkDetails(network.Network{Name: "o", Options: map[string]string{"mtu": "1280", "a": "1"}}, nil)
	if !strings.Contains(opts, "Options:\n  a=1\n  mtu=1280") {
		t.Errorf("options:\n%s", opts)
	}
	for _, line := range strings.Split(def+un+opts, "\n") {
		if strings.HasSuffix(line, ": ") || strings.HasSuffix(line, ":") && !strings.HasPrefix(line, "Labels") && !strings.HasPrefix(line, "Options") {
			t.Errorf("empty value printed: %q", line)
		}
	}
}

func TestEnterOnNetworkShowsDetailsAndNeverStartsContainerLoads(t *testing.T) {
	f := &fakeNetworks{all: sampleNetworks()}
	m := networksModel(f)
	calls := 0
	m.getContainer = func(id string) (container.ContainerDetails, error) { calls++; return container.ContainerDetails{}, nil }
	m.getConfig = func(id string) (string, error) { calls++; return "", nil }
	m = selectNetwork(m, "default")
	next, cmd := m.Update(kt(tea.KeyEnter))
	m = next.(model)
	if m.source != paneNetworks || m.focus != paneImages || !strings.Contains(m.infoBox, "In use by: buildkit (running), front (stopped)") {
		t.Fatalf("source=%d focus=%d info=%q", m.source, m.focus, m.infoBox)
	}
	for _, msg := range runCmd(cmd, 100*time.Millisecond) {
		next, _ := m.Update(msg)
		m = next.(model)
	}
	m.focusPane(paneInfo)
	next, cmd = m.Update(key("x"))
	m = next.(model)
	runCmd(cmd, 100*time.Millisecond)
	if calls != 0 || m.detailsKey != (detailsKey{}) || !strings.Contains(m.infoBox, "Name: default") {
		t.Errorf("container loads=%d key=%+v info=%q", calls, m.detailsKey, m.infoBox)
	}
	// the details do not follow later changes (known limit): loaded on enter
	shown := m.infoBox
	m.setContainers(nil)
	if m.infoBox != shown {
		t.Error("details must not change by themselves")
	}
}

func TestMutatingKeysDoNothingOnTheNetworksTab(t *testing.T) {
	fi := &fakeImages{all: sampleImages()}
	fv := &fakeVolumes{all: sampleVolumes()}
	m, _, _ := bothModel(tabNetworks)
	m.deleteImage, m.deleteVolumes = fi.del, fv.del
	m.listImages = fi.list
	m = selectNetwork(m, "platform")
	snapshot := ansi.Strip(m.View())
	for _, k := range []tea.Msg{key("d"), key("p"), spaceKey(), tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}, key("u"), key("s"), key("r"), key("v")} {
		got, cmd := press(t, m, k)
		if cmd != nil || got.confirm != nil || got.volConfirm != nil || got.deleting || len(got.marked) != 0 ||
			got.pane2 != tabNetworks || netCursorName(got) != "platform" || got.focus != paneImages ||
			got.infoBox != m.infoBox || got.source != m.source || len(got.pending) != 0 || ansi.Strip(got.View()) != snapshot {
			t.Errorf("key %v changed something on the networks tab", k)
		}
	}
	if len(fi.deletedRefs()) != 0 || len(fv.calls()) != 0 {
		t.Errorf("a delete ran: images=%v volumes=%v", fi.deletedRefs(), fv.calls())
	}
}

func TestMenuNetworksSectionHasOnlyReadOnlyRows(t *testing.T) {
	m := menuModels(t)["networks"]
	m.resize(120, 60)
	var keys []string
	for _, it := range buildMenuItems(m, "") {
		if !it.header && it.cmd.section == "Networks" {
			keys = append(keys, it.cmd.keys+"="+it.cmd.desc)
		}
	}
	want := []string{"enter=Load details of the selection", "[=Previous tab", "]=Next tab", "click tab=Click a tab to switch", "↑/↓=Move selection", "click=Click a row to select it and load its details"}
	if !reflect.DeepEqual(keys, want) {
		t.Errorf("networks rows = %q", keys)
	}
	out := menuText(openMenu(t, m))
	for _, bad := range []string{"Mark", "Delete", "Collapse", "Images / Volumes"} {
		if strings.Contains(out, bad) {
			t.Errorf("networks menu shows %q", bad)
		}
	}
	for _, c := range commands {
		if c.keys == "v" {
			t.Errorf("registry lists v: %+v", c)
		}
		if strings.Contains(c.desc, "(Images / Volumes)") {
			t.Errorf("tab row is not generic: %q", c.desc)
		}
	}
	// the Images and Volumes contexts keep their own rows and never list network rows
	for _, name := range []string{"images", "volumes", "containers"} {
		for _, it := range buildMenuItems(menuModels(t)[name], "") {
			if !it.header && it.cmd.section == "Networks" {
				t.Errorf("%s lists a Networks row", name)
			}
		}
	}
}

func TestMenuEnterOnNextTabFromVolumesGoesToNetworksAndLoads(t *testing.T) {
	fn := &fakeNetworks{all: sampleNetworks()}
	m, _, _ := bothModel(tabVolumes)
	m.listNetworks = fn.list
	m = openMenu(t, m)
	m = goTo(t, m, "]", "Next tab")
	next, cmd := m.Update(kt(tea.KeyEnter))
	m = next.(model)
	if m.menu != nil || m.pane2 != tabNetworks || m.focus != paneImages || cmd == nil {
		t.Fatalf("menu=%v pane2=%v focus=%d cmd=%v", m.menu != nil, m.pane2, m.focus, cmd != nil)
	}
	m = feedNet(m, cmd)
	if len(m.networks) != 4 || fn.calls() != 1 {
		t.Errorf("networks=%d calls=%d", len(m.networks), fn.calls())
	}
}

// --- lazygit-style panel navigation ---
//
// h/shift+tab and l/tab move the focus between the three panels
// (wrapping), 1/2/3/0 jump, esc goes back from the details panel, and [ / ]
// are the only tab keys.

type navKey struct {
	name string
	msg  tea.Msg
}

var (
	navPrevKeys = []navKey{{"h", key("h")}, {"shift+tab", kt(tea.KeyShiftTab)}}
	navNextKeys = []navKey{{"l", key("l")}, {"tab", kt(tea.KeyTab)}}
	pane2Tabs3  = []pane2Tab{tabImages, tabVolumes, tabNetworks}
)

// navFix is a model with fake CLIs whose calls are counted.
type navFix struct {
	m  model
	fd *fakeDetails
	fv *fakeVolumes
	fn *fakeNetworks
}

// navSnap is everything a pure focus move must leave untouched.
type navSnap struct {
	Source             pane
	Pane2              pane2Tab
	CTab, Info         string
	Cursors            [4]int
	Key                detailsKey
	Vol, Net, Det, Cfg int
	LogOff, CfgOff     int
	LogView, CfgView   string
	Menu, Confirm      bool
}

func (f navFix) snap(m model) navSnap {
	return navSnap{
		Source: m.source, Pane2: m.pane2, CTab: m.containerTab, Info: m.infoBox,
		Cursors: [4]int{m.containersTable.Cursor(), m.imageTable.Cursor(), m.volumeTable.Cursor(), m.networkTable.Cursor()},
		Key:     m.detailsKey,
		Vol:     f.fv.listCalls, Net: f.fn.calls(), Det: len(f.fd.infoCalls()), Cfg: len(f.fd.cfgCalls()),
		LogOff: m.logsViewport.YOffset, CfgOff: m.cfgViewport.YOffset,
		LogView: m.logsViewport.View(), CfgView: m.cfgViewport.View(),
		Menu: m.menu != nil, Confirm: m.confirm != nil || m.volConfirm != nil,
	}
}

// navModel builds a settled model: pane 2 on p2, the container tab ct, and,
// with open, the details panel showing the selected resource of pane 2.
func navModel(t *testing.T, p2 pane2Tab, ct string, open bool) navFix {
	t.Helper()
	m, fv, fn := bothModel(p2)
	fd := &fakeDetails{}
	m.getContainer = fd.details
	m.getConfig = fd.config
	m.containerTab = ct
	m.source = paneContainers
	next, cmd := m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m = settle(next.(model), cmd)
	var lines []string
	for i := 0; i < 200; i++ {
		lines = append(lines, fmt.Sprintf("log line %d", i))
	}
	m.appendLogs(lines)
	m.logsViewport.SetYOffset(30)
	m.cfgViewport.SetYOffset(2)
	if open {
		m.focusPane(paneImages)
		m, _ = press(t, m, kt(tea.KeyEnter))
	}
	return navFix{m: m, fd: fd, fv: fv, fn: fn}
}

func visibleTableFocused(m model) pane {
	switch {
	case m.containersTable.Focused():
		return paneContainers
	case m.imageTable.Focused() || m.volumeTable.Focused() || m.networkTable.Focused():
		return paneImages
	}
	return paneInfo
}

func TestPanelKeysOnlyMoveTheFocusAndWrap(t *testing.T) {
	for _, p2 := range pane2Tabs3 {
		for _, ct := range containerTabs {
			for _, open := range []bool{false, true} {
				fx := navModel(t, p2, ct, open)
				for from := pane(0); from < paneCount; from++ {
					for _, c := range []struct {
						keys []navKey
						step int
					}{{navNextKeys, 1}, {navPrevKeys, -1}} {
						for _, k := range c.keys {
							name := fmt.Sprintf("pane2=%d/tab=%s/open=%v/from=%d/%s", p2, ct, open, from, k.name)
							t.Run(name, func(t *testing.T) {
								base := fx.m
								base.focusPane(from)
								want := pane((int(from) + c.step + int(paneCount)) % int(paneCount))
								got, cmd := press(t, base, k.msg)
								if got.focus != want || visibleTableFocused(got) != want {
									t.Errorf("focus = %d (table focus %d), want %d", got.focus, visibleTableFocused(got), want)
								}
								if cmd != nil {
									t.Error("moving the focus must not return a command")
								}
								if a, b := fx.snap(base), fx.snap(got); !reflect.DeepEqual(a, b) {
									t.Errorf("something besides the focus changed:\nbefore %+v\nafter  %+v", a, b)
								}
							})
						}
					}
				}
			}
		}
	}
}

func TestLeftRightAreNotTabKeysAnywhere(t *testing.T) {
	for _, p2 := range pane2Tabs3 {
		for _, ct := range containerTabs {
			fx := navModel(t, p2, ct, false)
			for from := pane(0); from < paneCount; from++ {
				for _, k := range []tea.Msg{kt(tea.KeyLeft), kt(tea.KeyRight)} {
					base := fx.m
					base.focusPane(from)
					got, _ := press(t, base, k)
					if got.pane2 != p2 || got.containerTab != ct || got.source != paneContainers {
						t.Errorf("pane2=%d tab=%s from %d: key %v changed pane2=%d tab=%s source=%d", p2, ct, from, k, got.pane2, got.containerTab, got.source)
					}
				}
			}
		}
	}
}

// arrowKeys are the keys that used to move the focus between panels. They have
// no binding now: pressing them must be a no-op everywhere.
var arrowKeys = []navKey{{"left", kt(tea.KeyLeft)}, {"right", kt(tea.KeyRight)}}

// longArrowFixture fills the logs and the Config viewports with lines much
// wider than the pane, so they are wrapped and have a scrollbar.
func longArrowFixture(t *testing.T, p2 pane2Tab, ct string, open bool) navFix {
	t.Helper()
	fx := navModel(t, p2, ct, open)
	long := strings.Repeat("0123456789abcdef ", 30)
	var lines []string
	for i := 0; i < 80; i++ {
		lines = append(lines, fmt.Sprintf("%d %s", i, long))
	}
	fx.m.appendLogs(lines)
	fx.m.logsViewport.SetYOffset(7)
	var cfg strings.Builder
	cfg.WriteString("{\n")
	for i := 0; i < 80; i++ {
		fmt.Fprintf(&cfg, "  \"key%d\": \"%s\",\n", i, long)
	}
	cfg.WriteString("  \"end\": 1\n}")
	fx.m.applyConfig(fx.m.cfgID, cfg.String(), nil)
	fx.m.cfgViewport.SetYOffset(5)
	return fx
}

func TestArrowKeysAreNotPanelNavigation(t *testing.T) {
	for _, p2 := range pane2Tabs3 {
		for _, ct := range containerTabs {
			for _, open := range []bool{false, true} {
				fx := longArrowFixture(t, p2, ct, open)
				for from := pane(0); from < paneCount; from++ {
					for _, k := range arrowKeys {
						name := fmt.Sprintf("pane2=%d/tab=%s/open=%v/from=%d/%s", p2, ct, open, from, k.name)
						t.Run(name, func(t *testing.T) {
							base := fx.m
							base.focusPane(from)
							got, cmd := press(t, base, k.msg)
							if got.focus != from || visibleTableFocused(got) != from {
								t.Errorf("focus changed from %d to %d (table focus %d) with key %s", from, got.focus, visibleTableFocused(got), k.name)
							}
							if got.pane2 != base.pane2 || got.containerTab != base.containerTab || got.source != base.source {
								t.Errorf("pane2/tab/source changed with key %s", k.name)
							}
							if cmd != nil {
								t.Errorf("key %s returned a command", k.name)
							}
							if a, b := fx.snap(base), fx.snap(got); !reflect.DeepEqual(a, b) {
								t.Errorf("state changed:\nbefore %+v\nafter  %+v", a, b)
							}
							if base.View() != got.View() {
								t.Errorf("View changed with key %s", k.name)
							}
						})
					}
				}
			}
		}
	}
}

func TestArrowKeysNeverScrollLogsOrConfigHorizontally(t *testing.T) {
	for _, ct := range []string{containerLogsTab, containerConfigTab} {
		fx := longArrowFixture(t, tabImages, ct, false)
		fx.m.focusPane(paneInfo)
		if ct == containerLogsTab && fx.m.logsViewport.TotalLineCount() <= fx.m.logsViewport.Height {
			t.Fatal("setup: logs must overflow the viewport")
		}
		if ct == containerConfigTab && fx.m.cfgViewport.TotalLineCount() <= fx.m.cfgViewport.Height {
			t.Fatal("setup: config must overflow the viewport")
		}
		view := fx.m.View()
		cur := fx.m
		for i := 0; i < 5; i++ {
			for _, k := range arrowKeys {
				var cmd tea.Cmd
				cur, cmd = press(t, cur, k.msg)
				if cmd != nil {
					t.Errorf("%s: %s returned a command", ct, k.name)
				}
			}
		}
		if cur.View() != view {
			t.Errorf("%s: View changed after pressing the arrows", ct)
		}
		if cur.focus != paneInfo || cur.logsViewport.YOffset != fx.m.logsViewport.YOffset || cur.cfgViewport.YOffset != fx.m.cfgViewport.YOffset {
			t.Errorf("%s: focus=%d offsets %d/%d", ct, cur.focus, cur.logsViewport.YOffset, cur.cfgViewport.YOffset)
		}
	}
}

func TestArrowKeysAreInertWithMenuFilterAndConfirm(t *testing.T) {
	ms := menuModels(t)
	for _, name := range []string{"containers", "images", "details-cont"} {
		m := openMenu(t, ms[name])
		m, _ = press(t, m, key("/"))
		m = typeText(t, m, "ab")
		for _, k := range arrowKeys {
			got, cmd := press(t, m, k.msg)
			if got.menu == nil || got.menu.filter != "ab" || !got.menu.filtering || got.focus != m.focus || cmd != nil {
				t.Errorf("%s: %s in the menu filter changed something (filter=%q)", name, k.name, got.menu.filter)
			}
		}
	}
	fi := &fakeImages{all: sampleImages()}
	m, _ := press(t, selectImage(imagesModel(fi), sampleImages()[1].Reference), key("d"))
	if m.confirm == nil {
		t.Fatal("setup: confirm expected")
	}
	for _, k := range arrowKeys {
		got, cmd := press(t, m, k.msg)
		if got.confirm == nil || got.focus != m.focus || cmd != nil {
			t.Errorf("%s with a confirm open changed something", k.name)
		}
	}
}

func TestMenuNeverPresentsArrowsAsNavigation(t *testing.T) {
	for name, m := range menuModels(t) {
		for _, it := range buildMenuItems(m, "") {
			if it.header {
				continue
			}
			text := strings.ToLower(it.cmd.keys + " " + it.cmd.desc)
			for _, bad := range []string{"←", "→", "left", "right"} {
				if strings.Contains(text, bad) {
					t.Errorf("%s: row %q %q mentions %q", name, it.cmd.keys, it.cmd.desc, bad)
				}
			}
		}
		if strings.ContainsAny(menuText(openMenu(t, m)), "←→") {
			t.Errorf("%s: the open menu draws an arrow glyph", name)
		}
	}
}

func TestPanelKeysNeverScrollTheDetailsViewports(t *testing.T) {
	for _, ct := range []string{containerLogsTab, containerConfigTab} {
		fx := navModel(t, tabImages, ct, false)
		fx.m.focusPane(paneInfo)
		before := fx.snap(fx.m)
		if ct == containerLogsTab && before.LogOff == 0 || ct == containerConfigTab && before.CfgOff == 0 {
			t.Fatalf("%s: setup must leave the viewport scrolled (%+v)", ct, before.LogOff)
		}
		for _, k := range []tea.Msg{key("h"), key("l")} {
			got, _ := press(t, fx.m, k)
			if got.focus == paneInfo {
				t.Errorf("%s: %v must leave the details panel", ct, k)
			}
			if after := fx.snap(got); !reflect.DeepEqual(before, after) {
				t.Errorf("%s: %v changed the viewport or state:\n%+v\n%+v", ct, k, before, after)
			}
		}
	}
}

func TestDigitsJumpToPanels(t *testing.T) {
	want := map[string]pane{"1": paneContainers, "2": paneImages, "3": paneInfo, "0": paneInfo}
	for _, p2 := range pane2Tabs3 {
		for _, ct := range containerTabs {
			fx := navModel(t, p2, ct, false)
			for from := pane(0); from < paneCount; from++ {
				for _, d := range []string{"1", "2", "3", "0"} {
					base := fx.m
					base.focusPane(from)
					got, cmd := press(t, base, key(d))
					if got.focus != want[d] || visibleTableFocused(got) != want[d] {
						t.Errorf("pane2=%d tab=%s: %s from %d -> focus %d, want %d", p2, ct, d, from, got.focus, want[d])
					}
					if cmd != nil {
						t.Errorf("%s from %d: no command expected (same panel = no-op, move = focus only)", d, from)
					}
					if a, b := fx.snap(base), fx.snap(got); !reflect.DeepEqual(a, b) {
						t.Errorf("%s from %d: more than the focus changed:\n%+v\n%+v", d, from, a, b)
					}
				}
			}
		}
	}
}

func TestEscFromDetailsClearsSelectionFirstThenReturnsToTheSourcePanel(t *testing.T) {
	var copied []string
	m := copyModel(&copied)
	m.appendLogs([]string{"hello world"})
	m.focusPane(paneInfo)
	x0, y0 := m.logOrigin()
	m, _ = send(m, click(x0, y0), motion(x0+4, y0))
	if !m.logSel {
		t.Fatal("setup: selection expected")
	}
	m, _ = press(t, m, kt(tea.KeyEsc))
	if m.logSel || m.focus != paneInfo {
		t.Errorf("first esc: sel=%v focus=%d, want selection cleared and focus kept", m.logSel, m.focus)
	}
	m, _ = press(t, m, kt(tea.KeyEsc))
	if m.focus != paneContainers || !m.containersTable.Focused() {
		t.Errorf("second esc: focus=%d, want containers", m.focus)
	}
}

func TestEscFromDetailsGoesBackToThePanelThatFeedsIt(t *testing.T) {
	build := map[string]func() (model, pane, pane2Tab){
		"container": func() (model, pane, pane2Tab) {
			m := runningModel()
			m.getContainer = fakeContainerDetails
			m, _ = press(t, m, kt(tea.KeyEnter))
			return m, paneContainers, tabImages
		},
		"image": func() (model, pane, pane2Tab) {
			m := imagesModel(&fakeImages{all: sampleImages()})
			m, _ = press(t, m, kt(tea.KeyEnter))
			return m, paneImages, tabImages
		},
		"volume": func() (model, pane, pane2Tab) {
			m := volumesModel(&fakeVolumes{all: sampleVolumes()})
			m, _ = press(t, m, kt(tea.KeyEnter))
			return m, paneImages, tabVolumes
		},
		"network": func() (model, pane, pane2Tab) {
			m := networksModel(&fakeNetworks{all: sampleNetworks()})
			m, _ = press(t, m, kt(tea.KeyEnter))
			return m, paneImages, tabNetworks
		},
	}
	for name, mk := range build {
		m, back, tab := mk()
		m.focusPane(paneInfo)
		src, info, ctab := m.source, m.infoBox, m.containerTab
		got, cmd := press(t, m, kt(tea.KeyEsc))
		if got.focus != back || visibleTableFocused(got) != back {
			t.Errorf("%s: esc -> focus %d, want %d", name, got.focus, back)
		}
		if cmd != nil || got.source != src || got.infoBox != info || got.pane2 != tab || got.containerTab != ctab {
			t.Errorf("%s: esc must only move the focus (cmd=%v source=%d pane2=%d)", name, cmd != nil, got.source, got.pane2)
		}
	}
}

func TestEscDoesNothingOnListPanels(t *testing.T) {
	for name, m := range map[string]model{
		"containers": runningModel(),
		"images":     imagesModel(&fakeImages{all: sampleImages()}),
	} {
		m.getContainer = fakeContainerDetails
		m, _ = press(t, m, key("x")) // absorb the initial details sync, unrelated to esc
		got, cmd := press(t, m, kt(tea.KeyEsc))
		if got.focus != m.focus || cmd != nil || got.source != m.source || got.infoBox != m.infoBox || got.pane2 != m.pane2 || got.containerTab != m.containerTab {
			t.Errorf("%s: esc must do nothing (focus %d -> %d)", name, m.focus, got.focus)
		}
	}
}

func TestEscKeepsClosingMenuAndCancellingConfirm(t *testing.T) {
	m := runningModel()
	m.getContainer = fakeContainerDetails
	m.focusPane(paneInfo)
	m = openMenu(t, m)
	m, _ = press(t, m, kt(tea.KeyEsc))
	if m.menu != nil || m.focus != paneInfo {
		t.Errorf("menu esc: menu=%v focus=%d, want closed menu and focus kept", m.menu != nil, m.focus)
	}
	im := selectImage(imagesModel(&fakeImages{all: sampleImages()}), sampleImages()[1].Reference)
	im, _ = press(t, im, key("d"))
	if im.confirm == nil {
		t.Fatal("setup: confirm expected")
	}
	im, _ = press(t, im, kt(tea.KeyEsc))
	if im.confirm != nil || im.focus != paneImages {
		t.Errorf("confirm esc: confirm=%v focus=%d", im.confirm != nil, im.focus)
	}
}

func TestBracketsFromContainersPanelCycleContainerTabsOnly(t *testing.T) {
	for _, tc := range []struct {
		k    string
		want []string
	}{
		{"]", []string{containerLogsTab, containerStatsTab, containerConfigTab, containerInfoTab}},
		{"[", []string{containerConfigTab, containerStatsTab, containerLogsTab, containerInfoTab}},
	} {
		fx := navModel(t, tabVolumes, containerInfoTab, true) // details show a volume (source != containers)
		m := fx.m
		m.focusPane(paneContainers)
		if m.source == paneContainers {
			t.Fatal("setup: details must show a resource of pane 2")
		}
		var seen []string
		for range tc.want {
			m, _ = press(t, m, key(tc.k))
			seen = append(seen, m.containerTab)
			if m.source != paneContainers || m.focus != paneContainers || m.pane2 != tabVolumes {
				t.Errorf("%s: source=%d focus=%d pane2=%d, want containers/containers/volumes", tc.k, m.source, m.focus, m.pane2)
			}
		}
		if !reflect.DeepEqual(seen, tc.want) {
			t.Errorf("%s from pane 1: %v, want %v", tc.k, seen, tc.want)
		}
		if fx.fv.listCalls != 0 || fx.fn.calls() != 0 {
			t.Errorf("%s from pane 1 must not touch pane 2's lists", tc.k)
		}
	}
}

func TestBracketsFromPane2CycleItsTabsAndKeepTheContainerTab(t *testing.T) {
	for i, start := range pane2Tabs3 {
		for _, tc := range []struct {
			k    string
			want pane2Tab
		}{{"]", pane2Tabs3[(i+1)%3]}, {"[", pane2Tabs3[(i+2)%3]}} {
			fx := navModel(t, start, containerLogsTab, false)
			m := fx.m
			m.focusPane(paneImages)
			got, _ := press(t, m, key(tc.k))
			if got.pane2 != tc.want || got.containerTab != containerLogsTab || got.source != m.source || got.focus != paneImages {
				t.Errorf("%s from %d: pane2=%d tab=%s source=%d", tc.k, start, got.pane2, got.containerTab, got.source)
			}
		}
	}
}

func TestBracketsInDetailsFollowWhatItShows(t *testing.T) {
	fx := navModel(t, tabImages, containerInfoTab, false)
	m := fx.m
	m.focusPane(paneInfo)
	got, _ := press(t, m, key("]"))
	if got.containerTab != containerLogsTab || got.pane2 != tabImages {
		t.Errorf("container details: tab=%s pane2=%d", got.containerTab, got.pane2)
	}
	for _, p2 := range pane2Tabs3 {
		fx := navModel(t, p2, containerStatsTab, true)
		m := fx.m
		m.focusPane(paneInfo)
		if m.source == paneContainers {
			t.Fatalf("setup: pane 2 tab %d must feed the details", p2)
		}
		for _, k := range []string{"[", "]"} {
			got, cmd := press(t, m, key(k))
			if cmd != nil || !reflect.DeepEqual(fx.snap(m), fx.snap(got)) || got.focus != paneInfo {
				t.Errorf("details of pane2=%d: %s must do nothing", p2, k)
			}
		}
	}
}

var allNavKeys = []navKey{
	{"h", key("h")}, {"l", key("l")}, {"1", key("1")}, {"2", key("2")}, {"3", key("3")}, {"0", key("0")},
	{"tab", kt(tea.KeyTab)}, {"shift+tab", kt(tea.KeyShiftTab)},
	{"[", key("[")}, {"]", key("]")},
}

func TestNavigationKeysAreIgnoredWhileTheMenuIsOpen(t *testing.T) {
	ms := menuModels(t)
	for _, name := range []string{"containers", "images", "details-cont"} {
		for _, k := range allNavKeys {
			m := openMenu(t, ms[name])
			cursor := m.menu.cursor
			got, cmd := press(t, m, k.msg)
			if got.focus != m.focus || got.menu == nil || got.menu.filter != "" || got.menu.filtering || got.menu.cursor != cursor ||
				got.pane2 != m.pane2 || got.containerTab != m.containerTab || got.source != m.source || cmd != nil {
				t.Errorf("%s: %s with the menu open changed something", name, k.name)
			}
		}
	}
}

func TestNavigationKeysAreTypedIntoTheMenuFilter(t *testing.T) {
	ms := menuModels(t)
	for _, name := range []string{"containers", "images", "details-cont"} {
		m := openMenu(t, ms[name])
		m, _ = press(t, m, key("/"))
		m = typeText(t, m, "hl1230[]")
		if m.menu == nil || m.menu.filter != "hl1230[]" || m.focus != ms[name].focus || m.pane2 != ms[name].pane2 || m.containerTab != ms[name].containerTab {
			t.Errorf("%s: filter=%q focus=%d", name, m.menu.filter, m.focus)
		}
	}
}

func TestNavigationKeysAreIgnoredWhileAConfirmIsOpen(t *testing.T) {
	img := func() model {
		m, _ := press(t, selectImage(imagesModel(&fakeImages{all: sampleImages()}), sampleImages()[1].Reference), key("d"))
		return m
	}
	vol := func() model {
		m, _ := press(t, selectVolume(volumesModel(&fakeVolumes{all: sampleVolumes()}), "scratch"), key("d"))
		return m
	}
	for name, mk := range map[string]func() model{"image": img, "volume": vol} {
		for _, k := range allNavKeys {
			m := mk()
			if m.confirm == nil && m.volConfirm == nil {
				t.Fatalf("%s: setup: confirm expected", name)
			}
			got, cmd := press(t, m, k.msg)
			if (got.confirm == nil) != (m.confirm == nil) || (got.volConfirm == nil) != (m.volConfirm == nil) || got.focus != m.focus ||
				got.pane2 != m.pane2 || got.containerTab != m.containerTab || got.source != m.source || cmd != nil {
				t.Errorf("%s confirm: %s changed something", name, k.name)
			}
		}
	}
}

func TestMenuListsPanelNavigationAndNoArrowTabs(t *testing.T) {
	ms := menuModels(t)
	rows := func(m model) (all []command) {
		for _, it := range buildMenuItems(m, "") {
			if !it.header {
				all = append(all, it.cmd)
			}
		}
		return
	}
	hasKeys := func(m model, keys string) bool {
		for _, c := range rows(m) {
			if c.keys == keys {
				return true
			}
		}
		return false
	}
	for name, m := range ms {
		for _, c := range rows(m) {
			if c.keys == "←/→" || c.keys == "←" || c.keys == "→" {
				t.Errorf("%s: leftover arrow row %q %q", name, c.keys, c.desc)
			}
		}
		for _, k := range []string{"h", "l", "tab", "shift+tab", "1 2 3 / 0"} {
			if !hasKeys(m, k) {
				t.Errorf("%s: Global lacks %q", name, k)
			}
		}
	}
	if !hasKeys(ms["containers"], "[ / ]") {
		t.Error("the Containers context must list [ / ]")
	}
	for name, want := range map[string]bool{
		"details-cont": true, "details-config": true, "details-image": true, "details-vol": true, "details-net": true,
		"containers": false, "images": false, "volumes": false, "networks": false, "details-logs-selection": true,
	} {
		if got := hasKeys(ms[name], "esc"); got != want {
			t.Errorf("%s: esc row present = %v, want %v", name, got, want)
		}
	}
	// the jump row injects 2: it is disabled while panel 2 already has the focus
	for _, it := range buildMenuItems(ms["images"], "") {
		if !it.header && it.cmd.keys == "1 2 3 / 0" && it.enabled {
			t.Error("the jump row must be disabled on panel 2")
		}
	}
}

func TestKeepCursor(t *testing.T) {
	names := []string{"a", "b", "c"}
	cases := []struct {
		name    string
		names   []string
		prev    string
		hadPrev bool
		idx     int
		want    int
	}{
		{"follows the selected name", names, "c", true, 0, 2},
		{"name gone: keeps the index", names, "zzz", true, 1, 1},
		{"name gone and index past the end: clamps", names, "zzz", true, 9, 2},
		{"no previous selection: keeps the index", names, "", false, 1, 1},
		{"negative index clamps to the first row", names, "", false, -4, 0},
		{"empty list is row 0", nil, "a", true, 5, 0},
		{"a name beats the index", names, "a", true, 2, 0},
	}
	for _, c := range cases {
		if got := keepCursor(c.names, c.prev, c.hadPrev, c.idx); got != c.want {
			t.Errorf("%s: keepCursor = %d, want %d", c.name, got, c.want)
		}
	}
}

// fakeStatsCLI answers getStats from a table and records every call, so the
// stats loop is driven without the real CLI and without sleeping.
type fakeStatsCLI struct {
	calls []string
	res   map[string]fakeStatsRes
}

type fakeStatsRes struct {
	stats container.Stats
	err   error
}

func (f *fakeStatsCLI) get(id string) (container.Stats, error) {
	f.calls = append(f.calls, id)
	r := f.res[id]
	return r.stats, r.err
}

func goodStats(id string, cpu float64, memGiB uint64) container.Stats {
	return container.Stats{ID: id, CPUUtilization: cpu, MemoryUsageBytes: memGiB << 30, MemoryLimitBytes: 8 << 30}
}

// statsLoopModel is a model showing the Stats tab of the first id, with a
// fake CLI and a fake clock (*clock moves only when the test says so).
func statsLoopModel(ids ...string) (model, *fakeStatsCLI, *time.Time) {
	m := newTestModel()
	var cs []container.Container
	for _, id := range ids {
		cs = append(cs, container.Container{ID: id, Name: id, State: "running", Image: "img"})
	}
	m.setContainers(cs)
	m.containerTab = containerStatsTab
	m.source = paneContainers
	f := &fakeStatsCLI{res: map[string]fakeStatsRes{}}
	m.getStats = f.get
	clock := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return clock }
	return m, f, &clock
}

// drain runs a command (and the commands of a batch) and returns the messages.
func drain(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if b, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, c := range b {
			out = append(out, drain(c)...)
		}
		return out
	}
	if msg == nil {
		return nil
	}
	return []tea.Msg{msg}
}

// statsMsgs keeps the stats messages (answers and retry ticks) of msgs.
func statsMsgs(msgs []tea.Msg) []tea.Msg {
	var out []tea.Msg
	for _, x := range msgs {
		switch x.(type) {
		case statsMsg, statsTickMsg:
			out = append(out, x)
		}
	}
	return out
}

// feedStats sends msgs through Update and returns the model and the stats messages
// that the resulting commands produce (one round only).
func feedStats(m model, msgs []tea.Msg) (model, []tea.Msg) {
	var next []tea.Msg
	for _, x := range msgs {
		n, cmd := m.Update(x)
		m = n.(model)
		next = append(next, statsMsgs(drain(cmd))...)
	}
	return m, next
}

func TestStatsGoodSampleFetchesNextImmediately(t *testing.T) {
	m, f, _ := statsLoopModel("web")
	f.res["web"] = fakeStatsRes{stats: goodStats("web", 0.5, 1)}

	msgs := statsMsgs(drain(m.startStats()))
	if len(msgs) != 1 || len(f.calls) != 1 {
		t.Fatalf("start: msgs=%v calls=%v, want one request", msgs, f.calls)
	}
	// the answer's command must be the next fetch, not a pause
	n, cmd := m.Update(msgs[0])
	m = n.(model)
	if len(f.calls) != 1 {
		t.Fatalf("a second request started before the command ran: %v", f.calls)
	}
	next := statsMsgs(drain(cmd))
	if len(next) != 1 {
		t.Fatalf("one command, one message expected, got %v", next)
	}
	if _, ok := next[0].(statsMsg); !ok {
		t.Errorf("after a good sample the next message is %T, want statsMsg (immediate fetch)", next[0])
	}
	if len(f.calls) != 2 {
		t.Errorf("fetch calls after a good sample = %d, want 2 (immediate next sample)", len(f.calls))
	}
}

func TestStatsFailureKeepsRetryDelayAndRecovers(t *testing.T) {
	for name, fail := range map[string]error{
		"not running":   container.ErrNotRunning,
		"generic error": errors.New("boom"),
	} {
		t.Run(name, func(t *testing.T) {
			m, f, _ := statsLoopModel("web")
			f.res["web"] = fakeStatsRes{err: fail}
			msgs := statsMsgs(drain(m.startStats()))
			calls := len(f.calls)
			var next []tea.Msg
			m, next = feedStats(m, msgs)
			if len(next) != 1 {
				t.Fatalf("messages after a failed sample: %v", next)
			}
			if _, ok := next[0].(statsTickMsg); !ok {
				t.Errorf("after a failed sample the next message is %T, want statsTickMsg (hot-loop guard)", next[0])
			}
			if len(f.calls) != calls {
				t.Errorf("a failed sample must not fetch again at once: calls %d -> %d", calls, len(f.calls))
			}
			// the container comes back: tick -> fetch -> good sample -> live
			f.res["web"] = fakeStatsRes{stats: goodStats("web", 0.5, 1)}
			m, next = feedStats(m, next)
			if len(next) != 1 {
				t.Fatalf("tick must start exactly one fetch, got %v", next)
			}
			if _, ok := next[0].(statsMsg); !ok {
				t.Fatalf("tick produced %T, want statsMsg", next[0])
			}
			m, _ = feedStats(m, next)
			out := m.View()
			if !strings.Contains(out, "live") || !strings.Contains(out, "50.0%") || strings.Contains(out, "waiting for it") {
				t.Errorf("did not recover:\n%s", out)
			}
		})
	}
}

func TestStatsCacheShownInstantlyWhenComingBack(t *testing.T) {
	m, f, _ := statsLoopModel("a", "b")
	f.res["a"] = fakeStatsRes{stats: goodStats("a", 0.25, 1)}
	f.res["b"] = fakeStatsRes{stats: goodStats("b", 0.75, 3)}
	m = selectNamed(m, "a")

	// sample A
	m, _ = feedStats(m, statsMsgs(drain(m.startStats())))
	if out := m.View(); !strings.Contains(out, "25.0%") || !strings.Contains(out, "live") {
		t.Fatalf("A not live:\n%s", out)
	}

	// A -> B: no cache for B yet
	n, cmd := m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = n.(model)
	if selectedName(m) != "b" {
		t.Fatalf("selected %s, want b", selectedName(m))
	}
	out := m.View()
	if !strings.Contains(out, "Loading stats") || strings.Contains(out, "25.0%") {
		t.Errorf("B without cache must show Loading and never A's numbers:\n%s", out)
	}
	m, _ = feedStats(m, statsMsgs(drain(cmd)))
	if out := m.View(); !strings.Contains(out, "75.0%") || strings.Contains(out, "25.0%") {
		t.Errorf("B view wrong:\n%s", out)
	}

	// B -> A: cached numbers at once, marked as updating, and a fetch for A
	f.calls = nil
	n, cmd = m.Update(tea.KeyMsg{Type: tea.KeyUp})
	m = n.(model)
	out = m.View()
	if strings.Contains(out, "Loading stats") || !strings.Contains(out, "25.0%") || !strings.Contains(out, "updating") {
		t.Errorf("back on A: want cached numbers + updating marker at once:\n%s", out)
	}
	if strings.Contains(out, "75.0%") {
		t.Errorf("B's numbers under A:\n%s", out)
	}
	answers := statsMsgs(drain(cmd))
	if len(f.calls) != 1 || f.calls[0] != "a" {
		t.Errorf("fetches on return = %v, want one for a", f.calls)
	}
	m, _ = feedStats(m, answers)
	out = m.View()
	if !strings.Contains(out, "live") || strings.Contains(out, "updating") || !strings.Contains(out, "25.0%") {
		t.Errorf("after A's fresh answer want live and no marker:\n%s", out)
	}
}

func TestStatsAgeUsesInjectedClock(t *testing.T) {
	m, f, clock := statsLoopModel("web")
	f.res["web"] = fakeStatsRes{stats: goodStats("web", 0.5, 1)}
	m, _ = feedStats(m, statsMsgs(drain(m.startStats())))

	*clock = clock.Add(12 * time.Second)
	m.startStats() // e.g. coming back to the tab: fetch pending, nothing answered yet
	out := m.View()
	if !strings.Contains(out, "updating") || !strings.Contains(out, "12s ago") || !strings.Contains(out, "50.0%") {
		t.Errorf("cached sample marker:\n%s", out)
	}

	// older than 10 s and the container is not running: notice + age + numbers
	*clock = clock.Add(18 * time.Second)
	n, _ := m.Update(statsMsg{gen: m.statsGen, id: "web", err: container.ErrNotRunning})
	out = n.(model).View()
	for _, want := range []string{"Container not running, waiting for it...", "showing last sample", "30s ago", "50.0%"} {
		if !strings.Contains(out, want) {
			t.Errorf("notice missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "updating") || strings.Contains(out, "live") {
		t.Errorf("notice must replace the footer:\n%s", out)
	}
}

func TestStatsCacheIsBounded(t *testing.T) {
	m, _, _ := statsLoopModel("a", "b", "c")
	m = selectNamed(m, "a")
	m.statsGen = 1
	for _, id := range []string{"a", "b", "c"} {
		m, _ = feedStats(m, []tea.Msg{statsMsg{gen: 1, id: id, stats: goodStats(id, 0.1, 1)}})
	}
	if len(m.statsCache) != 3 {
		t.Fatalf("cache len = %d, want 3", len(m.statsCache))
	}
	// an answer for a container that is not in the list is not stored
	m, _ = feedStats(m, []tea.Msg{statsMsg{gen: 1, id: "ghost", stats: goodStats("ghost", 0.1, 1)}})
	if _, ok := m.statsCache["ghost"]; ok || len(m.statsCache) != 3 {
		t.Errorf("unknown container cached: %v", m.statsCache)
	}
	m.setContainers([]container.Container{{ID: "a", Name: "a", State: "running", Image: "img"}})
	if _, ok := m.statsCache["a"]; !ok || len(m.statsCache) != 1 {
		t.Errorf("cache after shrinking the list = %v, want only a", m.statsCache)
	}
}

func TestStatsStaleAndHiddenAnswersAreIgnored(t *testing.T) {
	m, f, _ := statsLoopModel("web")
	f.res["web"] = fakeStatsRes{stats: goodStats("web", 0.5, 1)}
	m.statsGen = 3

	n, cmd := m.Update(statsMsg{gen: 2, id: "web", stats: goodStats("web", 0.9, 1)})
	m = n.(model)
	if cmd != nil || len(m.statsCache) != 0 || len(f.calls) != 0 {
		t.Errorf("stale answer: cmd=%v cache=%v calls=%v", cmd != nil, m.statsCache, f.calls)
	}

	m.containerTab = containerInfoTab
	n, cmd = m.Update(statsMsg{gen: 3, id: "web", stats: goodStats("web", 0.5, 1)})
	if cmd != nil || len(f.calls) != 0 {
		t.Errorf("hidden tab must not issue a fetch: cmd=%v calls=%v", cmd != nil, f.calls)
	}
	n, cmd = n.Update(statsMsg{gen: 3, id: "web", err: container.ErrNotRunning})
	if cmd != nil {
		t.Error("hidden tab must not schedule a retry either")
	}
}

func TestStatsViewKeepsTerminalSize(t *testing.T) {
	sizes := [][2]int{{40, 10}, {80, 24}, {120, 40}, {200, 60}}
	for _, sz := range sizes {
		w, h := sz[0], sz[1]
		m, f, clock := statsLoopModel("a", "b")
		f.res["a"] = fakeStatsRes{stats: goodStats("a", 0.25, 1)}
		n, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
		m = selectNamed(n.(model), "a")
		check := func(name string) {
			out := m.View()
			if lipgloss.Width(out) != w || lipgloss.Height(out) != h {
				t.Errorf("%dx%d %s: size %dx%d", w, h, name, lipgloss.Width(out), lipgloss.Height(out))
			}
		}
		check("loading")
		m, _ = feedStats(m, statsMsgs(drain(m.startStats())))
		check("live")
		*clock = clock.Add(15 * time.Second)
		m.startStats()
		check("cached/updating")
		n, _ = m.Update(statsMsg{gen: m.statsGen, id: "a", err: container.ErrNotRunning})
		m = n.(model)
		check("notice")
	}
}

// --- Config tab: mouse selection and copy -------------------------------

// cfgSel is a Config tab model (valkey selected) whose clipboard records what
// it receives. lines are the raw formatted JSON lines on screen.
type cfgSel struct {
	m      model
	copied *[]string
	lines  []string
	x0, y0 int
}

func newCfgSel(t *testing.T, w, h int) cfgSel {
	t.Helper()
	m := configModel(t, &fakeDetails{}, w, h)
	copied := &[]string{}
	m.copy = func(s string) error { *copied = append(*copied, s); return nil }
	x0, y0 := m.logOrigin()
	return cfgSel{m: m, copied: copied, lines: strings.Split(fakeConfigText("valkey.deploy", 40), "\n"), x0: x0, y0: y0}
}

// cell is the screen cell of column col of raw line line, for the current width and scroll.
func (c cfgSel) cell(line, col int) (int, int) {
	w := c.m.cfgViewport.Width
	row := 0
	for _, l := range c.lines[:line] {
		row += max(1, (len(l)+w-1)/w)
	}
	row += col / w
	return c.x0 + col%w, c.y0 + row - c.m.cfgViewport.YOffset
}

// want is the text expected from a selection from (l1,c1) to (l2,c2), both
// ends included, as columns of the raw (unwrapped) lines.
func (c cfgSel) want(l1, c1, l2, c2 int) string {
	var out []string
	for l := l1; l <= l2; l++ {
		s := c.lines[l]
		if l == l2 {
			s = s[:min(len(s), c2+1)]
		}
		if l == l1 {
			s = s[min(len(s), c1):]
		}
		out = append(out, strings.TrimRight(s, " "))
	}
	return strings.Join(out, "\n")
}

// drag presses at (l1,c1), moves to (l2,c2) and releases there.
func (c *cfgSel) drag(l1, c1, l2, c2 int) {
	x1, y1 := c.cell(l1, c1)
	x2, y2 := c.cell(l2, c2)
	var cmds []tea.Cmd
	c.m, cmds = send(c.m, click(x1, y1), motion(x2, y2), release(x2, y2))
	c.m = finish(c.m, cmds)
}

// press and move start a drag that is still in flight.
func (c *cfgSel) pressMove(l1, c1, l2, c2 int) {
	x1, y1 := c.cell(l1, c1)
	x2, y2 := c.cell(l2, c2)
	c.m, _ = send(c.m, click(x1, y1), motion(x2, y2))
}

// highlighted returns, per screen row, the text drawn in reverse video.
func highlighted(m model) map[int]string {
	out := map[int]string{}
	for y, line := range strings.Split(m.View(), "\n") {
		if i := strings.Index(line, sgrReverse); i >= 0 {
			rest := line[i+len(sgrReverse):]
			if j := strings.Index(rest, sgrNoReverse); j >= 0 {
				out[y] = rest[:j]
			}
		}
	}
	return out
}

func (c cfgSel) onlyCopied(t *testing.T, want string) {
	t.Helper()
	if len(*c.copied) != 1 || (*c.copied)[0] != want {
		t.Fatalf("copied %q, want one copy of %q", *c.copied, want)
	}
}

func TestConfigDragCopiesSingleRow(t *testing.T) {
	c := newCfgSel(t, 120, 40)
	c.drag(2, 5, 2, 8) // `id":`
	c.onlyCopied(t, c.want(2, 5, 2, 8))
	if got := (*c.copied)[0]; got != `id":` {
		t.Errorf("copied %q", got)
	}
}

func TestConfigDragCopiesSeveralLines(t *testing.T) {
	c := newCfgSel(t, 120, 40)
	c.drag(2, 4, 5, 9)
	c.onlyCopied(t, c.want(2, 4, 5, 9))
	if n := strings.Count((*c.copied)[0], "\n"); n != 3 {
		t.Errorf("newlines = %d, want 3", n)
	}
}

func TestConfigDragJoinsWrappedRowsWithoutNewline(t *testing.T) {
	c := newCfgSel(t, 120, 40)
	env := c.lines[3]
	if len(env) < 400 {
		t.Fatalf("env line too short: %d", len(env))
	}
	c.drag(3, 10, 3, 300) // spans five wrapped rows of one JSON line
	c.onlyCopied(t, env[10:301])
	if strings.Contains((*c.copied)[0], "\n") {
		t.Error("a soft wrap must not become a newline")
	}
}

func TestConfigDragFromWrappedRowIntoNextLine(t *testing.T) {
	c := newCfgSel(t, 120, 40)
	c.drag(3, 380, 4, 6)
	c.onlyCopied(t, c.want(3, 380, 4, 6))
	if strings.Count((*c.copied)[0], "\n") != 1 {
		t.Errorf("want exactly one real line break: %q", (*c.copied)[0])
	}
}

func TestConfigDragBackwardsCopiesSameText(t *testing.T) {
	fwd := newCfgSel(t, 120, 40)
	fwd.drag(2, 5, 4, 7)
	bwd := newCfgSel(t, 120, 40)
	bwd.drag(4, 7, 2, 5)
	if len(*fwd.copied) != 1 || len(*bwd.copied) != 1 || (*fwd.copied)[0] != (*bwd.copied)[0] || (*bwd.copied)[0] != bwd.want(2, 5, 4, 7) {
		t.Errorf("forward %q backward %q", *fwd.copied, *bwd.copied)
	}
}

func TestConfigDragKeepsIndentation(t *testing.T) {
	c := newCfgSel(t, 120, 40)
	c.drag(2, 0, 2, 12)
	c.onlyCopied(t, "    \"id\": \"va")
	c2 := newCfgSel(t, 120, 40)
	c2.drag(2, 0, 3, 3) // starts on indentation, ends on indentation of the next line
	c2.onlyCopied(t, c2.want(2, 0, 3, 3))
	if !strings.HasPrefix((*c2.copied)[0], "    ") {
		t.Errorf("indentation lost: %q", (*c2.copied)[0])
	}
}

func TestConfigDragTrimsTrailingSpacesAndStaysPlain(t *testing.T) {
	withANSI256(t)
	c := newCfgSel(t, 120, 40)
	c.drag(0, 0, 3, 5)
	if len(*c.copied) != 1 {
		t.Fatalf("copies = %q, want one", *c.copied)
	}
	got := (*c.copied)[0]
	if got != ansi.Strip(got) || strings.Contains(got, "\x1b") {
		t.Errorf("copied text carries ANSI codes: %q", got)
	}
	for _, l := range strings.Split(got, "\n") {
		if l != strings.TrimRight(l, " ") {
			t.Errorf("trailing spaces in %q", l)
		}
	}
	if got != c.want(0, 0, 3, 5) {
		t.Errorf("copied %q", got)
	}
}

func TestConfigSelectionIsHighlightedWithUnchangedText(t *testing.T) {
	withANSI256(t)
	c := newCfgSel(t, 120, 40)
	c.m.focusPane(paneInfo) // the focus border differs; compare with the same focus
	before := ansi.Strip(c.m.View())
	c.pressMove(2, 5, 2, 12) // in flight: nothing copied yet
	if len(*c.copied) != 0 {
		t.Fatalf("copied before release: %q", *c.copied)
	}
	hl := highlighted(c.m)
	_, y := c.cell(2, 5)
	if len(hl) != 1 || hl[y] != `id": "va` {
		t.Errorf("highlight = %q, want row %d to show %q", hl, y, `id": "va`)
	}
	if got := ansi.Strip(c.m.View()); got != before {
		t.Errorf("highlight changed the visible text")
	}
	// finished drag: still highlighted
	x2, y2 := c.cell(2, 12)
	c.m, _ = send(c.m, release(x2, y2))
	if hl := highlighted(c.m); hl[y] != `id": "va` {
		t.Errorf("highlight after release = %q", hl)
	}
}

func TestConfigHighlightCoversWrappedRowsAndLines(t *testing.T) {
	withANSI256(t)
	c := newCfgSel(t, 120, 40)
	c.pressMove(3, 70, 4, 6) // last cells of row 1 of env, the rest of env, start of "flags"
	hl := highlighted(c.m)
	var rows []int
	for y := range hl {
		rows = append(rows, y)
	}
	sort.Ints(rows)
	if len(rows) < 6 {
		t.Fatalf("expected the wrapped rows and the next line highlighted, got %v", hl)
	}
	var joined strings.Builder
	for i, y := range rows {
		if i > 0 && ansi.Strip(hl[y]) != hl[y] {
			t.Errorf("highlight carries colors: %q", hl[y])
		}
		joined.WriteString(strings.TrimRight(hl[y], " "))
		if y == rows[len(rows)-2] {
			joined.WriteString("\n")
		}
	}
	if got, want := joined.String(), c.want(3, 70, 4, 6); got != want {
		t.Errorf("highlighted %q\nwant %q", got, want)
	}
}

func TestConfigViewKeepsSizeWithSelection(t *testing.T) {
	withANSI256(t)
	for _, sz := range [][2]int{{40, 10}, {80, 24}, {120, 40}, {200, 60}} {
		c := newCfgSel(t, sz[0], sz[1])
		x2, y2 := c.x0+1, c.y0+1
		c.m, _ = send(c.m, click(c.x0, c.y0), motion(x2, y2))
		out := c.m.View()
		if sz[0] >= 80 && !strings.Contains(out, sgrReverse) { // at 40x10 the panel is too narrow to show text
			t.Errorf("%dx%d: no highlight", sz[0], sz[1])
		}
		lines := strings.Split(out, "\n")
		if len(lines) != sz[1] {
			t.Errorf("%dx%d: %d lines", sz[0], sz[1], len(lines))
		}
		for i, l := range lines {
			if lipgloss.Width(l) != sz[0] {
				t.Errorf("%dx%d: line %d is %d wide", sz[0], sz[1], i, lipgloss.Width(l))
				break
			}
		}
	}
}

func TestConfigClickWithoutDragClearsAndCopiesNothing(t *testing.T) {
	c := newCfgSel(t, 120, 40)
	c.pressMove(2, 5, 2, 12)
	x, y := c.cell(3, 8)
	var cmds []tea.Cmd
	c.m, cmds = send(c.m, click(x, y), release(x, y))
	c.m = finish(c.m, cmds)
	if len(*c.copied) != 0 {
		t.Errorf("copied %q", *c.copied)
	}
	if len(highlighted(c.m)) != 0 || c.m.logSel {
		t.Error("selection must be cleared")
	}
	if c.m.focus != paneInfo {
		t.Errorf("click must focus the details panel, focus = %d", c.m.focus)
	}
}

func TestConfigWheelKeepsSelectionOnItsText(t *testing.T) {
	withANSI256(t)
	c := newCfgSel(t, 120, 40)
	c.drag(10, 4, 11, 9)
	want := c.want(10, 4, 11, 9)
	c.m, _ = send(c.m, tea.MouseMsg{X: c.x0 + 2, Y: c.y0 + 2, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	if c.m.cfgViewport.YOffset == 0 {
		t.Fatal("the wheel did not scroll")
	}
	_, y10 := c.cell(10, 4)
	_, y11 := c.cell(11, 9)
	hl := highlighted(c.m)
	if len(hl) != 2 || hl[y11] == "" {
		t.Fatalf("highlight %q should follow the text to rows %d..%d", hl, y10, y11)
	}
	if got := strings.TrimRight(hl[y10], " ") + "\n" + strings.TrimRight(hl[y11], " "); got != want {
		t.Errorf("highlighted %q, want %q", got, want)
	}
}

func TestConfigKeyScrollKeepsSelection(t *testing.T) {
	c := newCfgSel(t, 120, 40)
	c.drag(10, 4, 10, 9)
	c.m, _ = send(c.m, tea.KeyMsg{Type: tea.KeyPgDown})
	if c.m.cfgViewport.YOffset == 0 {
		t.Fatal("pgdown did not scroll")
	}
	if !c.m.logSel {
		t.Error("selection lost on key scroll")
	}
	c.m, _ = send(c.m, tea.KeyMsg{Type: tea.KeyHome})
	c.m, _ = send(c.m, tea.KeyMsg{Type: tea.KeyDown})
	if hl := highlighted(c.m); len(hl) != 1 {
		t.Errorf("highlight after scrolling back = %q", hl)
	}
}

func TestConfigReloadWithSameContentKeepsSelection(t *testing.T) {
	withANSI256(t)
	c := newCfgSel(t, 120, 40)
	c.drag(2, 5, 2, 12)
	c.m.applyConfig("valkey.deploy", strings.Join(c.lines, "\n"), nil)
	if hl := highlighted(c.m); len(hl) != 1 {
		t.Errorf("identical reload lost the selection: %q", hl)
	}
}

// requireSelected fails unless exactly one row is highlighted (a live selection).
func requireSelected(t *testing.T, m model) {
	t.Helper()
	if hl := highlighted(m); len(hl) == 0 || !m.logSel {
		t.Fatalf("precondition: no live selection (highlight %q, sel=%v)", hl, m.logSel)
	}
}

func assertNoSelection(t *testing.T, why string, m model) {
	t.Helper()
	if hl := highlighted(m); len(hl) != 0 {
		t.Errorf("%s: still highlighted %q", why, hl)
	}
	if m.logSel || m.logDrag {
		t.Errorf("%s: selection state left (sel=%v drag=%v)", why, m.logSel, m.logDrag)
	}
}

func TestConfigSelectionClearedOnResize(t *testing.T) {
	withANSI256(t)
	c := newCfgSel(t, 120, 40)
	c.pressMove(2, 5, 3, 20)
	requireSelected(t, c.m)
	c.m, _ = send(c.m, tea.WindowSizeMsg{Width: 90, Height: 30})
	assertNoSelection(t, "resize", c.m)
	x, y := c.x0, c.y0
	var cmds []tea.Cmd
	c.m, cmds = send(c.m, release(x+5, y+3))
	finish(c.m, cmds)
	if len(*c.copied) != 0 {
		t.Errorf("a cleared drag copied %q", *c.copied)
	}
}

func TestConfigSelectionClearedOnContainerChange(t *testing.T) {
	withANSI256(t)
	c := newCfgSel(t, 120, 40)
	c.drag(2, 5, 2, 12)
	requireSelected(t, c.m)
	c.m = selectNamed(c.m, "buildkit")
	c.m, _ = send(c.m, struct{}{})
	assertNoSelection(t, "container change", c.m)
	// the other container's content arrives and the old container comes back
	c.m = selectNamed(c.m, "valkey")
	c.m, _ = send(c.m, struct{}{})
	assertNoSelection(t, "back to the first container", c.m)
}

func TestConfigSelectionClearedOnContentChange(t *testing.T) {
	withANSI256(t)
	c := newCfgSel(t, 120, 40)
	c.drag(2, 5, 2, 12)
	requireSelected(t, c.m)
	changed := append([]string(nil), c.lines...)
	changed[2] = `    "id": "other",`
	c.m.applyConfig("valkey.deploy", strings.Join(changed, "\n"), nil)
	assertNoSelection(t, "content change", c.m)
}

func TestConfigSelectionClearedOnTabChangeAndBack(t *testing.T) {
	withANSI256(t)
	for _, tab := range []string{"[", "]"} {
		c := newCfgSel(t, 120, 40)
		c.drag(2, 5, 2, 12)
		requireSelected(t, c.m)
		c.m.focusPane(paneInfo)
		c.m, _ = send(c.m, key(tab))
		if c.m.containerTab == containerConfigTab {
			t.Fatalf("%s did not leave the Config tab", tab)
		}
		assertNoSelection(t, "other tab", c.m)
		if strings.Contains(c.m.View(), sgrReverse) {
			t.Errorf("%s: reverse video on another tab", tab)
		}
		c.m, _ = send(c.m, key(map[string]string{"[": "]", "]": "["}[tab]))
		if c.m.containerTab != containerConfigTab {
			t.Fatalf("not back on Config: %s", c.m.containerTab)
		}
		assertNoSelection(t, "back on Config", c.m)
	}
}

func TestConfigSelectionClearedWhenDetailsStopShowingContainer(t *testing.T) {
	withANSI256(t)
	c := newCfgSel(t, 120, 40)
	c.drag(2, 5, 2, 12)
	requireSelected(t, c.m)
	c.m.source = paneImages
	c.m, _ = send(c.m, struct{}{})
	assertNoSelection(t, "details of an image", c.m)
	c.m.source = paneContainers
	c.m, _ = send(c.m, struct{}{})
	assertNoSelection(t, "details of the container again", c.m)
}

func TestConfigSelectionClearedWhenMenuOpens(t *testing.T) {
	withANSI256(t)
	c := newCfgSel(t, 120, 40)
	c.drag(2, 5, 2, 12)
	requireSelected(t, c.m)
	c.m, _ = send(c.m, key("?"))
	if c.m.menu == nil {
		t.Fatal("menu did not open")
	}
	assertNoSelection(t, "menu open", c.m)
	c.m, _ = send(c.m, key("q"))
	assertNoSelection(t, "menu closed", c.m)
}

func TestConfigEscClearsSelectionFirstAndKeepsFocus(t *testing.T) {
	withANSI256(t)
	c := newCfgSel(t, 120, 40)
	c.drag(2, 5, 2, 12)
	requireSelected(t, c.m)
	if c.m.focus != paneInfo {
		t.Fatalf("focus = %d", c.m.focus)
	}
	c.m, _ = send(c.m, tea.KeyMsg{Type: tea.KeyEsc})
	assertNoSelection(t, "first esc", c.m)
	if c.m.focus != paneInfo {
		t.Errorf("the first esc must keep the focus, got %d", c.m.focus)
	}
	c.m, _ = send(c.m, tea.KeyMsg{Type: tea.KeyEsc})
	if c.m.focus != paneContainers {
		t.Errorf("the second esc must go back to the list, got %d", c.m.focus)
	}
}

func TestConfigDragAboveScrollsOneRowPerMotionAndClamps(t *testing.T) {
	withANSI256(t)
	c := newCfgSel(t, 120, 40)
	c.m.cfgViewport.SetYOffset(10)
	x, y := c.x0+9, c.y0+3
	c.m, _ = send(c.m, click(x, y))
	for i := 1; i <= 3; i++ {
		c.m, _ = send(c.m, motion(c.x0+20, c.y0-i))
		if got := c.m.cfgViewport.YOffset; got != 10-i {
			t.Fatalf("motion %d above: offset %d, want %d", i, got, 10-i)
		}
	}
	hl := highlighted(c.m)
	if _, ok := hl[c.y0]; !ok || len(hl) != 7 { // from the first visible row (offset 7) to the anchor row (13)
		t.Errorf("selection must reach the first visible row (y=%d): %q", c.y0, hl)
	}
}

func TestConfigDragBelowScrollsAndClampsToLastColumn(t *testing.T) {
	withANSI256(t)
	c := newCfgSel(t, 120, 40)
	h := c.m.cfgViewport.Height
	c.m, _ = send(c.m, click(c.x0+3, c.y0+2))
	for i := 0; i < 3; i++ {
		c.m, _ = send(c.m, motion(c.x0+1, c.y0+h+i))
		if got := c.m.cfgViewport.YOffset; got != i+1 {
			t.Fatalf("motion %d below: offset %d, want %d", i, got, i+1)
		}
	}
	hl := highlighted(c.m)
	last, ok := hl[c.y0+h-1]
	if !ok {
		t.Fatalf("last visible row not highlighted: %q", hl)
	}
	screen := strings.Split(ansi.Strip(c.m.View()), "\n")[c.y0+h-1]
	if !strings.Contains(screen, last) {
		t.Errorf("last row %q vs %q", last, screen)
	}
	var cmds []tea.Cmd
	c.m, cmds = send(c.m, release(c.x0+1, c.y0+h+5))
	c.m = finish(c.m, cmds)
	if len(*c.copied) != 1 || !strings.HasSuffix((*c.copied)[0], strings.TrimRight(last, " ")) {
		t.Errorf("copied text must end with the full last visible row: %q", *c.copied)
	}
}

func TestConfigDragPastRightEdgeClampsToLastColumn(t *testing.T) {
	c := newCfgSel(t, 120, 40)
	x1, y1 := c.cell(2, 4)
	var cmds []tea.Cmd
	c.m, cmds = send(c.m, click(x1, y1), motion(c.x0+c.m.cfgViewport.Width+7, y1), release(c.x0+c.m.cfgViewport.Width+7, y1))
	c.m = finish(c.m, cmds)
	c.onlyCopied(t, c.want(2, 4, 2, 500))
}

func TestConfigScrollbarColumnIsNotSelectable(t *testing.T) {
	c := newCfgSel(t, 120, 40)
	w := c.m.cfgViewport.Width
	var cmds []tea.Cmd
	c.m, cmds = send(c.m, click(c.x0+w, c.y0+2), motion(c.x0+w+1, c.y0+3), release(c.x0+w+1, c.y0+3))
	c.m = finish(c.m, cmds)
	if len(*c.copied) != 0 || c.m.logSel || c.m.logDrag {
		t.Errorf("a drag that starts on the scrollbar selected %q", *c.copied)
	}
}

func TestConfigDragOnInfoAndStatsTabsDoesNothing(t *testing.T) {
	withANSI256(t)
	for _, tab := range []string{containerInfoTab, containerStatsTab} {
		c := newCfgSel(t, 120, 40)
		c.m.containerTab = tab
		var cmds []tea.Cmd
		c.m, cmds = send(c.m, click(c.x0+1, c.y0), motion(c.x0+8, c.y0+1), release(c.x0+8, c.y0+1))
		c.m = finish(c.m, cmds)
		if len(*c.copied) != 0 || c.m.logSel || strings.Contains(c.m.View(), sgrReverse) {
			t.Errorf("%s: drag selected or copied: %q", tab, *c.copied)
		}
	}
}

func TestConfigOriginMatchesScreen(t *testing.T) {
	c := newCfgSel(t, 120, 40)
	lines := strings.Split(c.m.View(), "\n")
	row := []rune(ansi.Strip(lines[c.y0+2]))
	if rest := string(row[c.x0:]); !strings.HasPrefix(rest, `    "id": "valkey.deploy"`) {
		t.Errorf("row %d does not start with the config text at column %d: %q", c.y0+2, c.x0, string(row))
	}
	if first := []rune(ansi.Strip(lines[c.y0]))[c.x0]; first != '[' {
		t.Errorf("first cell = %q, want '['", first)
	}
	w := c.m.cfgViewport.Width
	bar := strings.Split(ansi.Strip(termui.Scrollbar(c.m.cfgViewport.Height, len(c.m.cfgRows), 0)), "\n")
	if got, want := string(row[c.x0+w]), bar[2]; got != want {
		t.Errorf("column %d is %q, want the scrollbar glyph %q", c.x0+w, got, want)
	}
}

func TestConfigCopyErrorAndMissingClipboardShowNotice(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   func(string) error
		want string
	}{
		{"error", func(string) error { return errors.New("boom") }, "Copy failed: boom"},
		{"nil clipboard", nil, "Copy failed: no clipboard available"},
	} {
		c := newCfgSel(t, 120, 40)
		c.m.copy = tc.fn
		c.drag(2, 4, 2, 20)
		if out := ansi.Strip(c.m.View()); !strings.Contains(out, tc.want) {
			t.Errorf("%s: notice %q missing:\n%s", tc.name, tc.want, out)
		}
	}
}

func TestConfigNoticeShowsInTabBarAndLogsKeepTheirs(t *testing.T) {
	c := newCfgSel(t, 120, 40)
	c.drag(2, 4, 4, 6)
	if out := ansi.Strip(c.m.View()); !strings.Contains(out, "Copied 3 lines") {
		t.Errorf("Config notice missing:\n%s", out)
	}
	c.drag(2, 4, 2, 8)
	if out := ansi.Strip(c.m.View()); !strings.Contains(out, "Copied 1 line") || strings.Contains(out, "Copied 1 lines") {
		t.Errorf("single line notice wrong:\n%s", out)
	}
	// a logs copy still shows on the Logs tab
	var copied []string
	m := copyModel(&copied)
	m.appendLogs([]string{"one", "two"})
	x0, y0 := m.logOrigin()
	m, cmds := send(m, click(x0, y0), release(x0+2, y0+1))
	m = finish(m, cmds)
	if !strings.Contains(ansi.Strip(m.View()), "Copied 2 lines") {
		t.Error("logs notice lost")
	}
}

func TestConfigNewPressRemovesOldNotice(t *testing.T) {
	c := newCfgSel(t, 120, 40)
	c.drag(2, 4, 4, 6)
	c.m, _ = send(c.m, click(c.x0, c.y0))
	if out := ansi.Strip(c.m.View()); strings.Contains(out, "Copied") {
		t.Error("the notice must go away on the next press")
	}
}

func TestConfigOtherPaneMouseEventsKeepSelection(t *testing.T) {
	withANSI256(t)
	c := newCfgSel(t, 120, 40)
	c.drag(2, 5, 2, 12)
	c.m, _ = send(c.m, tea.MouseMsg{X: 2, Y: 3, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress},
		motion(2, 3), release(2, 3))
	if hl := highlighted(c.m); len(hl) != 1 {
		t.Errorf("mouse events on another pane changed the selection: %q", hl)
	}
	if len(*c.copied) != 1 {
		t.Errorf("copies = %q", *c.copied)
	}
}

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/table"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	container "lazycontainer/pkg/container"
	image "lazycontainer/pkg/image"
	network "lazycontainer/pkg/network"
	termui "lazycontainer/pkg/termui"
	volume "lazycontainer/pkg/volume"
)

// pane identifies one of the three panels.
type pane int

const (
	paneContainers pane = iota
	paneImages
	paneInfo
	paneCount

	// paneVolumes is only a value of model.source: the details panel shows a
	// volume. Volumes live in the images pane (paneImages), never take focus
	// on their own.
	paneVolumes = paneCount

	// paneNetworks is the same for a network (read-only details).
	paneNetworks = paneCount + 1
)

// paneStyle draws the focused panel with a thick, bright border so it stands
// out from the others (thin grey border).
func paneStyle(focused bool) lipgloss.Style {
	if focused {
		return lipgloss.NewStyle().
			BorderStyle(lipgloss.ThickBorder()).
			BorderForeground(lipgloss.Color("39"))
	}
	return lipgloss.NewStyle().
		BorderStyle(lipgloss.NormalBorder()).
		BorderForeground(lipgloss.Color("240"))
}

type model struct {
	containersTable table.Model
	containers      []container.Container
	rows            []listRow // what each row of containersTable shows
	shownRows       []table.Row
	collapsed       map[string]bool   // group key -> its containers are hidden (key "" is the standalone group)
	lastSel         map[string]string // group key -> container selected when the group was collapsed
	pending         map[string]string // container ID -> transient state while an action runs
	settling        map[string]bool   // actions that ended; their transient state stays until the next list arrives
	listGen         int               // bumped when an action ends, to drop stale list answers and ticks

	imageTable table.Model
	images     []image.Image

	// CLI side effects, replaceable in tests. A nil getContainer/getImage
	// uses the real package; a nil deleteImage/listImages never runs anything.
	getContainer func(id string) (container.ContainerDetails, error)
	getConfig    func(id string) (string, error) // full `container inspect` JSON, formatted
	getImage     func(reference string) (image.ImageDetails, error)
	listImages   func() ([]image.Image, error)
	deleteImage  func(reference string) error
	confirm      *confirmState // deletion waiting for y/n; while set it owns the keyboard
	deleting     bool          // a deletion is running

	// pane 2 shows the table of its active tab (pane2). In-use state of volumes
	// and networks is never stored here: it is computed from containers at
	// render time.
	pane2       pane2Tab
	volumeTable table.Model
	volumes     []volume.Volume
	volShown    []table.Row     // rows given to volumeTable, to skip redraws
	volLoaded   bool            // a list answer arrived
	volLoading  bool            // a list is being read
	volErr      string          // last list error, "" when it worked
	volGen      int             // bumped per list request / deletion, drops stale answers
	marked      map[string]bool // volume names marked with space (copy before writing)

	listVolumes   func() ([]volume.Volume, error)
	deleteVolumes func(names ...string) error
	volConfirm    *volConfirmState // volume deletion waiting for y/n; owns the keyboard like confirm

	// networks (pane 2, third tab): read-only list, read when the tab is entered
	networkTable table.Model
	networks     []network.Network
	netShown     []table.Row // rows given to networkTable, to skip redraws
	netLoaded    bool        // a list answer arrived
	netLoading   bool        // a list is being read
	netErr       string      // last list error, "" when it worked
	netGen       int         // bumped per list request, drops stale answers

	listNetworks func() ([]network.Network, error)

	infoBox string

	// live details (Info and Config tabs): syncDetails compares detailsKey
	// with what the screen needs and starts one async load when they differ;
	// detailsGen drops the answers of replaced requests.
	detailsKey  detailsKey
	detailsGen  int
	cfgViewport viewport.Model
	cfgID       string   // container the config content (or error) belongs to
	cfgErr      string   // error of the last config load, "" when it worked
	cfgLines    []string // formatted JSON, one raw line each
	cfgRows     []string // wrapped and colored rows the viewport scrolls over
	cfgText     []logRow // the same rows with their plain text and (line, sub): the selectable surface
	cfgStarts   []int    // first row of each raw line (one extra entry ends the list)
	cfgWrapW    int      // width cfgRows were wrapped for

	containerTab string
	logsViewport viewport.Model

	// live logs: follow starts the stream (container.FollowLogs, replaceable
	// in tests); the state of the logs lives in the embedded logsPanel.
	follow followFunc
	logsPanel
	copy func(string) error // clipboard (replaceable in tests)

	width  int
	height int

	menu *menuState // keybindings menu, nil while closed

	// focus is the panel that receives keys. source is the table whose
	// selection the info panel shows (the info panel itself never changes it).
	focus  pane
	source pane

	statsGen int // bumped to replace the stats loop (see startStats)

	// getStats runs the CLI and now is the clock (both replaced in tests);
	// statsRetry overrides statsInterval (tests). statsCache holds what is
	// known about the stats of each listed container, keyed by ID. It is
	// copy-on-write (like collapsed) and in memory only.
	getStats   func(id string) (container.Stats, error)
	now        func() time.Time
	statsRetry time.Duration
	statsCache map[string]statsEntry
}

// statsEntry is what is known about the stats of one container.
type statsEntry struct {
	stats container.Stats // last good sample, valid when has
	has   bool
	at    time.Time // when stats was taken (m.now)
	gen   int       // statsGen of the answer that brought stats
	err   error     // error of the latest answer, nil after a good one
}

func (m model) clock() time.Time {
	if m.now == nil {
		return time.Now()
	}
	return m.now()
}

// logsPanel is the state of the live logs: the open stream, its lines, the
// wrapped rows the viewport scrolls over and the mouse selection. It is
// embedded in model, so its fields are used as m.logLines, m.stream, ...
type logsPanel struct {
	// stream is the one currently open, logLines its last lines.
	stream   *logStream
	logGen   int // bumped whenever the stream changes, to drop stale chunks
	logLines []string
	logsErr  string

	// wrapped logs: logWrap caches the rows of every raw line for width
	// logWrapW; logRows is the flattened list the viewport scrolls over and
	// logStarts[i] the first row of raw line i (one extra entry ends the list).
	logWrap   [][]logRow
	logWrapW  int
	logRows   []logRow
	logStarts []int

	// selection of logs text. Positions name a raw line, a row of its wrap and
	// a column, so they stay on the same text while lines arrive or the user
	// scrolls. logSel is set once the mouse moved away from the press cell.
	logSel    bool
	logDrag   bool // the left button is held after a press on the logs text
	logAnchor logPos
	logHead   logPos
	logNotice string

	// selOwner names the surface the selection state belongs to ("config:<id>"
	// for the Config tab, "logs" or "" otherwise); noticeFor is the surface
	// that produced logNotice when it was a Config copy ("" for logs).
	selOwner  string
	noticeFor string
}

// logRow is one screen row of a (possibly wrapped) raw log line.
type logRow struct {
	text  string // as rendered, may carry ANSI codes
	plain string // text without ANSI codes
	width int    // display width of plain
	line  int    // index of the raw line (filled when rows are flattened)
	sub   int    // position of this row inside the wrap of its raw line
}

// logPos is a cell of the logs text: raw line, row within its wrap, column.
type logPos struct{ line, sub, col int }

func (p logPos) less(q logPos) bool {
	if p.line != q.line {
		return p.line < q.line
	}
	if p.sub != q.sub {
		return p.sub < q.sub
	}
	return p.col < q.col
}

// logCopiedMsg is the answer of the clipboard command.
type logCopiedMsg struct {
	lines int
	err   error
}

const (
	sgrReverse   = "\x1b[7m"
	sgrNoReverse = "\x1b[27m"
)

// wrapRows hard-wraps one raw line to width display cells (ANSI and wide
// characters aware). An empty line is one empty row.
func wrapRows(s string, width int) []logRow {
	parts := strings.Split(ansi.Hardwrap(s, max(1, width), true), "\n")
	rows := make([]logRow, len(parts))
	for i, p := range parts {
		plain := ansi.Strip(p)
		rows[i] = logRow{text: p, plain: plain, width: ansi.StringWidth(plain), sub: i}
	}
	return rows
}

// selCols returns the half-open range of cells of row r covered by a selection
// from (r1,c1) to (r2,c2), both ends included.
func selCols(width, r, r1, c1, r2, c2 int) (a, b int) {
	a, b = 0, width
	if r == r1 {
		a = min(c1, width)
	}
	if r == r2 {
		b = min(b, c2+1)
	}
	return a, max(a, b)
}

// selectionText returns the text of a selection. Rows that continue a wrapped
// line are joined without a newline; trailing spaces are trimmed where a line
// ends and at the end of the text.
func selectionText(rows []logRow, r1, c1, r2, c2 int) string {
	var lines []string
	var cur strings.Builder
	flush := func() {
		lines = append(lines, strings.TrimRight(cur.String(), " "))
		cur.Reset()
	}
	for r := max(r1, 0); r <= r2 && r < len(rows); r++ {
		if a, b := selCols(rows[r].width, r, r1, c1, r2, c2); a < b {
			cur.WriteString(ansi.Cut(rows[r].plain, a, b))
		}
		if r < r2 && r+1 < len(rows) && rows[r+1].line != rows[r].line {
			flush()
		}
	}
	flush()
	return strings.Join(lines, "\n")
}

// highlightRow shows the cells [a,b) of a row in reverse video.
func highlightRow(text string, a, b, width int) string {
	return ansi.Cut(text, 0, a) + sgrReverse + ansi.Strip(ansi.Cut(text, a, b)) + sgrNoReverse + ansi.Cut(text, b, width)
}

// defaultCopy puts text in the system clipboard: pbcopy on macOS, an OSC 52
// escape sequence (understood by most terminals, also over ssh) otherwise.
func defaultCopy(text string) error {
	if runtime.GOOS == "darwin" {
		if path, err := exec.LookPath("pbcopy"); err == nil {
			cmd := exec.Command(path)
			cmd.Stdin = strings.NewReader(text)
			return cmd.Run()
		}
	}
	termenv.NewOutput(os.Stdout).Copy(text)
	return nil
}

func copyCmd(copyFn func(string) error, text string) tea.Cmd {
	lines := strings.Count(text, "\n") + 1
	return func() tea.Msg {
		if copyFn == nil {
			return logCopiedMsg{err: errors.New("no clipboard available")}
		}
		return logCopiedMsg{lines: lines, err: copyFn(text)}
	}
}

// followFunc streams the logs of a container until ctx is cancelled.
type followFunc func(ctx context.Context, id string, tail int, send func(string)) error

const (
	// logBatchWindow is how long the UI waits to group log lines into one
	// redraw. Chatty containers would otherwise redraw once per line.
	logBatchWindow = 50 * time.Millisecond
	logBatchMax    = 1000
)

// logStream is one open `logs --follow` process.
type logStream struct {
	id      string
	started string // StartedAt of the container when the stream was opened
	gen     int
	cancel  context.CancelFunc
	ch      chan string
	err     error // set before ch is closed
	ended   bool  // set by Update once the stream finished
}

// logChunkMsg carries the lines that arrived within one batch window.
type logChunkMsg struct {
	gen   int
	lines []string
	done  bool  // the stream ended after these lines
	err   error // why it ended, when it did not end by cancellation
}

// waitLogs blocks until a line arrives, then keeps collecting for
// logBatchWindow (or logBatchMax lines) and delivers everything as one message.
func waitLogs(s *logStream) tea.Cmd {
	return func() tea.Msg {
		line, ok := <-s.ch
		if !ok {
			return logChunkMsg{gen: s.gen, done: true, err: s.err}
		}
		lines := []string{line}
		timer := time.NewTimer(logBatchWindow)
		defer timer.Stop()
		for len(lines) < logBatchMax {
			select {
			case l, ok := <-s.ch:
				if !ok {
					return logChunkMsg{gen: s.gen, lines: lines, done: true, err: s.err}
				}
				lines = append(lines, l)
			case <-timer.C:
				return logChunkMsg{gen: s.gen, lines: lines}
			}
		}
		return logChunkMsg{gen: s.gen, lines: lines}
	}
}

// logsActive reports whether the logs tab of a container is visible.
func (m model) logsActive() bool {
	return m.source == paneContainers && m.containerTab == containerLogsTab
}

// stopLogs closes the stream and invalidates anything it still has in flight.
func (m *model) stopLogs() {
	if m.stream != nil {
		m.stream.cancel()
		m.stream = nil
	}
	m.logGen++
}

// syncLogs makes the open stream match what the screen needs: the logs of the
// selected container while the logs tab is visible, nothing otherwise. It also
// reopens the stream (clearing the panel) when the container was restarted,
// because the CLI starts a fresh log then. Update calls it after every message.
func (m *model) syncLogs() tea.Cmd {
	if m.follow == nil {
		return nil
	}
	var want container.Container
	if m.logsActive() {
		want, _ = m.selectedContainer()
	}
	if want.ID == "" {
		if m.stream != nil {
			m.stopLogs()
		}
		return nil
	}
	if s := m.stream; s != nil && s.id == want.ID && s.started == want.StartedAt {
		return nil // already following this run of this container
	}

	m.stopLogs()
	ctx, cancel := context.WithCancel(context.Background())
	s := &logStream{id: want.ID, started: want.StartedAt, gen: m.logGen, cancel: cancel, ch: make(chan string, 1024)}
	m.stream = s
	m.logLines, m.logsErr = nil, ""
	m.logWrap, m.logRows, m.logStarts = nil, nil, nil
	m.clearSelection()
	m.logNotice, m.noticeFor = "", ""
	m.logsViewport.SetContent("")

	follow := m.follow
	return func() tea.Msg {
		go func() {
			err := follow(ctx, s.id, container.LogTailLines, func(line string) {
				select {
				case s.ch <- line:
				case <-ctx.Done():
				}
			})
			s.err = err
			close(s.ch)
		}()
		return waitLogs(s)()
	}
}

// appendLogs adds lines to the buffer (last LogTailLines kept) and refreshes
// the viewport. It follows the end only when the user is already there; when
// they scrolled up it keeps the same text on screen even if old lines were
// trimmed. A selection moves with its text and is cleared if it was trimmed.
func (m *model) appendLogs(lines []string) {
	atBottom := m.logsViewport.AtBottom()
	topLine, topSub, hasTop := m.logTop()

	for _, l := range lines {
		m.logLines = append(m.logLines, strings.ReplaceAll(l, "\t", "    "))
	}
	dropped := 0
	if over := len(m.logLines) - container.LogTailLines; over > 0 {
		m.logLines = append([]string(nil), m.logLines[over:]...)
		m.logWrap = m.logWrap[min(over, len(m.logWrap)):]
		dropped = over
	}
	if dropped > 0 && (m.logSel || m.logDrag) {
		m.logAnchor.line -= dropped
		m.logHead.line -= dropped
		if m.logAnchor.line < 0 || m.logHead.line < 0 {
			m.clearSelection()
		}
	}
	m.renderLogs()
	switch {
	case atBottom:
		m.logsViewport.GotoBottom()
	case hasTop:
		m.restoreTop(topLine-dropped, topSub)
	}
}

// logTop returns the raw line and wrap row shown at the top of the viewport.
func (m model) logTop() (line, sub int, ok bool) {
	if y := m.logsViewport.YOffset; y >= 0 && y < len(m.logRows) {
		return m.logRows[y].line, m.logRows[y].sub, true
	}
	return 0, 0, false
}

// restoreTop scrolls so that row sub of raw line is at the top again.
func (m *model) restoreTop(line, sub int) {
	if line < 0 || line+1 >= len(m.logStarts) {
		m.logsViewport.SetYOffset(0)
		return
	}
	n := m.logStarts[line+1] - m.logStarts[line]
	m.logsViewport.SetYOffset(m.logStarts[line] + min(sub, max(0, n-1)))
}

// wrapLogs brings the wrap cache in line with logLines: only new lines are
// wrapped unless the width changed.
func (m *model) wrapLogs() {
	w := m.logsViewport.Width
	if m.logWrapW != w || len(m.logWrap) > len(m.logLines) {
		m.logWrap, m.logWrapW = nil, w
	}
	for len(m.logWrap) < len(m.logLines) {
		m.logWrap = append(m.logWrap, wrapRows(m.logLines[len(m.logWrap)], w))
	}
}

// renderLogs flattens the wrapped lines (and the end notice) into rows and
// puts them in the viewport.
func (m *model) renderLogs() {
	m.wrapLogs()
	rows := make([]logRow, 0, len(m.logRows))
	starts := make([]int, 0, len(m.logWrap)+2)
	add := func(line int, wrapped []logRow) {
		starts = append(starts, len(rows))
		for _, r := range wrapped {
			r.line = line
			rows = append(rows, r)
		}
	}
	for i, wrapped := range m.logWrap {
		add(i, wrapped)
	}
	if m.logsErr != "" {
		add(len(m.logLines), wrapRows("— "+m.logsErr+" —", m.logsViewport.Width))
	}
	starts = append(starts, len(rows))
	m.logRows, m.logStarts = rows, starts

	var text strings.Builder
	for i, r := range rows {
		if i > 0 {
			text.WriteByte('\n')
		}
		text.WriteString(r.text)
	}
	m.logsViewport.SetContent(text.String())
}

// clearSelection forgets the selection (the copied notice stays).
func (m *model) clearSelection() {
	m.logSel, m.logDrag = false, false
	m.logAnchor, m.logHead = logPos{}, logPos{}
	m.selOwner = ""
}

// textSurface is a block of selectable text in the details panel: the rows the
// viewport scrolls over, where each raw line starts (one extra entry ends the
// list) and the viewport itself. The logs and the Config tab each have one;
// every selection helper works on the surface of the active tab. To make
// another tab selectable, return its surface from surface and surfaceName.
type textSurface struct {
	rows   []logRow
	starts []int
	vp     *viewport.Model
}

// surface returns the text surface of the active tab: the Config rows on the
// Config tab, the logs otherwise.
func (m *model) surface() textSurface {
	if m.source == paneContainers && m.containerTab == containerConfigTab {
		return textSurface{m.cfgText, m.cfgStarts, &m.cfgViewport}
	}
	return textSurface{m.logRows, m.logStarts, &m.logsViewport}
}

// surfaceName identifies what the details panel shows as selectable text:
// "logs", "config:<container id>" or "" (nothing selectable).
func (m model) surfaceName() string {
	switch {
	case m.logsActive():
		return "logs"
	case m.configActive():
		if c, ok := m.selectedContainer(); ok {
			return "config:" + c.ID
		}
	}
	return ""
}

// configActive reports whether the details panel shows the Config tab of a container.
func (m model) configActive() bool {
	return m.source == paneContainers && m.containerTab == containerConfigTab
}

func isConfigSurface(name string) bool { return strings.HasPrefix(name, "config:") }

// selectionLive reports whether the selection state still belongs to the
// surface on screen: a Config selection needs the same container's Config tab
// and no menu or confirm on top; a logs selection must not be read as Config positions.
// Logs selections keep their own rules (stream reopen, trimming, resize).
func (m model) selectionLive() bool {
	if isConfigSurface(m.selOwner) {
		return m.activeModal() == nil && m.surfaceName() == m.selOwner
	}
	return !m.configActive()
}

// syncSelection clears a selection that no longer matches the screen (see
// selectionLive). The Update wrapper calls it after every message.
func (m *model) syncSelection() {
	if (m.logSel || m.logDrag) && !m.selectionLive() {
		m.clearSelection()
	}
}

// rowOf returns the row index of a selection position.
func (m model) rowOf(p logPos) (int, bool) {
	starts := m.surface().starts
	if p.line < 0 || p.line+1 >= len(starts) {
		return 0, false
	}
	r := starts[p.line] + p.sub
	if r >= starts[p.line+1] {
		return 0, false
	}
	return r, true
}

// selRange returns the selection as ordered (row, column) ends.
func (m model) selRange() (r1, c1, r2, c2 int, ok bool) {
	if !m.logSel || !m.selectionLive() {
		return
	}
	a, b := m.logAnchor, m.logHead
	if b.less(a) {
		a, b = b, a
	}
	r1, ok1 := m.rowOf(a)
	r2, ok2 := m.rowOf(b)
	return r1, a.col, r2, b.col, ok1 && ok2
}

// logsTextVisible reports whether the logs rows are on screen.
func (m model) logsTextVisible() bool {
	return m.logsActive() && m.menu == nil && (len(m.logLines) > 0 || m.logsErr != "")
}

// configTextVisible reports whether the Config rows are on screen.
func (m model) configTextVisible() bool {
	if !m.configActive() || m.menu != nil || m.cfgErr != "" || len(m.cfgText) == 0 {
		return false
	}
	_, ok := m.selectedContainer()
	return ok
}

// textVisible reports whether the active tab shows selectable text.
func (m model) textVisible() bool { return m.logsTextVisible() || m.configTextVisible() }

// logOrigin is the screen cell of the first text cell of the logs or Config:
// left column, panel border (1) and padding (2); border (1) and tab bar (1).
func (m model) logOrigin() (x, y int) {
	leftW, _, _, _ := m.layout()
	return leftW + 3, 2
}

// logPosAt maps a screen cell of the text surface to a position.
func (m model) logPosAt(x, y int) (logPos, bool) {
	s := m.surface()
	x0, y0 := m.logOrigin()
	col, rel := x-x0, y-y0
	row := s.vp.YOffset + rel
	if col < 0 || col >= s.vp.Width || rel < 0 || rel >= s.vp.Height || row >= len(s.rows) {
		return logPos{}, false
	}
	return logPos{s.rows[row].line, s.rows[row].sub, col}, true
}

// dragPos maps a cell to a position while the button is held, clamping to the
// text area. Above or below it the viewport scrolls one row per mouse event
// and the position is the first or last visible row.
func (m *model) dragPos(x, y int, scroll bool) logPos {
	s := m.surface()
	x0, y0 := m.logOrigin()
	h, w := s.vp.Height, s.vp.Width
	rel, col := y-y0, min(max(x-x0, 0), w-1)
	switch {
	case rel < 0:
		if scroll {
			s.vp.ScrollUp(1)
		}
		rel, col = 0, 0
	case rel >= h:
		if scroll {
			s.vp.ScrollDown(1)
		}
		rel, col = h-1, w-1
	}
	row := s.vp.YOffset + rel
	if row >= len(s.rows) {
		row, col = len(s.rows)-1, w-1
	}
	row = max(row, 0)
	if len(s.rows) == 0 {
		return logPos{}
	}
	return logPos{s.rows[row].line, s.rows[row].sub, col}
}

// logsMouse handles the left button on the text of the active surface (logs
// or Config): press starts a selection, motion extends it and release copies it.
func (m *model) logsMouse(msg tea.MouseMsg) tea.Cmd {
	switch msg.Action {
	case tea.MouseActionPress:
		m.clearSelection()
		m.logNotice, m.noticeFor = "", ""
		if pos, ok := m.logPosAt(msg.X, msg.Y); ok {
			m.logDrag, m.logAnchor, m.logHead = true, pos, pos
			m.selOwner = m.surfaceName()
		}
	case tea.MouseActionMotion:
		if msg.Button != tea.MouseButtonLeft {
			m.logDrag = false
			return nil
		}
		m.logHead = m.dragPos(msg.X, msg.Y, true)
		m.logSel = m.logHead != m.logAnchor
	case tea.MouseActionRelease:
		m.logHead = m.dragPos(msg.X, msg.Y, false)
		m.logDrag = false
		m.logSel = m.logHead != m.logAnchor
		if r1, c1, r2, c2, ok := m.selRange(); ok {
			if text := selectionText(m.surface().rows, r1, c1, r2, c2); text != "" {
				if isConfigSurface(m.selOwner) {
					m.noticeFor = m.selOwner
				}
				return copyCmd(m.copy, text)
			}
		}
	}
	return nil
}

// highlightedRows renders the rows [top,end) of a surface with the selection
// in reverse video.
func (m model) highlightedRows(rows []logRow, top, end int) []string {
	r1, c1, r2, c2, sel := m.selRange()
	lines := make([]string, 0, end-top)
	for r := top; r < end; r++ {
		text := rows[r].text
		if sel && r >= r1 && r <= r2 {
			if a, b := selCols(rows[r].width, r, r1, c1, r2, c2); a < b {
				text = highlightRow(text, a, b, rows[r].width)
			}
		}
		lines = append(lines, text)
	}
	return lines
}

// logsView renders the visible rows, with the selection in reverse video.
func (m model) logsView() string {
	w, h := m.logsViewport.Width, m.logsViewport.Height
	top := min(max(m.logsViewport.YOffset, 0), len(m.logRows))
	end := min(top+h, len(m.logRows))
	lines := m.highlightedRows(m.logRows, top, end)
	return lipgloss.NewStyle().Width(w).Height(h).MaxWidth(w).MaxHeight(h).Render(strings.Join(lines, "\n"))
}

// statsInterval is the retry delay after a stats answer that is NOT a good
// sample (container not running, or an error): the CLI answers `[]` in ~15ms
// then, so retrying at once would spawn processes in a hot loop. After a good
// sample there is no pause: the CLI itself takes ~2.2s (a fixed 2s CPU window),
// and the next request is issued from the answer of the previous one, so only
// one is ever in flight.
const statsInterval = time.Second

type statsTickMsg struct{ gen int }

type statsMsg struct {
	gen   int
	id    string
	stats container.Stats
	err   error
}

func (m model) statsTick(gen int) tea.Cmd {
	d := statsInterval
	if m.statsRetry > 0 {
		d = m.statsRetry
	}
	return tea.Tick(d, func(time.Time) tea.Msg { return statsTickMsg{gen} })
}

// statsActive reports whether the stats tab is currently visible.
func (m model) statsActive() bool {
	return m.source == paneContainers && m.containerTab == containerStatsTab
}

func (m model) fetchStatsCmd() tea.Cmd {
	c, ok := m.selectedContainer()
	if !ok {
		return nil
	}
	if m.getStats == nil {
		return nil
	}
	id, gen, get := c.ID, m.statsGen, m.getStats
	return func() tea.Msg {
		s, err := get(id)
		return statsMsg{gen: gen, id: id, stats: s, err: err}
	}
}

// startStats takes a sample now. Bumping statsGen invalidates any loop (and
// in-flight answer) started earlier. The loop continues from statsMsg.
func (m *model) startStats() tea.Cmd {
	m.statsGen++
	return m.fetchStatsCmd()
}

// focusPane moves the keyboard focus. It does not change what the details
// panel shows (m.source): that only changes when a resource is opened.
func (m *model) focusPane(p pane) tea.Cmd {
	m.focus = p
	m.containersTable.Blur()
	m.imageTable.Blur()
	m.volumeTable.Blur()
	m.networkTable.Blur()
	switch p {
	case paneContainers:
		m.containersTable.Focus()
	case paneImages:
		switch m.pane2 {
		case tabVolumes:
			m.volumeTable.Focus()
		case tabNetworks:
			m.networkTable.Focus()
		default:
			m.imageTable.Focus()
		}
	}
	return nil
}

// navTarget maps a panel-navigation key to the panel it focuses (lazygit
// style): h/shift+tab go to the previous panel, l/tab to the next
// (both wrap), 1/2/3 jump and 0 is the main view (the details panel). esc goes
// back from the details panel to the panel that feeds it (m.source). ok is
// false for any other key and for esc outside the details panel.
func (m model) navTarget(k string) (target pane, ok bool) {
	switch k {
	case "h", "shift+tab":
		return (m.focus + paneCount - 1) % paneCount, true
	case "l", "tab":
		return (m.focus + 1) % paneCount, true
	case "1":
		return paneContainers, true
	case "2":
		return paneImages, true
	case "3", "0":
		return paneInfo, true
	case "esc":
		if m.focus != paneInfo {
			return 0, false
		}
		if m.source == paneContainers {
			return paneContainers, true
		}
		return paneImages, true
	}
	return 0, false
}

// navigate is the single place every panel-navigation key goes through. It
// only moves the keyboard focus; jumping to the focused panel does nothing.
func (m *model) navigate(k string) (tea.Cmd, bool) {
	target, ok := m.navTarget(k)
	if !ok {
		return nil, false
	}
	if target == m.focus {
		return nil, true
	}
	return m.focusPane(target), true
}

var containerTabs = []string{containerInfoTab, containerLogsTab, containerStatsTab, containerConfigTab}

// openContainerTab loads the current tab of the selected container.
func (m *model) openContainerTab() tea.Cmd {
	if m.containerTab == containerStatsTab {
		return m.startStats()
	}
	if m.containerTab == containerLogsTab {
		m.stopLogs() // enter reloads: syncLogs opens a fresh stream
	}
	m.detailsKey = detailsKey{} // enter reloads: syncDetails starts a fresh load
	return nil
}

// cycleTab moves to the next (dir=1) or previous (dir=-1) container tab.
func (m *model) cycleTab(dir int) tea.Cmd {
	i := 0
	for j, t := range containerTabs {
		if t == m.containerTab {
			i = j
		}
	}
	m.containerTab = containerTabs[(i+dir+len(containerTabs))%len(containerTabs)]
	if m.containerTab == containerStatsTab {
		return m.startStats()
	}
	return nil // syncDetails loads Info and Config, syncLogs opens the logs
}

// layout returns the panel sizes derived from the terminal size.
func (m model) layout() (leftW, rightW, topH, bottomH int) {
	leftW = max(minLeftWidth, m.width/3)
	rightW = max(10, m.width-leftW)
	topH = m.height / 2
	bottomH = m.height - topH
	return
}

// paneAt returns the panel under a terminal cell.
func (m model) paneAt(x, y int) (pane, bool) {
	if m.width == 0 || m.height == 0 || x < 0 || y < 0 || x >= m.width || y >= m.height {
		return 0, false
	}
	leftW, _, topH, _ := m.layout()
	switch {
	case x >= leftW:
		return paneInfo, true
	case y < topH:
		return paneContainers, true
	default:
		return paneImages, true
	}
}

// listInterval is the pause between the end of one list refresh and the start
// of the next. `container list` takes ~20ms, so polling is cheap and keeps the
// panel in sync with changes made outside the app (compose up, other shell).
const listInterval = time.Second

type listTickMsg struct{ gen int }

type listMsg struct {
	gen        int
	containers []container.Container
	err        error
}

// listTick waits listInterval and then asks for a refresh. The generation
// makes ticks of a replaced loop harmless, so only one loop is ever alive.
func listTick(gen int) tea.Cmd {
	return tea.Tick(listInterval, func(time.Time) tea.Msg { return listTickMsg{gen} })
}

// fetchListCmd reads the container list off the UI goroutine. gen lets Update
// discard an answer that was requested before an action finished.
func fetchListCmd(gen int) tea.Cmd {
	return func() tea.Msg {
		cs, err := container.ListAll()
		return listMsg{gen: gen, containers: cs, err: err}
	}
}

// Transient states shown while an action is running, before the CLI reports
// the final one.
const (
	stateStarting   = "starting"
	stateStopping   = "stopping"
	stateRestarting = "restarting"
)

// action describes a container operation bound to a key.
type action struct {
	label   string // used in messages
	pending string // transient state shown in the list
	run     func(id string) error
}

var actions = map[string]action{
	keyStart:   {"start", stateStarting, container.Start},
	keyStop:    {"stop", stateStopping, container.Stop},
	keyRestart: {"restart", stateRestarting, container.Restart},
}

// stateOf is the state shown for a container: the transient one while an
// action runs on it, the CLI's otherwise.
func stateOf(c container.Container, pending map[string]string) string {
	if st, ok := pending[c.ID]; ok {
		return st
	}
	return c.State
}

// actionDoneMsg reports the result of an async container action.
type actionDoneMsg struct {
	label string
	id    string
	err   error
}

func containerAction(label, id string, fn func(string) error) tea.Cmd {
	return func() tea.Msg {
		return actionDoneMsg{label: label, id: id, err: fn(id)}
	}
}

// listRow describes one row of the containers table: either a project header
// or a container (idx points into model.containers). group is the key of the
// group the row belongs to: the project name, or "" for the standalone group
// (so a project literally named "standalone" does not collide with it).
type listRow struct {
	header bool
	idx    int
	group  string
}

const standaloneGroup = "standalone"

// buildRows groups containers by compose project, like a desktop app does:
// a header row per project followed by its services, then the containers that
// were not started by compose. Projects and services are sorted by name.
func buildRows(containers []container.Container, pending map[string]string) ([]listRow, []table.Row) {
	return buildGroupRows(containers, pending, nil)
}

// buildGroupRows is buildRows with some groups collapsed: a collapsed group
// keeps its header (drawn with ▸, still counting every container) and hides
// its container rows.
func buildGroupRows(containers []container.Container, pending map[string]string, collapsed map[string]bool) ([]listRow, []table.Row) {
	groups := map[string][]int{}
	var projects []string
	var standalone []int
	for i, c := range containers {
		if c.Project == "" {
			standalone = append(standalone, i)
			continue
		}
		if _, ok := groups[c.Project]; !ok {
			projects = append(projects, c.Project)
		}
		groups[c.Project] = append(groups[c.Project], i)
	}
	sort.Strings(projects)
	byName := func(idxs []int) {
		sort.SliceStable(idxs, func(a, b int) bool {
			ca, cb := containers[idxs[a]], containers[idxs[b]]
			if ca.Name != cb.Name {
				return ca.Name < cb.Name
			}
			return ca.ID < cb.ID
		})
	}

	var rows []listRow
	var tableRows []table.Row
	add := func(key, title string, idxs []int) {
		byName(idxs)
		running := 0
		for _, i := range idxs {
			if stateOf(containers[i], pending) == "running" {
				running++
			}
		}
		arrow := "▾ "
		if collapsed[key] {
			arrow = "▸ "
		}
		rows = append(rows, listRow{header: true, group: key})
		tableRows = append(tableRows, table.Row{arrow + title, fmt.Sprintf("%d/%d up", running, len(idxs))})
		if collapsed[key] {
			return
		}
		for _, i := range idxs {
			c := containers[i]
			state := stateOf(c, pending)
			dot := "○"
			switch state {
			case "running":
				dot = "●"
			case stateStarting, stateStopping, stateRestarting:
				dot = "◐"
			}
			rows = append(rows, listRow{idx: i, group: key})
			tableRows = append(tableRows, table.Row{"  " + dot + " " + c.Name, state})
		}
	}
	for _, p := range projects {
		add(p, p, groups[p])
	}
	if len(standalone) > 0 {
		add("", standaloneGroup, standalone)
	}
	return rows, tableRows
}

func (m *model) selectedContainer() (container.Container, bool) {
	index := m.containersTable.Cursor()
	if index < 0 || index >= len(m.rows) || m.rows[index].header {
		return container.Container{}, false
	}
	return m.containers[m.rows[index].idx], true
}

// setContainers replaces the list and keeps the selection on the same
// container (by ID) when it still exists; otherwise it selects the first one.
func (m *model) setContainers(containers []container.Container) {
	prevID := ""
	prevHeader, onHeader := "", false // collapsed header the cursor was on
	if c, ok := m.selectedContainer(); ok {
		prevID = c.ID
	} else if i := m.containersTable.Cursor(); i >= 0 && i < len(m.rows) && m.rows[i].header {
		prevHeader, onHeader = m.rows[i].group, true
	}
	m.containers = containers
	m.pruneStatsCache()
	m.refreshVolumeRows() // in-use state follows the containers
	m.refreshNetworkRows()
	var tableRows []table.Row
	m.rows, tableRows = buildGroupRows(containers, m.pending, m.collapsed)
	if reflect.DeepEqual(tableRows, m.shownRows) {
		return // nothing visible changed: keep scroll position, skip the redraw
	}
	m.shownRows = tableRows
	m.containersTable.SetRows(tableRows)

	cursor, found := 0, false
	for i, r := range m.rows {
		if r.header {
			if onHeader && r.group == prevHeader && m.collapsed[r.group] {
				cursor, found = i, true
				break
			}
			if !found && cursor == 0 && m.selectable(i) {
				cursor = i // first selectable row as fallback
			}
			continue
		}
		if containers[r.idx].ID == prevID && prevID != "" {
			cursor, found = i, true
			break
		}
		if !found && cursor == 0 {
			cursor = i // first container row as fallback
		}
	}
	m.containersTable.SetCursor(cursor)
}

// selectable reports whether the cursor may rest on row i: containers and
// collapsed headers (otherwise a collapsed group could never be expanded).
func (m *model) selectable(i int) bool {
	r := m.rows[i]
	return !r.header || m.collapsed[r.group]
}

// groupCursor returns the row the cursor goes to after a group is toggled: its
// header, or the container with that ID (the group's first container when it
// is gone). It returns -1 when the group has no rows.
func groupCursor(rows []listRow, containers []container.Container, group, id string, header bool) int {
	first := -1
	for i, r := range rows {
		if r.group != group {
			continue
		}
		if r.header {
			if header {
				return i
			}
			if first < 0 {
				first = i // a group without containers: stay on its header
			}
			continue
		}
		if !header && containers[r.idx].ID == id && id != "" {
			return i
		}
		if first < 0 || rows[first].header {
			first = i
		}
	}
	return first
}

// toggleGroup collapses or expands the group of the selected row and moves
// the cursor: onto the header when collapsing, back onto the container that
// was selected before when expanding.
func (m *model) toggleGroup() tea.Cmd {
	cur := m.containersTable.Cursor()
	if cur < 0 || cur >= len(m.rows) {
		return nil
	}
	group := m.rows[cur].group
	prev, hadPrev := m.selectedContainer()

	// copy before writing: model is passed by value and the maps are shared
	collapsed := make(map[string]bool, len(m.collapsed)+1)
	for k, v := range m.collapsed {
		collapsed[k] = v
	}
	lastSel := make(map[string]string, len(m.lastSel)+1)
	for k, v := range m.lastSel {
		lastSel[k] = v
	}
	var target int
	if collapsed[group] {
		id := lastSel[group]
		delete(collapsed, group)
		delete(lastSel, group)
		m.collapsed, m.lastSel = collapsed, lastSel
		m.setContainers(m.containers)
		target = groupCursor(m.rows, m.containers, group, id, false)
	} else {
		collapsed[group] = true
		if hadPrev {
			lastSel[group] = prev.ID
		}
		m.collapsed, m.lastSel = collapsed, lastSel
		m.setContainers(m.containers)
		target = groupCursor(m.rows, m.containers, group, "", true)
	}
	if target >= 0 {
		m.containersTable.SetCursor(target)
	}
	if cur, _ := m.selectedContainer(); m.statsActive() && cur.ID != prev.ID {
		return m.startStats() // the stats target changed through the toggle
	}
	return nil
}

// skipHeaders moves the cursor off an expanded project header, in the
// direction the user was moving. Collapsed headers stay selectable.
func (m *model) skipHeaders(before int) {
	cur := m.containersTable.Cursor()
	if cur < 0 || cur >= len(m.rows) || m.selectable(cur) {
		return
	}
	dir := 1
	if cur < before {
		dir = -1
	}
	for _, d := range []int{dir, -dir} {
		for i := cur; i >= 0 && i < len(m.rows); i += d {
			if m.selectable(i) {
				m.containersTable.SetCursor(i)
				return
			}
		}
	}
}

// container tab menu constants
const (
	containerInfoTab   = "Info"
	containerLogsTab   = "Logs"
	containerStatsTab  = "Stats"
	containerConfigTab = "Config"
	infoBoxWidth       = 60
	infoBoxRows        = 10
	minLeftWidth       = 30
)

// resize fits every pane to the terminal size: the two tables are stacked in
// a left column and the info box takes the remaining width, full height.
func (m *model) resize(width, height int) {
	m.width, m.height = width, height

	leftWidth, rightWidth, topHeight, bottomHeight := m.layout()

	m.containersTable.SetColumns(tableColumns(m.containersTable.Columns(), leftWidth-2, leftWidth-2-14))
	m.imageTable.SetColumns(tableColumns(m.imageTable.Columns(), leftWidth-2, (leftWidth-2)*6/10))
	// the status column ("○ unused") needs 8 cells: names get the rest
	m.volumeTable.SetColumns(tableColumns(m.volumeTable.Columns(), leftWidth-2, leftWidth-2-12))
	m.containersTable.SetHeight(max(3, topHeight-2))
	m.imageTable.SetHeight(max(3, bottomHeight-2))
	m.volumeTable.SetHeight(max(3, bottomHeight-2))
	m.networkTable.SetColumns(networkColumns(m.networkTable.Columns(), leftWidth-2))
	m.networkTable.SetHeight(max(3, bottomHeight-2))
	m.refreshNetworkRows() // the subnet text depends on the column width

	// info box: border (2) + horizontal padding (4); tabs row (1) + border (2)
	// 1 column is reserved for the scrollbar
	wasAtBottom := m.logsViewport.AtBottom()
	topLine, topSub, hasTop := m.logTop()
	oldWidth := m.logsViewport.Width
	m.logsViewport.Width = max(1, rightWidth-7)
	m.logsViewport.Height = max(1, height-3)
	m.clearSelection() // positions refer to the old wrap
	if m.logsViewport.Width != oldWidth {
		m.renderLogs() // re-wrap
		if !wasAtBottom && hasTop {
			m.restoreTop(topLine, topSub)
		}
	}
	if wasAtBottom {
		m.logsViewport.GotoBottom()
	}

	m.cfgViewport.Width = m.logsViewport.Width
	m.cfgViewport.Height = m.logsViewport.Height
	if m.cfgWrapW != m.cfgViewport.Width {
		m.renderConfig() // re-wrap, keeping the same text on top
	}
}

// tableColumns keeps titles and sizes the first column to firstWidth and the
// second to fill the inner width (each cell adds 2 columns of padding).
func tableColumns(cols []table.Column, inner, firstWidth int) []table.Column {
	if len(cols) < 2 {
		return cols
	}
	firstWidth = max(4, min(firstWidth, inner-8))
	cols[0].Width = firstWidth
	cols[1].Width = max(1, inner-firstWidth-4)
	return cols
}

func (m model) Init() tea.Cmd {
	return listTick(m.listGen)
}

// Update runs the message handler and then reconciles the log stream and the
// container details with the resulting state, so no handler has to remember
// to open, close or reload them.
func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	nm, ok := next.(model)
	if !ok {
		return next, cmd
	}
	logs := nm.syncLogs()
	details := nm.syncDetails()
	return nm, tea.Batch(cmd, logs, details)
}

// update routes a message to the handler that owns it:
//
//   - tea.KeyMsg: updateKey (modals, menu, global keys, then the focused widget)
//   - tea.MouseMsg: updateMouse
//   - everything else (resize, ticks, answers of commands): updateAsync
//
// A message updateAsync does not finish (a resize, an unknown type) goes to
// forwardToFocused, like a key no global handler took.
func (m model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.dispatch(msg)
	if nm, ok := next.(model); ok {
		nm.syncSelection() // a selection never outlives the text it points at
		return nm, cmd
	}
	return next, cmd
}

func (m model) dispatch(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		return m.updateKey(msg)
	case tea.MouseMsg:
		return m.updateMouse(msg)
	}
	next, cmd, done := m.updateAsync(msg)
	if done {
		return next, cmd
	}
	return next.forwardToFocused(msg)
}

// updateAsync handles the messages that are not input: window size, answers
// of commands and ticks. done is false when the message must also reach the
// focused widget: a resize (applied first) and any type it does not know.
func (m model) updateAsync(msg tea.Msg) (next model, cmd tea.Cmd, done bool) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.resize(msg.Width, msg.Height)
		return m, nil, false
	case logChunkMsg:
		cmd = m.onLogChunk(msg)
	case detailsMsg:
		if msg.gen != m.detailsGen || msg.key != m.detailsKey {
			return m, nil, true // answer of a request that was replaced
		}
		m.applyDetails(msg)
	case statsMsg:
		cmd = m.onStats(msg)
	case statsTickMsg:
		if msg.gen != m.statsGen || !m.statsActive() {
			return m, nil, true
		}
		cmd = m.fetchStatsCmd()
	case logCopiedMsg:
		if msg.err != nil {
			m.logNotice = "Copy failed: " + msg.err.Error()
		} else if msg.lines == 1 {
			m.logNotice = "Copied 1 line"
		} else {
			m.logNotice = fmt.Sprintf("Copied %d lines", msg.lines)
		}
	case listTickMsg:
		if msg.gen != m.listGen {
			return m, nil, true // tick of a replaced loop
		}
		cmd = fetchListCmd(m.listGen)
	case listMsg:
		cmd = m.onList(msg)
	case actionDoneMsg:
		cmd = m.onActionDone(msg)
	case imagesDeletedMsg:
		m.deleting = false
		m.source = paneImages
		m.infoBox = msg.summary()
		if msg.listErr == nil {
			m.setImages(msg.images)
		}
	case volumesListMsg:
		m.onVolumesList(msg)
	case networksListMsg:
		m.onNetworksList(msg)
	case volumesDeletedMsg:
		m.deleting = false
		m.volLoading = false
		m.volumeNotice(msg.summary())
		if msg.listErr == nil {
			m.volErr = ""
			m.setVolumes(msg.volumes)
		} else {
			m.refreshVolumeRows()
		}
	default:
		return m, nil, false
	}
	return m, cmd, true
}

// onLogChunk appends the lines of the open stream and asks for the next
// chunk, unless the stream ended.
func (m *model) onLogChunk(msg logChunkMsg) tea.Cmd {
	if msg.gen != m.logGen || m.stream == nil {
		return nil // chunk of a stream that was replaced or closed
	}
	m.appendLogs(msg.lines)
	if msg.done {
		m.stream.ended = true
		if msg.err != nil {
			m.logsErr = "log stream ended: " + msg.err.Error()
			m.renderLogs()
		}
		return nil
	}
	return waitLogs(m.stream)
}

// onStats stores a stats answer in the per-container cache and schedules the
// next request while the tab is visible: at once after a good sample (the CLI
// is the pace), after statsInterval otherwise (no hot loop while it is down).
func (m *model) onStats(msg statsMsg) tea.Cmd {
	if msg.gen != m.statsGen {
		return nil // answer of a loop that was replaced
	}
	if m.containerIndex(msg.id) >= 0 {
		cache := make(map[string]statsEntry, len(m.statsCache)+1)
		for k, v := range m.statsCache {
			cache[k] = v
		}
		e := cache[msg.id]
		e.err = msg.err
		if msg.err == nil {
			e.stats, e.has, e.at, e.gen = msg.stats, true, m.clock(), msg.gen
		}
		cache[msg.id] = e
		m.statsCache = cache
	}
	if !m.statsActive() {
		return nil
	}
	if msg.err != nil {
		return m.statsTick(msg.gen)
	}
	return m.fetchStatsCmd()
}

// containerIndex returns the index of the container with that ID, or -1.
func (m model) containerIndex(id string) int {
	for i, c := range m.containers {
		if c.ID == id {
			return i
		}
	}
	return -1
}

// pruneStatsCache drops the entries of containers that left the list, so the
// cache never holds more than len(m.containers) entries.
func (m *model) pruneStatsCache() {
	drop := false
	for id := range m.statsCache {
		if m.containerIndex(id) < 0 {
			drop = true
			break
		}
	}
	if !drop {
		return
	}
	cache := make(map[string]statsEntry, len(m.statsCache))
	for id, e := range m.statsCache {
		if m.containerIndex(id) >= 0 {
			cache[id] = e
		}
	}
	m.statsCache = cache
}

// onList applies a container list answer and schedules the next tick.
func (m *model) onList(msg listMsg) tea.Cmd {
	if msg.gen != m.listGen {
		// requested before an action finished: it may show the old state.
		// The reply to the refresh asked by actionDoneMsg follows.
		return nil
	}
	// the answer is newer than every finished action: their transient
	// states can go now, so the row never flashes the old state
	for id := range m.settling {
		delete(m.pending, id)
		delete(m.settling, id)
	}
	// a failed refresh keeps the last known list; the next tick retries
	if msg.err == nil {
		m.setContainers(msg.containers)
	} else {
		m.setContainers(m.containers)
	}
	return listTick(m.listGen)
}

// onActionDone reports the end of a start/stop/restart and starts the refresh
// that clears its transient state.
func (m *model) onActionDone(msg actionDoneMsg) tea.Cmd {
	if msg.err != nil {
		m.infoBox = fmt.Sprintf("Failed to %s %s: %v", msg.label, msg.id, msg.err)
	} else {
		m.infoBox = fmt.Sprintf("Container %s: %s done", msg.id, msg.label)
	}
	// keep the transient state until the fresh list arrives (settling)
	if m.settling == nil {
		m.settling = map[string]bool{}
	}
	m.settling[msg.id] = true
	m.listGen++
	// the old loop's tick and answer are now stale and die by themselves;
	// this refresh starts the only loop that stays alive
	return fetchListCmd(m.listGen)
}

// onVolumesList applies the answer of a volume list request.
func (m *model) onVolumesList(msg volumesListMsg) {
	if msg.gen != m.volGen {
		return // answer of a list that was replaced
	}
	m.volLoading = false
	if msg.err != nil {
		m.volErr = msg.err.Error()
		m.volumeNotice("Error listing volumes: " + m.volErr)
		m.refreshVolumeRows()
		return
	}
	m.volErr = ""
	m.setVolumes(msg.volumes)
}

// onNetworksList applies the answer of a network list request.
func (m *model) onNetworksList(msg networksListMsg) {
	if msg.gen != m.netGen {
		return // answer of a list that was replaced
	}
	m.netLoading = false
	if msg.err != nil {
		m.netErr = msg.err.Error()
		m.networkNotice("Error listing networks: " + m.netErr)
		m.refreshNetworkRows()
		return
	}
	m.netErr = ""
	m.setNetworks(msg.networks)
}

// updateMouse handles clicks, drags and the wheel. The open modal (see
// activeModal) owns the mouse: confirm modals ignore it, the keybindings menu
// uses it.
func (m model) updateMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if md := m.activeModal(); md != nil {
		return md.mouse(m, msg)
	}
	if m.logDrag && (msg.Action == tea.MouseActionMotion || msg.Action == tea.MouseActionRelease) {
		cmd := m.logsMouse(msg)
		return m, cmd
	}
	m.logDrag = false // a new press or a wheel turn means the drag is over
	p, ok := m.paneAt(msg.X, msg.Y)
	if !ok {
		return m, nil
	}
	var cmd tea.Cmd
	if msg.Button == tea.MouseButtonLeft && msg.Action == tea.MouseActionPress {
		cmd = m.pressPane(p, msg)
	} else {
		cmd = m.wheelPane(p, msg)
	}
	return m, cmd
}

// pressPane handles a left press on pane p: a list click, or a focus change
// (plus the start of a selection when the press is on the logs text).
func (m *model) pressPane(p pane, msg tea.MouseMsg) tea.Cmd {
	if p == paneContainers || p == paneImages {
		return m.clickList(p, msg.X, msg.Y)
	}
	cmd := m.focusPane(p)
	if p == paneInfo && m.textVisible() {
		logs := m.logsMouse(msg)
		return tea.Batch(cmd, logs)
	}
	return cmd
}

// wheelPane scrolls the logs or the config when the pointer is over pane 3,
// whatever panel has the focus. Any other button or pane does nothing.
func (m *model) wheelPane(p pane, msg tea.MouseMsg) (cmd tea.Cmd) {
	if p == paneInfo && m.source == paneContainers {
		switch m.containerTab {
		case containerLogsTab:
			m.logsViewport, cmd = m.logsViewport.Update(msg)
		case containerConfigTab:
			m.cfgViewport, cmd = m.cfgViewport.Update(msg)
		}
	}
	return cmd
}

// updateKey handles a key: the open modal (see activeModal) first, then the
// global keys. A key no global handler takes goes to the focused widget.
func (m model) updateKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if md := m.activeModal(); md != nil {
		return md.key(m, msg)
	}
	next, cmd, done := m.globalKey(msg)
	if done {
		return next, cmd
	}
	return next.forwardToFocused(msg)
}

// confirmKey answers a deletion modal; it swallows every key.
func (m model) confirmKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "y":
		if m.volConfirm != nil {
			cmd := m.runVolConfirm()
			return m, cmd
		}
		cmd := m.runConfirm()
		return m, cmd
	case "n", "esc":
		m.confirm = nil
		m.volConfirm = nil
	case "ctrl+c":
		m.stopLogs()
		return m, tea.Quit
	}
	return m, nil
}

// modal is one of the overlays that own the screen while open. activeModal
// returns the one that is open (nil when none) so that keys, mouse and
// rendering share a single priority chain. The state of each modal stays in
// its own model field (confirm, volConfirm, menu; nil means closed); the
// implementations only dispatch to the functions that already handle it.
// To add a modal: add its state field, implement this interface and add it to
// activeModal in priority order.
type modal interface {
	key(m model, msg tea.KeyMsg) (tea.Model, tea.Cmd)
	mouse(m model, msg tea.MouseMsg) (tea.Model, tea.Cmd)
	view(m model) string
}

// activeModal returns the open modal by priority: the image confirm, the
// volume confirm, then the keybindings menu. It is nil when none is open.
func (m model) activeModal() modal {
	switch {
	case m.confirm != nil:
		return confirmModalUI{}
	case m.volConfirm != nil:
		return volConfirmModalUI{}
	case m.menu != nil:
		return menuModalUI{}
	}
	return nil
}

// confirmModalUI is the image deletion confirm. confirmKey answers both
// confirm kinds; the mouse is ignored.
type confirmModalUI struct{}

func (confirmModalUI) key(m model, msg tea.KeyMsg) (tea.Model, tea.Cmd) { return m.confirmKey(msg) }
func (confirmModalUI) mouse(m model, _ tea.MouseMsg) (tea.Model, tea.Cmd) {
	return m, nil
}
func (confirmModalUI) view(m model) string { return confirmModal(m.width, m.height, *m.confirm) }

// volConfirmModalUI is the volume deletion confirm (same keys and mouse rules
// as the image confirm).
type volConfirmModalUI struct{}

func (volConfirmModalUI) key(m model, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	return m.confirmKey(msg)
}
func (volConfirmModalUI) mouse(m model, _ tea.MouseMsg) (tea.Model, tea.Cmd) {
	return m, nil
}
func (volConfirmModalUI) view(m model) string {
	return volumeConfirmModal(m.width, m.height, *m.volConfirm)
}

// menuModalUI is the keybindings menu.
type menuModalUI struct{}

func (menuModalUI) key(m model, msg tea.KeyMsg) (tea.Model, tea.Cmd)     { return m.menuKey(msg) }
func (menuModalUI) mouse(m model, msg tea.MouseMsg) (tea.Model, tea.Cmd) { return m.menuMouse(msg) }
func (menuModalUI) view(m model) string                                  { return m.menuView() }

// globalKey handles the keys that act before any widget sees them. done is
// false when the key was not consumed and must reach the focused widget; the
// returned model keeps the changes made on the way (enter on the images panel
// loads the details and still reaches the table).
func (m model) globalKey(msg tea.KeyMsg) (next model, cmd tea.Cmd, done bool) {
	switch k := msg.String(); k {
	case keyHelp:
		m.menu = &menuState{}
		m.menuSync()
		return m, nil, true
	case keyStart, keyStop, keyRestart:
		cmd = m.actionKey(k)
		return m, cmd, true
	case keyDelete, keyDeleteAll:
		if cmd, ok := m.deleteKey(k); ok {
			return m, cmd, true
		}
	case keyToggle:
		if cmd, ok := m.toggleKey(); ok {
			return m, cmd, true
		}
	case "esc":
		if m.focus == paneInfo && (m.logSel || m.logDrag) {
			m.clearSelection()
			return m, nil, true
		}
		cmd, _ := m.navigate("esc")
		return m, cmd, true
	case "h", "l", "tab", "shift+tab", "1", "2", "3", "0":
		// panel navigation: handled here so the keys never reach the
		// tables or the viewports (which bind h/l to horizontal scrolling).
		// left/right are deliberately not bound: they fall through to the
		// widget, where the viewports' horizontal step is 0 (no scroll)
		cmd, _ := m.navigate(k)
		return m, cmd, true
	case "q", "ctrl+c":
		m.stopLogs()
		return m, tea.Quit, true
	case "[", "]":
		if cmd, ok := m.tabKey(k); ok {
			return m, cmd, true
		}
	case "enter":
		if cmd, ok := m.enterKey(); ok {
			return m, cmd, true
		}
	}
	return m, nil, false
}

// actionKey starts, stops or restarts the selected container. The images
// panel ignores these keys.
func (m *model) actionKey(k string) tea.Cmd {
	if m.focus == paneImages {
		return nil
	}
	c, ok := m.selectedContainer()
	if !ok {
		m.infoBox = "No container selected"
		return nil
	}
	if _, busy := m.pending[c.ID]; busy && !m.settling[c.ID] {
		return nil // one action at a time per container
	}
	a := actions[k]
	if m.pending == nil {
		m.pending = map[string]string{}
	}
	m.pending[c.ID] = a.pending
	delete(m.settling, c.ID)
	m.setContainers(m.containers) // show the transient state now
	m.infoBox = fmt.Sprintf("Running %s on %s...", a.label, c.ID)
	return containerAction(a.label, c.ID, a.run)
}

// deleteKey handles d/p. ok is false outside the images panel: the focused
// table keeps its own keys.
func (m *model) deleteKey(k string) (cmd tea.Cmd, ok bool) {
	if m.focus != paneImages {
		return nil, false
	}
	if m.deleting {
		return nil, true // one deletion at a time
	}
	switch m.pane2 {
	case tabNetworks:
		return nil, true // networks are read-only; d must not reach the table either
	case tabVolumes:
		if k == keyDelete {
			m.askDeleteVolumes()
		}
		return nil, true // p (prune) does nothing for volumes
	}
	if k == keyDelete {
		m.askDeleteSelected()
	} else {
		m.askDeleteDangling()
	}
	return nil, true
}

// toggleKey handles space: it collapses/expands the group and must not reach
// the table (where it is PageDown). Other panes keep their own behavior.
func (m *model) toggleKey() (cmd tea.Cmd, ok bool) {
	if m.focus == paneContainers {
		return m.toggleGroup(), true
	}
	if m.focus == paneImages && m.pane2 == tabVolumes {
		m.toggleMark()
		return nil, true
	}
	if m.focus == paneImages && m.pane2 == tabNetworks {
		return nil, true // nothing to mark; it is not a page down either
	}
	return nil, false
}

// tabKey handles [ and ], the only tab keys. Pane 2 has
// Images/Volumes/Networks; the container tabs work from the details panel
// while it shows a container and also from the containers list (pane 1 has no
// tabs of its own), where they show the selected container.
func (m *model) tabKey(k string) (cmd tea.Cmd, ok bool) {
	dir := 1
	if k == "[" {
		dir = -1
	}
	switch {
	case m.focus == paneImages:
		return m.switchPane2Tab(m.pane2Index() + dir), true
	case m.focus == paneContainers || m.source == paneContainers:
		m.source = paneContainers
		return m.cycleTab(dir), true
	}
	return nil, false
}

// enterKey opens the selection of the focused panel. Enter on the images
// panel loads the details and still reaches the table (ok is false).
func (m *model) enterKey() (cmd tea.Cmd, ok bool) {
	switch m.focus {
	case paneImages:
		switch m.pane2 {
		case tabVolumes:
			m.loadVolumeInfo()
		case tabNetworks:
			m.loadNetworkInfo()
		default:
			m.loadImageInfo()
		}
	case paneContainers:
		return m.openSelectedContainer(), true
	case paneInfo:
		if m.source == paneContainers {
			return m.openContainerTab(), true
		}
	}
	return nil, false
}

// forwardToFocused sends the message to the widget of the focused panel (the
// table or the viewport) and applies what follows a selection change: header
// skipping and the stats of the newly selected container.
func (m model) forwardToFocused(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch m.focus {
	case paneContainers:
		before := m.containersTable.Cursor()
		prev, _ := m.selectedContainer()
		m.containersTable, cmd = m.containersTable.Update(msg)
		m.skipHeaders(before)
		if cur, _ := m.selectedContainer(); m.statsActive() && cur.ID != prev.ID {
			// show the newly selected container right away
			cmd = tea.Batch(cmd, m.startStats())
		}
	case paneImages:
		switch m.pane2 {
		case tabVolumes:
			m.volumeTable, cmd = m.volumeTable.Update(msg)
		case tabNetworks:
			m.networkTable, cmd = m.networkTable.Update(msg)
		default:
			m.imageTable, cmd = m.imageTable.Update(msg)
		}
	case paneInfo:
		if m.source == paneContainers && m.containerTab == containerLogsTab {
			m.logsViewport, cmd = m.logsViewport.Update(msg)
		}
		if m.source == paneContainers && m.containerTab == containerConfigTab {
			if k, ok := msg.(tea.KeyMsg); ok && (k.Type == tea.KeyHome || k.Type == tea.KeyEnd) {
				if k.Type == tea.KeyHome {
					m.cfgViewport.GotoTop()
				} else {
					m.cfgViewport.GotoBottom()
				}
				break
			}
			m.cfgViewport, cmd = m.cfgViewport.Update(msg)
		}
	}
	return m, cmd
}

// openSelectedContainer shows the selected container in the details panel and
// moves the focus there. Enter and a click on a container row share it.
func (m *model) openSelectedContainer() tea.Cmd {
	m.source = paneContainers
	m.focusPane(paneInfo)
	return m.openContainerTab()
}

// tableRowAt returns the index of the row drawn on line `line` of the table's
// View (0 is the title, 1 its border, rows start at 2). bubbles' table keeps
// its scroll offset private, so the table is asked instead: a copy gets one
// row per index holding only that index, and the line it draws on that
// position names the row. The copy shares nothing mutable with the original.
func tableRowAt(t table.Model, line int) (int, bool) {
	n := len(t.Rows())
	if line < 2 || n == 0 {
		return 0, false
	}
	probe := t
	rows := make([]table.Row, n)
	for i := range rows {
		rows[i] = table.Row{strconv.Itoa(i)}
	}
	probe.SetRows(rows)
	lines := strings.Split(ansi.Strip(probe.View()), "\n")
	if line >= len(lines) {
		return 0, false
	}
	i, err := strconv.Atoi(strings.TrimSpace(lines[line]))
	if err != nil || i < 0 || i >= n {
		return 0, false
	}
	return i, true
}

// clickList handles a left press in the containers or images pane: it
// focuses the pane and, on a data row, opens that row like enter does. A
// project header, the table title or the empty space only focus the pane. A
// press on a tab label in the top border of pane 2 switches to that tab.
func (m *model) clickList(p pane, x, y int) tea.Cmd {
	m.focusPane(p)
	_, _, topH, _ := m.layout()
	top := 0
	if p == paneImages {
		top = topH
		if y == top {
			if idx, ok := tabAt(m.pane2Spans(), x); ok {
				return m.switchPane2Tab(idx)
			}
			return nil
		}
	}
	switch p {
	case paneContainers:
		i, ok := tableRowAt(m.containersTable, y-top-1)
		if !ok || i >= len(m.rows) || m.rows[i].header {
			return nil
		}
		m.containersTable.SetCursor(i)
		return m.openSelectedContainer()
	case paneImages:
		switch m.pane2 {
		case tabVolumes:
			i, ok := tableRowAt(m.volumeTable, y-top-1)
			if !ok || i >= len(m.volumes) {
				return nil
			}
			m.volumeTable.SetCursor(i)
			m.loadVolumeInfo()
			return nil
		case tabNetworks:
			i, ok := tableRowAt(m.networkTable, y-top-1)
			if !ok || i >= len(m.networks) {
				return nil
			}
			m.networkTable.SetCursor(i)
			m.loadNetworkInfo()
			return nil
		}
		i, ok := tableRowAt(m.imageTable, y-top-1)
		if !ok || i >= len(m.images) {
			return nil
		}
		m.imageTable.SetCursor(i)
		m.loadImageInfo()
	}
	return nil
}

func (m *model) loadImageInfo() {
	m.source = paneImages
	selected, ok := m.selectedImage()
	if !ok {
		m.infoBox = "No image selected"
		return
	}

	// the full reference: the short name would resolve to :latest
	imageName := selected.Reference
	getImage := m.getImage
	if getImage == nil {
		getImage = image.GetDetails
	}
	imageDetails, err := getImage(imageName)
	if err != nil {
		m.infoBox = fmt.Sprintf("Error inspecting image %s: %v", imageName, err)
	} else {
		createdDataTime, _ := time.Parse(time.RFC3339, imageDetails.Created)
		// adjust to readable local date time (2025-05-29T16:02:07Z)
		localTime := createdDataTime.Local()
		formattedDateTime := localTime.Format("Mon, 02 Jan 2006 15:04:05 -07")
		// convert bytes to megabytes
		sizeMB := float64(imageDetails.Size) / (1024 * 1024)
		m.infoBox = fmt.Sprintf("Name: %s \nID: %s \nSize: %.2fMB \nCreated: %s", imageDetails.Name, imageDetails.Id, sizeMB, formattedDateTime)
	}
}

func (m model) View() string {
	if m.width == 0 || m.height == 0 {
		return ""
	}
	if md := m.activeModal(); md != nil {
		return md.view(m)
	}

	_, rightWidth, topHeight, bottomHeight := m.layout()

	pane2 := m.imageTable.View()
	switch m.pane2 {
	case tabVolumes:
		pane2 = m.volumeTable.View()
	case tabNetworks:
		pane2 = m.networkTable.View()
	}
	leftWidth, _, _, _ := m.layout()
	box2 := paneStyle(m.focus == paneImages).Height(bottomHeight - 2).MaxHeight(bottomHeight).Render(pane2)
	// the tabs live in the top border: only its first line is replaced
	if first, rest, ok := strings.Cut(box2, "\n"); ok && lipgloss.Width(first) == leftWidth {
		box2 = borderTabsLine(leftWidth, pane2Tabs, m.pane2Index(), m.focus == paneImages) + "\n" + rest
	}
	tables := lipgloss.JoinVertical(lipgloss.Left,
		paneStyle(m.focus == paneContainers).Height(topHeight-2).MaxHeight(topHeight).Render(m.containersTable.View()),
		box2,
	)

	infoBoxStyle := paneStyle(m.focus == paneInfo).
		Width(rightWidth-2).
		Height(m.height-2).
		MaxHeight(m.height).
		Padding(0, 2)

	// the tab bar is always visible, whichever panel has the focus
	infoBox := lipgloss.JoinVertical(lipgloss.Left,
		m.containerTabs(),
		lipgloss.NewStyle().MaxHeight(max(1, m.height-3)).Render(m.infoBox),
	)
	if m.source == paneContainers {
		var content string
		switch m.containerTab {
		case containerLogsTab:
			if len(m.logLines) == 0 && m.logsErr == "" {
				content = lipgloss.NewStyle().Foreground(lipgloss.Color("240")).Render("Waiting for logs...")
				break
			}
			logs := m.logsView()
			bar := termui.Scrollbar(m.logsViewport.Height, m.logsViewport.TotalLineCount(), m.logsViewport.YOffset)
			content = lipgloss.JoinHorizontal(lipgloss.Top, logs, bar)
		case containerConfigTab:
			content = m.configView(max(1, rightWidth-6))
		case containerStatsTab:
			w := max(1, rightWidth-6)
			content = lipgloss.NewStyle().MaxWidth(w).MaxHeight(max(1, m.height-3)).Render(m.statsView(w))
		default:
			content = lipgloss.NewStyle().MaxHeight(max(1, m.height-3)).Render(m.infoBox)
		}
		infoBox = lipgloss.JoinVertical(lipgloss.Left,
			m.containerTabs(),
			content,
		)
	}

	return lipgloss.JoinHorizontal(lipgloss.Top,
		tables,
		infoBoxStyle.Render(infoBox),
	)
}

// statsView renders the resource usage of the selected container.
func (m model) statsView(width int) string {
	c, ok := m.selectedContainer()
	if !ok {
		return "No container selected"
	}
	e, known := m.statsCache[c.ID]
	if !known {
		return "Loading stats..."
	}
	// while the container is stopped or restarting the CLI has no samples.
	// Keep the last numbers on screen (dimmed notice) and keep polling, so the
	// stats come back by themselves.
	warn := lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
	age := ""
	if e.has {
		age = formatAge(m.clock().Sub(e.at))
	}
	footer := "live"
	if e.err != nil {
		msg := "Stats unavailable: " + e.err.Error()
		if errors.Is(e.err, container.ErrNotRunning) {
			msg = "Container not running, waiting for it..."
		}
		if !e.has {
			return msg
		}
		footer = warn.Render(msg + " (showing last sample, " + age + ")")
	} else if e.gen != m.statsGen {
		// cached sample shown while the fresh one is on its way
		footer = warn.Render("updating... (sample " + age + ")")
	}

	s := e.stats
	barWidth := min(max(width-16, 10), 40)
	label := lipgloss.NewStyle().Foreground(lipgloss.Color("240")).Width(8)

	memFrac := 0.0
	if s.MemoryLimitBytes > 0 {
		memFrac = float64(s.MemoryUsageBytes) / float64(s.MemoryLimitBytes)
	}

	lines := []string{
		label.Render("CPU") + termui.ProgressBar(s.CPUUtilization, barWidth) + fmt.Sprintf(" %5.1f%%", s.CPUPercent()),
		label.Render("Memory") + termui.ProgressBar(memFrac, barWidth) + fmt.Sprintf(" %5.1f%%", memFrac*100),
		label.Render("") + fmt.Sprintf("%s / %s", termui.FormatBytes(s.MemoryUsageBytes), termui.FormatBytes(s.MemoryLimitBytes)),
		"",
		label.Render("Network") + fmt.Sprintf("↓ %s   ↑ %s", termui.FormatBytes(s.NetworkRxBytes), termui.FormatBytes(s.NetworkTxBytes)),
		label.Render("Disk") + fmt.Sprintf("read %s   write %s", termui.FormatBytes(s.BlockReadBytes), termui.FormatBytes(s.BlockWriteBytes)),
		label.Render("Procs") + fmt.Sprintf("%d", s.NumProcesses),
		"",
	}
	if footer == "live" {
		footer = label.Render("") + footer
	}
	lines = append(lines, footer)
	return strings.Join(lines, "\n")
}

// formatAge renders how old a sample is, e.g. "12s ago".
func formatAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d >= time.Minute {
		return fmt.Sprintf("%dm%02ds ago", int(d/time.Minute), int(d%time.Minute/time.Second))
	}
	return fmt.Sprintf("%ds ago", int(d/time.Second))
}

func (m model) containerTabs() string {
	activeTab := lipgloss.NewStyle().
		Foreground(lipgloss.Color("229")).
		Background(lipgloss.Color("57")).
		Bold(true).
		Padding(0, 1)
	inactiveTab := lipgloss.NewStyle().
		Foreground(lipgloss.Color("240")).
		Padding(0, 1)

	headers := make([]string, 0, len(containerTabs)+1)
	for _, t := range containerTabs {
		if t == m.containerTab && m.source == paneContainers {
			headers = append(headers, activeTab.Render(t))
		} else {
			headers = append(headers, inactiveTab.Render(t))
		}
	}
	headers = append(headers, inactiveTab.Render(keyHelp+" keys"))
	if m.logNotice != "" && m.noticeVisible() {
		// room left in the panel (width - border - padding), minus the tabs
		_, rightWidth, _, _ := m.layout()
		room := rightWidth - 6 - lipgloss.Width(lipgloss.JoinHorizontal(lipgloss.Left, headers...)) - 2
		if room >= 4 {
			notice := lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Padding(0, 1)
			headers = append(headers, notice.Render(ansi.Truncate(m.logNotice, room, "…")))
		}
	}
	return lipgloss.JoinHorizontal(lipgloss.Left, headers...)
}

// noticeVisible reports whether the copy notice belongs to the tab on screen:
// a logs copy shows on the Logs tab, a Config copy only on the Config of the
// same container.
func (m model) noticeVisible() bool {
	if m.noticeFor != "" {
		return m.noticeFor == m.surfaceName()
	}
	return m.logsActive()
}

func main() {
	// containers table
	containers, err := container.ListAll()
	if err != nil {
		fmt.Println("Error listing containers:", err)
	}

	containerColumns := []table.Column{
		{Title: "Containers", Width: 22},
		{Title: "", Width: 10},
	}

	containersTable := table.New(
		table.WithColumns(containerColumns),
		table.WithFocused(true),
		table.WithHeight(5),
	)

	styleContainers := table.DefaultStyles()
	styleContainers.Header = styleContainers.Header.
		BorderStyle(lipgloss.NormalBorder()).
		BorderForeground(lipgloss.Color("240")).
		BorderBottom(true).
		Bold(true)
	styleContainers.Selected = styleContainers.Selected.
		Foreground(lipgloss.Color("229")).
		Background(lipgloss.Color("57")).
		Bold(false)
	containersTable.SetStyles(styleContainers)

	// Images table
	images, err := image.ListAll()
	if err != nil {
		fmt.Println("Error listing images:", err)
	}

	imageColumns := []table.Column{
		{Title: nameTitle, Width: 10},
		{Title: "", Width: 25},
	}

	imageTable := table.New(
		table.WithColumns(imageColumns),
		table.WithFocused(false),
		table.WithHeight(5),
	)

	styleImages := table.DefaultStyles()
	styleImages.Header = styleImages.Header.
		BorderStyle(lipgloss.NormalBorder()).
		BorderForeground(lipgloss.Color("240")).
		BorderBottom(true).
		Bold(true)
	styleImages.Selected = styleImages.Selected.
		Foreground(lipgloss.Color("229")).
		Background(lipgloss.Color("201")).
		Bold(false)
	imageTable.SetStyles(styleImages)

	// Volumes table (pane 2, second tab)
	volumeTable := table.New(
		table.WithColumns([]table.Column{{Title: nameTitle, Width: 10}, {Title: "", Width: 25}}),
		table.WithFocused(false),
		table.WithHeight(5),
	)
	styleVolumes := table.DefaultStyles()
	styleVolumes.Header = styleVolumes.Header.
		BorderStyle(lipgloss.NormalBorder()).
		BorderForeground(lipgloss.Color("240")).
		BorderBottom(true).
		Bold(true)
	styleVolumes.Selected = styleVolumes.Selected.
		Foreground(lipgloss.Color("229")).
		Background(lipgloss.Color("201")).
		Bold(false)
	volumeTable.SetStyles(styleVolumes)

	// Networks table (pane 2, third tab)
	networkTable := table.New(
		table.WithColumns([]table.Column{{Title: nameTitle, Width: 10}, {Title: "", Width: 15}}),
		table.WithFocused(false),
		table.WithHeight(5),
	)
	networkTable.SetStyles(styleVolumes)

	m := model{
		containersTable: containersTable,
		imageTable:      imageTable,
		volumeTable:     volumeTable,
		networkTable:    networkTable,
		listNetworks:    network.ListAll,
		listVolumes:     volume.ListAll,
		deleteVolumes:   volume.Delete,
		containerTab:    containerInfoTab,
		logsViewport:    viewport.New(infoBoxWidth, infoBoxRows),
		follow:          container.FollowLogs,
		copy:            defaultCopy,
		getContainer:    container.GetDetails,
		getConfig:       container.GetConfig,
		getStats:        container.GetStats,
		now:             time.Now,
		cfgViewport:     viewport.New(infoBoxWidth, infoBoxRows),
		getImage:        image.GetDetails,
		listImages:      image.ListAll,
		deleteImage:     image.Delete,
	}
	m.setContainers(containers)
	m.setImages(images)
	final, err := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion()).Run()
	if fm, ok := final.(model); ok {
		fm.stopLogs() // never leave a `container logs --follow` behind
	}
	if err != nil {
		fmt.Println("Error running program:", err)
		os.Exit(1)
	}
}

const (
	keyHelp    = "?"
	keyRestart = "r"
	keyStop    = "s"
	keyStart   = "u"
	keyToggle  = " "

	keyDelete    = "d"
	keyDeleteAll = "p"
)

// placeModal draws content in a rounded box centered on the terminal. The
// result never exceeds width x height.
func placeModal(width, height int, content string) string {
	box := lipgloss.NewStyle().
		BorderStyle(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("57")).
		Padding(1, 3).
		Render(content)
	placed := lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box)
	return lipgloss.NewStyle().MaxWidth(width).MaxHeight(height).Render(placed)
}

// --- dangling images ---

// danglingMarker prefixes the name of an image that has no tag.
const danglingMarker = "◌ "

// selectedImage returns the image under the images cursor.
func (m model) selectedImage() (image.Image, bool) {
	i := m.imageTable.Cursor()
	if i < 0 || i >= len(m.images) {
		return image.Image{}, false
	}
	return m.images[i], true
}

// imageRows builds the table rows and the title of the first column.
func imageRows(images []image.Image) ([]table.Row, string) {
	rows := make([]table.Row, len(images))
	dangling := 0
	for i, im := range images {
		name := im.Name
		if im.Dangling {
			name = danglingMarker + name
			dangling++
		}
		rows[i] = table.Row{name, im.Tag}
	}
	title := nameTitle
	if dangling > 0 {
		title = fmt.Sprintf("%s · %d dangling", nameTitle, dangling)
	}
	return rows, title
}

// setImages replaces the list and keeps the selection on the same reference.
// When it is gone the cursor keeps its index, clamped to the new length.
func (m *model) setImages(images []image.Image) {
	prev, hadPrev := m.selectedImage()
	idx := m.imageTable.Cursor()
	m.images = images
	rows, title := imageRows(images)
	if cols := m.imageTable.Columns(); len(cols) > 0 && cols[0].Title != title {
		cols = append([]table.Column(nil), cols...) // never write into a slice other copies of the model share
		cols[0].Title = title
		m.imageTable.SetColumns(cols)
	}
	m.imageTable.SetRows(rows)
	if len(rows) == 0 {
		return
	}
	cursor := min(max(idx, 0), len(rows)-1)
	if hadPrev {
		for i, im := range images {
			if im.Reference == prev.Reference {
				cursor = i
				break
			}
		}
	}
	m.imageTable.SetCursor(cursor)
}

// imageUser returns the ID of a container created from the image, if any.
// Any state counts: the CLI deletes an image even when a container uses it.
func (m model) imageUser(reference string) (string, bool) {
	for _, c := range m.containers {
		if c.Image == reference {
			return c.ID, true
		}
	}
	return "", false
}

// imageNotice shows a message about images in the details panel.
func (m *model) imageNotice(msg string) {
	m.source = paneImages
	m.infoBox = msg
}

// confirmState is a deletion waiting for the user's answer.
type confirmState struct {
	refs    []string // references that will be deleted
	skipped int      // dangling images left alone because a container uses them
}

// imageDeleteBlock says why the selected image cannot be deleted ("" when it
// can): only a dangling image that no container uses may go. It has no side
// effects, so the keybindings menu can use it too.
func (m model) imageDeleteBlock() (image.Image, string) {
	im, ok := m.selectedImage()
	switch {
	case !ok:
		return im, "No image selected"
	case !im.Dangling:
		return im, "Only dangling images can be deleted"
	}
	if id, used := m.imageUser(im.Reference); used {
		return im, "In use by " + id
	}
	return im, ""
}

// askDeleteSelected prepares the deletion of the selected image.
func (m *model) askDeleteSelected() {
	im, why := m.imageDeleteBlock()
	if why != "" {
		m.imageNotice(why)
		return
	}
	m.confirm = &confirmState{refs: []string{im.Reference}}
}

// danglingPlan returns the references of the dangling images that no
// container uses, how many dangling images exist and, when there is nothing to
// delete, the reason. It deletes one by one: `image prune` would also remove
// the ones in use.
func (m model) danglingPlan() (refs []string, dangling int, reason string) {
	for _, im := range m.images {
		if !im.Dangling {
			continue
		}
		dangling++
		if _, used := m.imageUser(im.Reference); !used {
			refs = append(refs, im.Reference)
		}
	}
	switch {
	case dangling == 0:
		reason = "No dangling images"
	case len(refs) == 0 && dangling == 1:
		reason = "The dangling image is in use"
	case len(refs) == 0:
		reason = fmt.Sprintf("All %d dangling images are in use", dangling)
	}
	return refs, dangling, reason
}

// askDeleteDangling prepares the deletion of every dangling image that no
// container uses.
func (m *model) askDeleteDangling() {
	refs, dangling, why := m.danglingPlan()
	if why != "" {
		m.imageNotice(why)
		return
	}
	m.confirm = &confirmState{refs: refs, skipped: dangling - len(refs)}
}

// runConfirm starts the confirmed deletion. Usage is checked again: a
// container may have been created from the image while the modal was open.
func (m *model) runConfirm() tea.Cmd {
	c := m.confirm
	m.confirm = nil
	var refs []string
	for _, ref := range c.refs {
		if _, used := m.imageUser(ref); !used {
			refs = append(refs, ref)
		}
	}
	skipped := c.skipped + len(c.refs) - len(refs)
	if len(refs) == 0 {
		m.imageNotice("Nothing deleted: the images are in use")
		return nil
	}
	m.deleting = true
	m.imageNotice("Deleting...")
	return deleteImagesCmd(m.deleteImage, m.listImages, refs, skipped)
}

// imagesDeletedMsg is the answer of deleteImagesCmd.
type imagesDeletedMsg struct {
	deleted []string
	failed  []imageFailure
	skipped int
	images  []image.Image // the list read after the deletions
	listErr error
}

type imageFailure struct {
	ref string
	err error
}

// summary is the text shown in the details panel once the deletion ends.
func (d imagesDeletedMsg) summary() string {
	var lines []string
	if n := len(d.deleted); n == 1 {
		lines = append(lines, "Deleted 1 image")
	} else if n > 1 {
		lines = append(lines, fmt.Sprintf("Deleted %d images", n))
	}
	for _, f := range d.failed {
		lines = append(lines, fmt.Sprintf("Failed to delete %s: %v", f.ref, f.err))
	}
	if d.skipped > 0 {
		lines = append(lines, fmt.Sprintf("Skipped %d in use", d.skipped))
	}
	if d.listErr != nil {
		lines = append(lines, "Could not refresh images: "+d.listErr.Error())
	}
	return strings.Join(lines, "\n")
}

// deleteImagesCmd deletes the references one by one and then reads the list
// again, all off the UI goroutine.
func deleteImagesCmd(del func(string) error, list func() ([]image.Image, error), refs []string, skipped int) tea.Cmd {
	return func() tea.Msg {
		msg := imagesDeletedMsg{skipped: skipped}
		for _, ref := range refs {
			err := errors.New("deleting is not available")
			if del != nil {
				err = del(ref)
			}
			if err != nil {
				msg.failed = append(msg.failed, imageFailure{ref, err})
			} else {
				msg.deleted = append(msg.deleted, ref)
			}
		}
		if list == nil {
			msg.listErr = errors.New("listing is not available")
		} else {
			msg.images, msg.listErr = list()
		}
		return msg
	}
}

// confirmModal asks before images are deleted (same look as the help modal).
func confirmModal(width, height int, c confirmState) string {
	title := "Delete dangling image?"
	if len(c.refs) > 1 {
		title = fmt.Sprintf("Delete %d dangling images?", len(c.refs))
	}
	textW := max(1, width-12) // border (2) + padding (6) + a margin
	line := func(s string) string { return ansi.Truncate(s, textW, "…") }

	shown := min(len(c.refs), max(1, height-12))
	var b strings.Builder
	b.WriteString(lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("229")).Render(line(title)) + "\n\n")
	for _, ref := range c.refs[:shown] {
		b.WriteString(line(ref) + "\n")
	}
	if more := len(c.refs) - shown; more > 0 {
		b.WriteString(line(fmt.Sprintf("… and %d more", more)) + "\n")
	}
	if c.skipped > 0 {
		b.WriteString("\n" + line(fmt.Sprintf("%d in use, skipped", c.skipped)) + "\n")
	}
	hint := lipgloss.NewStyle().Foreground(lipgloss.Color("240")).Bold(true)
	b.WriteString("\n" + hint.Render(line("y confirm   n or esc cancel")))
	return placeModal(width, height, b.String())
}

// --- volumes ---

const (
	// nameTitle heads the first column of the pane 2 tables: the tab in the
	// border says which list it is. The header row is kept (not removed)
	// because tableRowAt, clicks and tableColumns depend on its geometry.
	nameTitle  = "Name"
	markedMark = "✓ "
	unmarked   = "  "
	dotInUse   = "● in use"
	dotUnused  = "○ unused"
)

// volumeUsage returns the containers, in any state, that mount the named
// volume, sorted by ID. A volume is in use as soon as one container mounts it,
// running or not: the CLI refuses to delete it then.
func volumeUsage(containers []container.Container, name string) []container.Container {
	var users []container.Container
	for _, c := range containers {
		for _, v := range c.Volumes {
			if v == name {
				users = append(users, c)
				break
			}
		}
	}
	sort.SliceStable(users, func(a, b int) bool { return users[a].ID < users[b].ID })
	return users
}

// volumeUsers returns the IDs of the containers that mount the volume, sorted.
func volumeUsers(containers []container.Container, name string) []string {
	var ids []string
	for _, c := range volumeUsage(containers, name) {
		ids = append(ids, c.ID)
	}
	return ids
}

// volumeRows builds the table rows and the title of the first column, in the
// CLI's order. The status comes from the given containers.
func volumeRows(vols []volume.Volume, containers []container.Container, marked map[string]bool) ([]table.Row, string) {
	rows := make([]table.Row, len(vols))
	unused := 0
	for i, v := range vols {
		mark, status := unmarked, dotInUse
		if marked[v.Name] {
			mark = markedMark
		}
		if len(volumeUsers(containers, v.Name)) == 0 {
			status = dotUnused
			unused++
		}
		rows[i] = table.Row{mark + v.Name, status}
	}
	title := nameTitle
	if unused > 0 {
		title = fmt.Sprintf("%s · %d unused", nameTitle, unused)
	}
	return rows, title
}

// refreshVolumeRows redraws the volume table from the current list, containers
// and marks. The cursor stays where it is (clamped).
func (m *model) refreshVolumeRows() {
	cols := m.volumeTable.Columns()
	if len(cols) == 0 {
		return
	}
	rows, title := volumeRows(m.volumes, m.containers, m.marked)
	if len(m.volumes) == 0 {
		switch {
		case m.volLoading:
			rows = []table.Row{{"Loading volumes...", ""}}
		case m.volErr != "":
			rows = []table.Row{{"Could not list volumes", ""}}
		default:
			rows = []table.Row{{"No volumes", ""}}
		}
	}
	if cols[0].Title != title {
		cols = append([]table.Column(nil), cols...) // never write into a slice other copies of the model share
		cols[0].Title = title
		m.volumeTable.SetColumns(cols)
	}
	if !reflect.DeepEqual(rows, m.volShown) {
		m.volShown = rows
		m.volumeTable.SetRows(rows)
	}
	if m.volumeTable.Cursor() >= len(rows) {
		m.volumeTable.SetCursor(len(rows) - 1)
	}
}

// selectedVolume returns the volume under the cursor of the volume table.
func (m model) selectedVolume() (volume.Volume, bool) {
	i := m.volumeTable.Cursor()
	if i < 0 || i >= len(m.volumes) {
		return volume.Volume{}, false
	}
	return m.volumes[i], true
}

// setVolumes replaces the list. The cursor stays on the same name, or keeps
// its index (clamped) when it is gone; marks of vanished volumes are dropped.
func (m *model) setVolumes(vols []volume.Volume) {
	prev, hadPrev := m.selectedVolume()
	idx := m.volumeTable.Cursor()
	m.volumes, m.volLoaded = vols, true

	if len(m.marked) > 0 {
		exists := make(map[string]bool, len(vols))
		for _, v := range vols {
			exists[v.Name] = true
		}
		kept := make(map[string]bool, len(m.marked))
		for n := range m.marked {
			if exists[n] {
				kept[n] = true
			}
		}
		m.marked = kept
	}
	m.refreshVolumeRows()
	names := make([]string, len(vols))
	for i, v := range vols {
		names[i] = v.Name
	}
	m.volumeTable.SetCursor(keepCursor(names, prev.Name, hadPrev, idx))
}

// toggleMark marks or unmarks the volume under the cursor.
func (m *model) toggleMark() {
	v, ok := m.selectedVolume()
	if !ok {
		return
	}
	marked := make(map[string]bool, len(m.marked)+1)
	for n := range m.marked {
		marked[n] = true
	}
	if marked[v.Name] {
		delete(marked, v.Name)
	} else {
		marked[v.Name] = true
	}
	m.marked = marked
	m.refreshVolumeRows()
}

// volumeNotice shows a message about volumes in the details panel.
func (m *model) volumeNotice(msg string) {
	m.source = paneVolumes
	m.infoBox = msg
}

// volumesListMsg is the answer of listVolumesCmd.
type volumesListMsg struct {
	gen     int
	volumes []volume.Volume
	err     error
}

func listVolumesCmd(gen int, list func() ([]volume.Volume, error)) tea.Cmd {
	return func() tea.Msg {
		if list == nil {
			return volumesListMsg{gen: gen, err: errors.New("listing is not available")}
		}
		vols, err := list()
		return volumesListMsg{gen: gen, volumes: vols, err: err}
	}
}

// --- networks ---

// networkUsage returns the containers, in any state, that reference the named
// network (configured or attached), sorted by ID.
func networkUsage(containers []container.Container, name string) []container.Container {
	var users []container.Container
	for _, c := range containers {
		for _, n := range c.Networks {
			if n == name {
				users = append(users, c)
				break
			}
		}
	}
	sort.SliceStable(users, func(a, b int) bool { return users[a].ID < users[b].ID })
	return users
}

// networkUsers returns the IDs of the containers that reference the network,
// sorted.
func networkUsers(containers []container.Container, name string) []string {
	var ids []string
	for _, c := range networkUsage(containers, name) {
		ids = append(ids, c.ID)
	}
	return ids
}

const (
	markNetInUse  = "● "
	markNetUnused = "○ "
)

// networkRows builds the table rows and the title of the first column, in the
// CLI's order. In-use state comes from the given containers.
func networkRows(nets []network.Network, containers []container.Container) ([]table.Row, string) {
	rows := make([]table.Row, len(nets))
	unused := 0
	for i, n := range nets {
		mark := markNetInUse
		if len(networkUsers(containers, n.Name)) == 0 {
			mark = markNetUnused
			unused++
		}
		rows[i] = table.Row{mark + n.Name, n.IPv4Subnet}
	}
	title := nameTitle
	if unused > 0 {
		title = fmt.Sprintf("%s · %d unused", nameTitle, unused)
	}
	return rows, title
}

// networkColumns sizes the two columns for a table `inner` cells wide (cells
// add 2 columns of padding each). The name has priority: the subnet gets the
// rest, up to the 15 cells of a /24 with a prefix, and shrinks to a single
// cell when the room is tight.
func networkColumns(cols []table.Column, inner int) []table.Column {
	if len(cols) < 2 {
		return cols
	}
	const subnetMax, nameMin = 15, 12
	avail := max(2, inner-4)
	sub := min(subnetMax, avail-nameMin)
	if sub < 4 {
		sub = 1
	}
	cols[1].Width = sub
	cols[0].Width = max(1, avail-sub)
	return cols
}

// fitSubnet shortens "192.168.64.0/24" to "192.168.64.0" when the column is
// too narrow for the prefix length; the table cuts what still does not fit.
func fitSubnet(subnet string, width int) string {
	if len(subnet) <= width {
		return subnet
	}
	if i := strings.IndexByte(subnet, '/'); i > 0 {
		return subnet[:i]
	}
	return subnet
}

// refreshNetworkRows redraws the network table from the current list and
// containers. The cursor stays where it is (clamped).
func (m *model) refreshNetworkRows() {
	cols := m.networkTable.Columns()
	if len(cols) == 0 {
		return
	}
	rows, title := networkRows(m.networks, m.containers)
	for _, r := range rows {
		r[1] = fitSubnet(r[1], cols[1].Width)
	}
	if len(m.networks) == 0 {
		switch {
		case m.netLoading:
			rows = []table.Row{{"Loading networks...", ""}}
		case m.netErr != "":
			rows = []table.Row{{"Could not list networks", ""}}
		default:
			rows = []table.Row{{"No networks", ""}}
		}
	}
	if cols[0].Title != title {
		cols = append([]table.Column(nil), cols...) // never write into a slice other copies of the model share
		cols[0].Title = title
		m.networkTable.SetColumns(cols)
	}
	if !reflect.DeepEqual(rows, m.netShown) {
		m.netShown = rows
		m.networkTable.SetRows(rows)
	}
	if m.networkTable.Cursor() >= len(rows) {
		m.networkTable.SetCursor(len(rows) - 1)
	}
}

// selectedNetwork returns the network under the cursor of the network table.
func (m model) selectedNetwork() (network.Network, bool) {
	i := m.networkTable.Cursor()
	if i < 0 || i >= len(m.networks) {
		return network.Network{}, false
	}
	return m.networks[i], true
}

// setNetworks replaces the list. The cursor stays on the same name, or keeps
// its index (clamped) when it is gone.
func (m *model) setNetworks(nets []network.Network) {
	prev, hadPrev := m.selectedNetwork()
	idx := m.networkTable.Cursor()
	m.networks, m.netLoaded = nets, true
	m.refreshNetworkRows()
	names := make([]string, len(nets))
	for i, n := range nets {
		names[i] = n.Name
	}
	m.networkTable.SetCursor(keepCursor(names, prev.Name, hadPrev, idx))
}

// keepCursor returns the table cursor after a list refresh: the row of the
// previously selected name while it still exists, otherwise the old index
// clamped to the new list (0 for an empty list). Volumes and networks share it.
func keepCursor(names []string, prev string, hadPrev bool, idx int) int {
	if len(names) == 0 {
		return 0
	}
	if hadPrev {
		for i, n := range names {
			if n == prev {
				return i
			}
		}
	}
	return min(max(idx, 0), len(names)-1)
}

// networkNotice shows a message about networks in the details panel.
func (m *model) networkNotice(msg string) {
	m.source = paneNetworks
	m.infoBox = msg
}

// networksListMsg is the answer of listNetworksCmd.
type networksListMsg struct {
	gen      int
	networks []network.Network
	err      error
}

func listNetworksCmd(gen int, list func() ([]network.Network, error)) tea.Cmd {
	return func() tea.Msg {
		if list == nil {
			return networksListMsg{gen: gen, err: errors.New("listing is not available")}
		}
		nets, err := list()
		return networksListMsg{gen: gen, networks: nets, err: err}
	}
}

// loadNetworkInfo shows the selected network in the details panel. Everything
// comes from the list; the status from the live containers at that moment (the
// details are not refreshed afterwards).
func (m *model) loadNetworkInfo() {
	m.source = paneNetworks
	n, ok := m.selectedNetwork()
	if !ok {
		m.infoBox = "No network selected"
		return
	}
	m.infoBox = networkDetails(n, m.containers)
}

const builtinRoleLabel = "com.apple.container.resource.role"

// networkDetails is the text of the details panel for a network. Fields the
// CLI did not give are omitted.
func networkDetails(n network.Network, containers []container.Container) string {
	status := "Unused"
	if users := networkUsage(containers, n.Name); len(users) > 0 {
		parts := make([]string, len(users))
		for i, c := range users {
			parts[i] = fmt.Sprintf("%s (%s)", c.ID, c.State)
		}
		status = "In use by: " + strings.Join(parts, ", ")
	}
	created := n.Created
	if t, err := time.Parse(time.RFC3339, n.Created); err == nil {
		created = t.Local().Format("Mon, 02 Jan 2006 15:04:05 -07")
	}
	lines := []string{"Name: " + n.Name}
	if n.Labels[builtinRoleLabel] == "builtin" {
		lines = append(lines, "Role: builtin")
	}
	lines = append(lines, "Status: "+status)
	for _, f := range []struct{ label, value string }{
		{"Mode", n.Mode},
		{"IPv4 subnet", n.IPv4Subnet},
		{"IPv4 gateway", n.IPv4Gateway},
		{"IPv6 subnet", n.IPv6Subnet},
		{"Plugin", n.Plugin},
		{"Created", created},
	} {
		if f.value != "" {
			lines = append(lines, f.label+": "+f.value)
		}
	}
	for _, kv := range []struct {
		label string
		m     map[string]string
	}{{"Labels", n.Labels}, {"Options", n.Options}} {
		if len(kv.m) == 0 {
			continue
		}
		keys := make([]string, 0, len(kv.m))
		for k := range kv.m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		lines = append(lines, kv.label+":")
		for _, k := range keys {
			lines = append(lines, fmt.Sprintf("  %s=%s", k, kv.m[k]))
		}
	}
	return strings.Join(lines, "\n")
}

// pane2Tab is the active tab of pane 2.
type pane2Tab int

const (
	tabImages pane2Tab = iota
	tabVolumes
	tabNetworks
)

// pane2Tabs are the labels of the tabs of pane 2, in the order of pane2Tab.
// To add a tab: add its pane2Tab constant and label here, give it a table
// (focusPane, resize, update, View, clickList), extend switchPane2Tab for its
// load, and add registry entries plus effectCases.
var pane2Tabs = []string{"Images", "Volumes", "Networks"}

// pane2Index is the index of the active tab of pane 2 in pane2Tabs.
func (m model) pane2Index() int { return int(m.pane2) }

// pane2Spans is where the tab labels sit in the top border of pane 2.
func (m model) pane2Spans() []tabSpan {
	leftW, _, _, _ := m.layout()
	return borderTabSpans(leftW, pane2Tabs, m.pane2Index())
}

// switchPane2Tab shows the tab `target` of pane 2 (wrapping around, so
// index+1 and index-1 work for any number of tabs). It is the only place that
// changes the view, for keys and clicks alike. Entering the volumes or the
// networks tab reads its list again (never polled). It does not move the
// focus; when the pane has it, the table that becomes visible takes the
// keyboard.
func (m *model) switchPane2Tab(target int) tea.Cmd {
	n := len(pane2Tabs)
	tab := pane2Tab((target%n + n) % n)
	if tab == m.pane2 {
		return nil
	}
	m.pane2 = tab
	if m.focus == paneImages {
		m.focusPane(paneImages)
	}
	switch tab {
	case tabVolumes:
		if m.deleting {
			return nil // the deletion re-lists when it ends
		}
		m.volGen++
		m.volLoading = true
		m.refreshVolumeRows()
		return listVolumesCmd(m.volGen, m.listVolumes)
	case tabNetworks:
		m.netGen++
		m.netLoading = true
		m.refreshNetworkRows()
		return listNetworksCmd(m.netGen, m.listNetworks)
	}
	return nil
}

// tabSpan is a tab label placed in a border line: columns [start, end) of the
// line hold text, the (maybe truncated) label of tabs[idx].
type tabSpan struct {
	idx, start, end int
	text            string
}

// borderTabSpans lays the labels out in the top border of a pane `width`
// columns wide: corner, one border glyph, then the labels separated by one
// glyph. When they do not fit, the longest labels are cut with an ellipsis;
// when even one cell per label is too much, only the active label is kept
// (cut if needed); with no room at all there are none. The same layout draws
// the line (borderTabsLine) and maps clicks (tabAt).
func borderTabSpans(width int, tabs []string, active int) []tabSpan {
	inner := width - 2
	n := len(tabs)
	if n == 0 || inner < 2 {
		return nil
	}
	if active < 0 || active >= n {
		active = 0
	}
	widths := make([]int, n)
	sum := 0
	for i, t := range tabs {
		widths[i] = ansi.StringWidth(t)
		sum += widths[i]
	}
	keep := make([]int, 0, n)
	avail := inner - 1 - (n - 1) // room for the labels
	if avail >= n {
		for i := range tabs {
			keep = append(keep, i)
		}
		for sum > avail {
			longest := 0
			for i := range widths {
				if widths[i] >= widths[longest] {
					longest = i
				}
			}
			widths[longest]--
			sum--
		}
	} else {
		keep = append(keep, active)
		widths[active] = min(widths[active], inner-1)
	}
	spans := make([]tabSpan, 0, len(keep))
	x := 2
	for _, i := range keep {
		text := tabs[i]
		if ansi.StringWidth(text) > widths[i] {
			text = ansi.Truncate(text, widths[i], "…")
		}
		w := ansi.StringWidth(text) // a wide rune can make the cut label narrower
		spans = append(spans, tabSpan{idx: i, start: x, end: x + w, text: text})
		x += w + 1
	}
	return spans
}

// tabAt returns the tab drawn at column x of the border line.
func tabAt(spans []tabSpan, x int) (int, bool) {
	for _, sp := range spans {
		if x >= sp.start && x < sp.end {
			return sp.idx, true
		}
	}
	return 0, false
}

var (
	borderTabActive   = lipgloss.NewStyle().Foreground(lipgloss.Color("229")).Background(lipgloss.Color("57")).Bold(true)
	borderTabInactive = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
)

// borderTabsLine is the top border of a pane `width` columns wide with the tab
// labels drawn in it, lazygit style: ┏━Images━Volumes━━━━┓. It uses the glyphs
// and color of paneStyle(focused); the active tab is highlighted and the
// others dim. The result is always exactly `width` columns wide.
func borderTabsLine(width int, tabs []string, active int, focused bool) string {
	if width <= 0 {
		return ""
	}
	b, color := lipgloss.NormalBorder(), lipgloss.Color("240")
	if focused {
		b, color = lipgloss.ThickBorder(), lipgloss.Color("39")
	}
	line := lipgloss.NewStyle().Foreground(color)
	var sb strings.Builder
	sb.WriteString(line.Render(b.TopLeft))
	if width == 1 {
		return sb.String()
	}
	cur := 1
	for _, sp := range borderTabSpans(width, tabs, active) {
		sb.WriteString(line.Render(strings.Repeat(b.Top, sp.start-cur)))
		if sp.idx == active {
			sb.WriteString(borderTabActive.Render(sp.text))
		} else {
			sb.WriteString(borderTabInactive.Render(sp.text))
		}
		cur = sp.end
	}
	sb.WriteString(line.Render(strings.Repeat(b.Top, width-1-cur) + b.TopRight))
	return sb.String()
}

// loadVolumeInfo shows the selected volume in the details panel. Everything
// comes from the list; the status from the live containers.
func (m *model) loadVolumeInfo() {
	m.source = paneVolumes
	v, ok := m.selectedVolume()
	if !ok {
		m.infoBox = "No volume selected"
		return
	}
	m.infoBox = volumeDetails(v, m.containers)
}

func volumeDetails(v volume.Volume, containers []container.Container) string {
	status := "Unused"
	if users := volumeUsage(containers, v.Name); len(users) > 0 {
		parts := make([]string, len(users))
		for i, c := range users {
			parts[i] = fmt.Sprintf("%s (%s)", c.ID, c.State)
		}
		status = "In use by: " + strings.Join(parts, ", ")
	}
	created := v.Created
	if t, err := time.Parse(time.RFC3339, v.Created); err == nil {
		created = t.Local().Format("Mon, 02 Jan 2006 15:04:05 -07")
	}
	lines := []string{
		"Name: " + v.Name,
		"Status: " + status,
		"Driver: " + v.Driver,
		"Format: " + v.Format,
		"Capacity: " + termui.FormatBytes(v.CapacityBytes) + " (provisioned, not used space)",
		"Created: " + created,
		"Mount source: " + v.Source,
	}
	if len(v.Labels) > 0 {
		keys := make([]string, 0, len(v.Labels))
		for k := range v.Labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		lines = append(lines, "Labels:")
		for _, k := range keys {
			lines = append(lines, fmt.Sprintf("  %s=%s", k, v.Labels[k]))
		}
	}
	return strings.Join(lines, "\n")
}

// volSkip is a volume that cannot be deleted because containers mount it.
type volSkip struct {
	name  string
	users []string
}

func (s volSkip) String() string {
	return fmt.Sprintf("%s is in use by %s", s.name, strings.Join(s.users, ", "))
}

// volConfirmState is a volume deletion waiting for the user's answer.
type volConfirmState struct {
	names   []string // exactly what will be deleted
	skipped []volSkip
}

// volumeDeletePlan returns the volumes that `d` would delete (the marked ones,
// or the one under the cursor when none is marked), the ones skipped because a
// container mounts them and, when nothing can be deleted, the reason. It has no
// side effects. A volume mounted by any container is never a target.
func (m model) volumeDeletePlan() (names []string, skipped []volSkip, reason string) {
	var targets []string
	for _, v := range m.volumes {
		if m.marked[v.Name] {
			targets = append(targets, v.Name)
		}
	}
	if len(targets) == 0 {
		v, ok := m.selectedVolume()
		if !ok {
			return nil, nil, "No volume selected"
		}
		targets = []string{v.Name}
	}
	for _, n := range targets {
		if users := volumeUsers(m.containers, n); len(users) > 0 {
			skipped = append(skipped, volSkip{n, users})
		} else {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		reason = skipLines(skipped)
	}
	return names, skipped, reason
}

// askDeleteVolumes prepares the deletion of the volumes of volumeDeletePlan.
func (m *model) askDeleteVolumes() {
	names, skipped, why := m.volumeDeletePlan()
	if why != "" {
		m.volumeNotice(why)
		return
	}
	m.volConfirm = &volConfirmState{names: names, skipped: skipped}
}

func skipLines(skipped []volSkip) string {
	lines := make([]string, len(skipped))
	for i, s := range skipped {
		lines[i] = s.String()
	}
	return strings.Join(lines, "\n")
}

// runVolConfirm starts the confirmed deletion. Usage is checked again against
// the current containers: one may have been created while the modal was open.
func (m *model) runVolConfirm() tea.Cmd {
	c := m.volConfirm
	m.volConfirm = nil
	skipped := append([]volSkip(nil), c.skipped...)
	var names []string
	for _, n := range c.names {
		if users := volumeUsers(m.containers, n); len(users) > 0 {
			skipped = append(skipped, volSkip{n, users})
		} else {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		m.volumeNotice("Nothing deleted:\n" + skipLines(skipped))
		return nil
	}
	m.deleting = true
	m.volGen++ // lists requested before this point are stale
	m.volumeNotice("Deleting...")
	return deleteVolumesCmd(m.deleteVolumes, m.listVolumes, names, skipped)
}

type volFailure struct {
	name string
	msg  string
}

// volumesDeletedMsg is the answer of deleteVolumesCmd. What was deleted is
// decided by the list read afterwards, not by the CLI's answer: it exits 0
// even when it refuses.
type volumesDeletedMsg struct {
	deleted    []string
	failed     []volFailure
	unverified []string // delete reported no error but the list could not be read
	skipped    []volSkip
	volumes    []volume.Volume
	listErr    error
}

// classifyDeletion compares the requested names with the volumes that still
// exist. errs holds the CLI's message per name.
func classifyDeletion(requested []string, errs map[string]error, after []volume.Volume, listErr error) (deleted []string, failed []volFailure, unverified []string) {
	present := map[string]bool{}
	for _, v := range after {
		present[v.Name] = true
	}
	for _, n := range requested {
		err := errs[n]
		switch {
		case listErr != nil && err != nil:
			failed = append(failed, volFailure{n, err.Error()})
		case listErr != nil:
			unverified = append(unverified, n)
		case !present[n]:
			deleted = append(deleted, n)
		case err != nil:
			failed = append(failed, volFailure{n, err.Error()})
		default:
			failed = append(failed, volFailure{n, "still exists after delete"})
		}
	}
	return
}

// summary is the text shown in the details panel once the deletion ends.
func (d volumesDeletedMsg) summary() string {
	var lines []string
	if n := len(d.deleted); n == 1 {
		lines = append(lines, "Deleted 1 volume: "+d.deleted[0])
	} else if n > 1 {
		lines = append(lines, fmt.Sprintf("Deleted %d volumes: %s", n, strings.Join(d.deleted, ", ")))
	}
	for _, f := range d.failed {
		lines = append(lines, fmt.Sprintf("Failed to delete %s: %s", f.name, f.msg))
	}
	if len(d.unverified) > 0 {
		lines = append(lines, "Not verified: "+strings.Join(d.unverified, ", "))
	}
	for _, s := range d.skipped {
		lines = append(lines, "Skipped: "+s.String())
	}
	if d.listErr != nil {
		lines = append(lines, "Could not refresh volumes: "+d.listErr.Error())
	}
	return strings.Join(lines, "\n")
}

// deleteVolumesCmd deletes the names one by one (so each failure has its own
// message) and then lists the volumes again, all off the UI goroutine.
func deleteVolumesCmd(del func(names ...string) error, list func() ([]volume.Volume, error), names []string, skipped []volSkip) tea.Cmd {
	return func() tea.Msg {
		errs := map[string]error{}
		for _, n := range names {
			err := errors.New("deleting is not available")
			if del != nil {
				err = del(n)
			}
			if err != nil {
				errs[n] = err
			}
		}
		msg := volumesDeletedMsg{skipped: skipped}
		if list == nil {
			msg.listErr = errors.New("listing is not available")
		} else {
			msg.volumes, msg.listErr = list()
		}
		msg.deleted, msg.failed, msg.unverified = classifyDeletion(names, errs, msg.volumes, msg.listErr)
		return msg
	}
}

// volumeConfirmModal asks before volumes are deleted. The warning and the key
// hint are always shown; the lists give way when the terminal is short.
func volumeConfirmModal(width, height int, c volConfirmState) string {
	title := "Delete volume?"
	if len(c.names) > 1 {
		title = fmt.Sprintf("Delete %d volumes?", len(c.names))
	}
	textW := max(1, width-12)
	line := func(s string) string { return ansi.Truncate(s, textW, "…") }

	avail := max(2, height-14) // rows left for the two lists
	skippedShown := min(len(c.skipped), avail/3)
	namesShown := min(len(c.names), max(1, avail-skippedShown))

	var b strings.Builder
	b.WriteString(lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("229")).Render(line(title)) + "\n\n")
	for _, n := range c.names[:namesShown] {
		b.WriteString(line("• "+n) + "\n")
	}
	if more := len(c.names) - namesShown; more > 0 {
		b.WriteString(line(fmt.Sprintf("… and %d more", more)) + "\n")
	}
	if len(c.skipped) > 0 {
		b.WriteString("\n" + line(fmt.Sprintf("%d in use, skipped:", len(c.skipped))) + "\n")
		for _, s := range c.skipped[:skippedShown] {
			b.WriteString(line("• "+s.String()) + "\n")
		}
		if more := len(c.skipped) - skippedShown; more > 0 {
			b.WriteString(line(fmt.Sprintf("… and %d more", more)) + "\n")
		}
	}
	warn := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("196"))
	b.WriteString("\n" + warn.Render(line("Deleting a volume permanently destroys its data.")) + "\n")
	hint := lipgloss.NewStyle().Foreground(lipgloss.Color("240")).Bold(true)
	b.WriteString("\n" + hint.Render(line("y confirm   n or esc cancel")))
	return placeModal(width, height, b.String())
}

// --- keybindings menu ---

// Sections of the keybindings menu. The focused panel's section comes first,
// Global last.
const (
	secContainers = "Containers"
	secImages     = "Images"
	secVolumes    = "Volumes"
	secNetworks   = "Networks"
	secDetails    = "Details"
	secGlobal     = "Global"
)

// command is one entry of the keybindings menu, and the single source of what
// the menu shows. Executing a command injects msg through Update, so there is
// no second dispatch: the key handlers in update stay the only implementation.
// A command with a zero msg is informational (mouse, wheel...): it is listed,
// dimmed, and cannot be run.
type command struct {
	keys    string                       // as shown in the key column
	msg     tea.KeyMsg                   // what to inject; zero for informational rows
	desc    string                       // description
	section string                       // sec* constant
	when    func(m model) bool           // visible in this context (nil: always, in its section)
	state   func(m model) (bool, string) // can it run now? (nil: always); the string says why not
}

// executable reports whether the command can be run from the menu.
func (c command) executable() bool { return c.msg.Type != 0 }

func runeMsg(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

var (
	msgEnter    = tea.KeyMsg{Type: tea.KeyEnter}
	msgSpace    = tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}
	msgEsc      = tea.KeyMsg{Type: tea.KeyEsc}
	msgTab      = tea.KeyMsg{Type: tea.KeyTab}
	msgShiftTab = tea.KeyMsg{Type: tea.KeyShiftTab}
)

// state functions: pure, they never touch the model.

func stateNeedContainer(m model) (bool, string) {
	if _, ok := m.selectedContainer(); !ok {
		return false, "No container selected"
	}
	return true, ""
}

func stateContainerAction(m model) (bool, string) {
	c, ok := m.selectedContainer()
	if !ok {
		return false, "No container selected"
	}
	if _, busy := m.pending[c.ID]; busy && !m.settling[c.ID] {
		return false, "Another action is running on " + c.ID
	}
	return true, ""
}

func stateCursorOnRow(m model) (bool, string) {
	if cur := m.containersTable.Cursor(); cur < 0 || cur >= len(m.rows) {
		return false, "Nothing selected"
	}
	return true, ""
}

func stateNeedImage(m model) (bool, string) {
	if _, ok := m.selectedImage(); !ok {
		return false, "No image selected"
	}
	return true, ""
}

func stateNeedVolume(m model) (bool, string) {
	if _, ok := m.selectedVolume(); !ok {
		return false, "No volume selected"
	}
	return true, ""
}

func stateNeedNetwork(m model) (bool, string) {
	if _, ok := m.selectedNetwork(); !ok {
		return false, "No network selected"
	}
	return true, ""
}

func stateJumpTo2(m model) (bool, string) {
	if m.focus == paneImages {
		return false, "Panel 2 is already focused"
	}
	return true, ""
}

const reasonDeleting = "A deletion is already running"

func stateDeleteImage(m model) (bool, string) {
	if m.deleting {
		return false, reasonDeleting
	}
	if _, why := m.imageDeleteBlock(); why != "" {
		return false, why
	}
	return true, ""
}

func stateDeleteDangling(m model) (bool, string) {
	if m.deleting {
		return false, reasonDeleting
	}
	if _, _, why := m.danglingPlan(); why != "" {
		return false, why
	}
	return true, ""
}

func stateDeleteVolumes(m model) (bool, string) {
	if m.deleting {
		return false, reasonDeleting
	}
	if _, _, why := m.volumeDeletePlan(); why != "" {
		return false, why
	}
	return true, ""
}

func whenDetailsOfContainer(m model) bool { return m.source == paneContainers }
func whenDetailsOfOther(m model) bool     { return m.source != paneContainers }
func whenLogs(m model) bool               { return m.logsActive() }
func whenDetailsFocused(m model) bool     { return m.focus == paneInfo }
func whenConfig(m model) bool {
	return m.source == paneContainers && m.containerTab == containerConfigTab
}

// commands is the registry the keybindings menu is built from. To add a
// shortcut: handle the key in update AND add an entry here (with its when and
// state). TestRegistryMatchesRealKeyDispatch fails when they drift apart.
var commands = []command{
	// Containers (focus on pane 1)
	{keys: "enter", msg: msgEnter, desc: "Load details of the selection", section: secContainers, state: stateNeedContainer},
	{keys: "space", msg: msgSpace, desc: "Collapse / expand project group", section: secContainers, state: stateCursorOnRow},
	{keys: keyStart, msg: runeMsg(keyStart), desc: "Start container", section: secContainers, state: stateContainerAction},
	{keys: keyStop, msg: runeMsg(keyStop), desc: "Stop container", section: secContainers, state: stateContainerAction},
	{keys: keyRestart, msg: runeMsg(keyRestart), desc: "Restart container", section: secContainers, state: stateContainerAction},
	{keys: "[ / ]", msg: runeMsg("]"), desc: "Prev / next tab (Info / Logs / Stats / Config)", section: secContainers},
	{keys: "↑/↓", desc: "Move selection", section: secContainers},
	{keys: "click", desc: "Click a row to open it", section: secContainers},

	// Images (pane 2, images view)
	{keys: "enter", msg: msgEnter, desc: "Load details of the selection", section: secImages, state: stateNeedImage},
	{keys: keyDelete, msg: runeMsg(keyDelete), desc: "Delete selected dangling image", section: secImages, state: stateDeleteImage},
	{keys: keyDeleteAll, msg: runeMsg(keyDeleteAll), desc: "Delete all dangling images", section: secImages, state: stateDeleteDangling},
	{keys: "[", msg: runeMsg("["), desc: "Previous tab", section: secImages},
	{keys: "]", msg: runeMsg("]"), desc: "Next tab", section: secImages},
	{keys: "click tab", desc: "Click a tab to switch", section: secImages},
	{keys: "↑/↓", desc: "Move selection", section: secImages},
	{keys: "click", desc: "Click a row to select it and load its details", section: secImages},

	// Volumes (pane 2, volumes view)
	{keys: "enter", msg: msgEnter, desc: "Load details of the selection", section: secVolumes, state: stateNeedVolume},
	{keys: "space", msg: msgSpace, desc: "Mark / unmark volume", section: secVolumes, state: stateNeedVolume},
	{keys: keyDelete, msg: runeMsg(keyDelete), desc: "Delete marked volumes (or the selected one)", section: secVolumes, state: stateDeleteVolumes},
	{keys: "[", msg: runeMsg("["), desc: "Previous tab", section: secVolumes},
	{keys: "]", msg: runeMsg("]"), desc: "Next tab", section: secVolumes},
	{keys: "click tab", desc: "Click a tab to switch", section: secVolumes},
	{keys: "↑/↓", desc: "Move selection", section: secVolumes},
	{keys: "click", desc: "Click a row to select it and load its details", section: secVolumes},

	// Networks (pane 2, networks view; read-only)
	{keys: "enter", msg: msgEnter, desc: "Load details of the selection", section: secNetworks, state: stateNeedNetwork},
	{keys: "[", msg: runeMsg("["), desc: "Previous tab", section: secNetworks},
	{keys: "]", msg: runeMsg("]"), desc: "Next tab", section: secNetworks},
	{keys: "click tab", desc: "Click a tab to switch", section: secNetworks},
	{keys: "↑/↓", desc: "Move selection", section: secNetworks},
	{keys: "click", desc: "Click a row to select it and load its details", section: secNetworks},

	// Details (pane 3)
	{keys: "enter", msg: msgEnter, desc: "Reload the current tab", section: secDetails, when: whenDetailsOfContainer, state: stateNeedContainer},
	{keys: "[", msg: runeMsg("["), desc: "Previous tab (Info / Logs / Stats / Config)", section: secDetails, when: whenDetailsOfContainer},
	{keys: "]", msg: runeMsg("]"), desc: "Next tab (Info / Logs / Stats / Config)", section: secDetails, when: whenDetailsOfContainer},
	{keys: "esc", msg: msgEsc, desc: "Back to the list (first clears a text selection)", section: secDetails, when: whenDetailsFocused},
	{keys: "↑/↓", desc: "Scroll the logs (also the mouse wheel)", section: secDetails, when: whenLogs},
	{keys: "drag", desc: "Select logs text and copy it", section: secDetails, when: whenLogs},
	{keys: "↑/↓", desc: "Scroll the config (also the mouse wheel)", section: secDetails, when: whenConfig},
	{keys: "drag", desc: "Select config text and copy it", section: secDetails, when: whenConfig},
	{keys: "—", desc: "Read-only: pick items in their panel", section: secDetails, when: whenDetailsOfOther},

	// Global
	{keys: "h", msg: runeMsg("h"), desc: "Previous panel", section: secGlobal},
	{keys: "l", msg: runeMsg("l"), desc: "Next panel", section: secGlobal},
	{keys: "tab", msg: msgTab, desc: "Next panel", section: secGlobal},
	{keys: "shift+tab", msg: msgShiftTab, desc: "Previous panel", section: secGlobal},
	{keys: "1 2 3 / 0", msg: runeMsg("2"), desc: "Jump to panel 1 / 2 / 3 (0 = 3); enter runs 2", section: secGlobal, state: stateJumpTo2},
	{keys: "click", desc: "Click a panel to focus it", section: secGlobal},
	{keys: keyHelp, desc: "Show / hide this keybindings menu", section: secGlobal},
	{keys: "q, ctrl+c", msg: runeMsg("q"), desc: "Quit", section: secGlobal},
}

// commandState says whether the command can run now and, when it cannot, why.
// It is pure: it reads the model and never changes it.
func (m model) commandState(c command) (enabled bool, reason string) {
	if !c.executable() {
		return false, ""
	}
	if c.state == nil {
		return true, ""
	}
	return c.state(m)
}

// menuSection is the section of the focused panel.
func (m model) menuSection() string {
	switch m.focus {
	case paneImages:
		switch m.pane2 {
		case tabVolumes:
			return secVolumes
		case tabNetworks:
			return secNetworks
		}
		return secImages
	case paneInfo:
		return secDetails
	}
	return secContainers
}

// menuItem is one line of the menu list: a section header or a command.
type menuItem struct {
	header  bool
	label   string // header text
	cmd     command
	enabled bool   // the command can run now
	reason  string // why it cannot
}

// selectable rows are the ones the cursor can stop on: executable commands,
// enabled or not. Headers and informational rows are skipped.
func (it menuItem) selectable() bool { return !it.header && it.cmd.executable() }

// buildMenuItems lists the commands of the focused section and then Global,
// each under a header. A non-empty filter keeps the commands whose key,
// description or section contain it (case-insensitive); sections left empty
// disappear.
func buildMenuItems(m model, filter string) []menuItem {
	needle := strings.ToLower(filter)
	var items []menuItem
	for _, sec := range []string{m.menuSection(), secGlobal} {
		var rows []menuItem
		for _, c := range commands {
			if c.section != sec || (c.when != nil && !c.when(m)) {
				continue
			}
			if needle != "" && !strings.Contains(strings.ToLower(c.keys+" "+c.desc+" "+c.section), needle) {
				continue
			}
			enabled, reason := m.commandState(c)
			rows = append(rows, menuItem{cmd: c, enabled: enabled, reason: reason})
		}
		if len(rows) > 0 {
			items = append(items, menuItem{header: true, label: sec})
			items = append(items, rows...)
		}
	}
	return items
}

// menuMove returns the index of the selectable row reached by moving delta
// selectable rows from cur, clamped at both ends (no wrap). It returns -1 when
// nothing is selectable.
func menuMove(items []menuItem, cur, delta int) int {
	var sel []int
	pos := -1
	for i, it := range items {
		if it.selectable() {
			if i <= cur {
				pos = len(sel)
			}
			sel = append(sel, i)
		}
	}
	if len(sel) == 0 {
		return -1
	}
	pos = min(max(pos+delta, 0), len(sel)-1)
	return sel[pos]
}

// menuClamp makes cur a valid selectable index: itself, else the next
// selectable row, else the previous one, else -1.
func menuClamp(items []menuItem, cur int) int {
	if cur >= 0 && cur < len(items) && items[cur].selectable() {
		return cur
	}
	for i := max(cur, 0); i < len(items); i++ {
		if items[i].selectable() {
			return i
		}
	}
	return menuMove(items, len(items), 0)
}

// menuWindow returns the first visible row of a list of total rows shown h at
// a time, scrolling the least that keeps cursor visible.
func menuWindow(offset, cursor, total, h int) int {
	if h <= 0 {
		return max(offset, 0)
	}
	off := min(max(offset, 0), max(total-h, 0))
	if cursor >= 0 {
		if cursor < off {
			off = cursor
		} else if cursor >= off+h {
			off = cursor - h + 1
		}
	}
	return min(max(off, 0), max(total-h, 0))
}

// menuScroll is menuWindow plus: when the cursor is on the first command of a
// section and there is room, its header stays visible too.
func menuScroll(items []menuItem, offset, cursor, h int) int {
	off := menuWindow(offset, cursor, len(items), h)
	if h >= 2 && cursor > 0 && cursor-1 < len(items) && items[cursor-1].header && off > cursor-1 {
		off = cursor - 1
	}
	return off
}

// menuState is the open menu. It is replaced, never mutated in place, because
// model is copied by value.
type menuState struct {
	filter    string
	filtering bool   // the keys are being typed into the filter
	cursor    int    // index into the item list
	offset    int    // first visible item
	note      string // why the last executed command could not run
}

const (
	menuKeyW  = 11 // width of the key column
	menuWantW = 60 // content width on a wide terminal
)

// menuGeo is where the modal is drawn. The same numbers drive View and the
// mouse, so a click lands on the row that was drawn.
type menuGeo struct {
	x, y       int // top-left cell of the box
	boxW, boxH int
	cw         int // content width
	chrome     int // 4: title+blank above, note and footer below; 1: footer only; 0: none
	rows       int // list rows shown
	listY      int // screen line of the first list row
}

func menuLayout(w, h, n int) menuGeo {
	g := menuGeo{cw: min(menuWantW, max(w-8, 1))}
	avail := max(h-4, 1) // the box adds a border and a padding line on each side
	switch {
	case avail >= 6:
		g.chrome = 4
	case avail >= 2:
		g.chrome = 1
	}
	g.rows = min(max(avail-g.chrome, 1), max(n, 1))
	g.boxW, g.boxH = g.cw+8, g.chrome+g.rows+4
	g.x, g.y = max((w-g.boxW)/2, 0), max((h-g.boxH)/2, 0)
	g.listY = g.y + 2
	if g.chrome == 4 {
		g.listY += 2
	}
	return g
}

// menuView resolves everything the drawing and the mouse need from the state.
func (m model) menuView3() (items []menuItem, cur, off int, g menuGeo) {
	items = buildMenuItems(m, m.menu.filter)
	g = menuLayout(m.width, m.height, len(items))
	cur = menuClamp(items, m.menu.cursor)
	off = menuScroll(items, m.menu.offset, cur, g.rows)
	return
}

// menuSync recomputes the list and keeps cursor and scroll valid.
func (m *model) menuSync() {
	st := *m.menu
	items := buildMenuItems(*m, st.filter)
	g := menuLayout(m.width, m.height, len(items))
	st.cursor = menuClamp(items, st.cursor)
	st.offset = menuScroll(items, st.offset, st.cursor, g.rows)
	m.menu = &st
}

// menuSelected returns the row under the cursor.
func (m model) menuSelected() (menuItem, bool) {
	if m.menu == nil {
		return menuItem{}, false
	}
	items, cur, _, _ := m.menuView3()
	if cur < 0 {
		return menuItem{}, false
	}
	return items[cur], true
}

// menuKey handles the keyboard while the menu is open.
func (m model) menuKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	if k == "ctrl+c" {
		m.stopLogs()
		return m, tea.Quit
	}
	st := *m.menu
	st.note = ""
	m.menu = &st
	items, cur, _, g := m.menuView3()
	page := max(g.rows-1, 1)
	first := func() { st.cursor, st.offset = -1, 0 } // after the list changed

	switch k {
	case "up":
		st.cursor = menuMove(items, cur, -1)
	case "down":
		st.cursor = menuMove(items, cur, 1)
	case "pgup":
		st.cursor = menuMove(items, cur, -page)
	case "pgdown":
		st.cursor = menuMove(items, cur, page)
	case "home":
		st.cursor = menuMove(items, cur, -len(items)-1)
	case "end":
		st.cursor = menuMove(items, cur, len(items)+1)
	case "enter":
		if st.filtering {
			st.filtering = false
			break
		}
		return m.menuActivate(items, cur)
	case "esc":
		switch {
		case st.filtering || st.filter != "":
			st.filter, st.filtering = "", false
			first()
		default:
			m.menu = nil
			return m, nil
		}
	default:
		if st.filtering {
			switch {
			case k == "backspace":
				if r := []rune(st.filter); len(r) > 0 {
					st.filter = string(r[:len(r)-1])
					first()
				}
			case (msg.Type == tea.KeyRunes && !msg.Alt) || msg.Type == tea.KeySpace:
				st.filter += string(msg.Runes)
				first()
			}
			break
		}
		switch k {
		case "q", keyHelp:
			m.menu = nil
			return m, nil
		case "k":
			st.cursor = menuMove(items, cur, -1)
		case "j":
			st.cursor = menuMove(items, cur, 1)
		case "g":
			st.cursor = menuMove(items, cur, -len(items)-1)
		case "G":
			st.cursor = menuMove(items, cur, len(items)+1)
		case "/":
			st.filtering = true
		}
	}
	m.menu = &st
	m.menuSync()
	return m, nil
}

// menuActivate runs the command at items[idx]: it closes the menu and injects
// the command's key through Update, exactly as if the user had pressed it. A
// disabled command keeps the menu open and shows why.
func (m model) menuActivate(items []menuItem, idx int) (tea.Model, tea.Cmd) {
	if idx < 0 || idx >= len(items) || !items[idx].selectable() {
		return m, nil
	}
	it := items[idx]
	if !it.enabled {
		st := *m.menu
		st.cursor, st.note = idx, it.reason
		if st.note == "" {
			st.note = "Not available now"
		}
		m.menu = &st
		m.menuSync()
		return m, nil
	}
	m.menu = nil
	return m.Update(it.cmd.msg)
}

// menuMouse handles the mouse while the menu is open: nothing reaches the
// panels underneath.
func (m model) menuMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if msg.Action != tea.MouseActionPress {
		return m, nil
	}
	items, cur, off, g := m.menuView3()
	step := 0
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		step = -1
	case tea.MouseButtonWheelDown:
		step = 1
	case tea.MouseButtonLeft:
		inside := msg.X >= g.x && msg.X < g.x+g.boxW && msg.Y >= g.y && msg.Y < g.y+g.boxH
		if !inside {
			m.menu = nil
			return m, nil
		}
		row := msg.Y - g.listY
		if row < 0 || row >= g.rows || off+row >= len(items) {
			return m, nil
		}
		st := *m.menu
		st.note = ""
		m.menu = &st
		return m.menuActivate(items, off+row)
	default:
		return m, nil
	}
	st := *m.menu
	st.note, st.cursor = "", menuMove(items, cur, step)
	m.menu = &st
	m.menuSync()
	return m, nil
}

// menuRow renders one list row padded to width cw.
func menuRow(it menuItem, selected bool, cw int) string {
	if it.header {
		return lipgloss.NewStyle().Foreground(lipgloss.Color("39")).Bold(true).Render(menuPad(it.label, cw))
	}
	key := menuPad(it.cmd.keys, menuKeyW)
	desc := it.cmd.desc
	if !it.cmd.executable() {
		desc = "· " + desc // informational: listed, never run
	}
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	switch {
	case selected && it.enabled:
		return lipgloss.NewStyle().Foreground(lipgloss.Color("229")).Background(lipgloss.Color("57")).Bold(true).Render(menuPad(key+" "+desc, cw))
	case selected:
		return lipgloss.NewStyle().Foreground(lipgloss.Color("245")).Background(lipgloss.Color("57")).Render(menuPad(key+" "+desc, cw))
	case !it.enabled:
		return dim.Render(menuPad(key+" "+desc, cw))
	}
	keyStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("114")).Bold(true)
	rest := menuPad(" "+desc, cw-menuKeyW)
	return keyStyle.Render(key) + rest
}

// menuPad truncates s to width and pads it with spaces up to it.
func menuPad(s string, width int) string {
	if width <= 0 {
		return ""
	}
	s = ansi.Truncate(s, width, "…")
	return s + strings.Repeat(" ", max(width-ansi.StringWidth(s), 0))
}

// menuView draws the keybindings modal.
func (m model) menuView() string {
	st := m.menu
	items, cur, off, g := m.menuView3()
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("240"))

	total, pos := 0, 0
	for i, it := range items {
		if it.selectable() {
			total++
			if i <= cur {
				pos = total
			}
		}
	}
	count := fmt.Sprintf("%d of %d", pos, total)
	hints := "enter: execute  /: filter  esc: close"
	if st.filtering {
		hints = "enter: apply  esc: clear"
	}
	left := g.cw - ansi.StringWidth(count) - 1
	footer := menuPad(count, g.cw)
	if left > 0 {
		footer = menuPad(hints, left) + " " + count
	}
	footer = dim.Render(footer)

	// the line above the footer: why a command did not run, or the filter
	status := ""
	switch {
	case st.note != "":
		status = lipgloss.NewStyle().Foreground(lipgloss.Color("214")).Render(menuPad(st.note, g.cw))
	case st.filtering:
		status = lipgloss.NewStyle().Foreground(lipgloss.Color("229")).Render(menuPad("Filter: "+st.filter+"█", g.cw))
	case st.filter != "":
		status = dim.Render(menuPad("Filter: "+st.filter+" (esc to clear)", g.cw))
	}

	var lines []string
	if g.chrome == 4 {
		title := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("229")).Render(menuPad("Keybindings: "+m.menuSection(), g.cw))
		lines = append(lines, title, menuPad("", g.cw))
	}
	if len(items) == 0 {
		lines = append(lines, dim.Render(menuPad("No matching commands", g.cw)))
	}
	for i := off; i < len(items) && i < off+g.rows; i++ {
		lines = append(lines, menuRow(items[i], i == cur, g.cw))
	}
	switch g.chrome {
	case 4:
		if status == "" {
			status = menuPad("", g.cw)
		}
		lines = append(lines, status, footer)
	case 1:
		if status != "" {
			footer = status
		}
		lines = append(lines, footer)
	}
	return placeModal(m.width, m.height, strings.Join(lines, "\n"))
}

// --- live container details (Info and Config tabs) ---

// detailsKey identifies what the details panel must show: the selected
// container, its run (StartedAt) and state as the list polling reports them,
// and the tab. When the key changes the content is stale.
type detailsKey struct{ id, startedAt, state, tab string }

// detailsMsg is the answer of detailsCmd: the formatted Info text or the Config
// JSON of the container named by key. gen and key let Update drop answers of
// requests that were replaced meanwhile.
type detailsMsg struct {
	gen  int
	key  detailsKey
	text string
	err  error
}

// detailsActive reports whether Info or Config of a container is visible.
func (m model) detailsActive() bool {
	return m.source == paneContainers && (m.containerTab == containerInfoTab || m.containerTab == containerConfigTab)
}

// syncDetails makes the details panel follow the selection: when the key of
// the selected container differs from the one last requested it starts ONE
// async load (never a CLI call here) and invalidates older ones. Moving the
// cursor, a restart seen by the list polling or a tab switch all end up here;
// an identical key starts nothing. Update calls it after every message.
func (m *model) syncDetails() tea.Cmd {
	if !m.detailsActive() {
		m.detailsKey = detailsKey{} // coming back reloads
		return nil
	}
	c, ok := m.selectedContainer()
	if !ok {
		if m.detailsKey != (detailsKey{}) {
			m.detailsKey = detailsKey{}
			m.detailsGen++ // an answer in flight is for a container no longer selected
		}
		m.infoBox = "No container selected"
		return nil
	}
	want := detailsKey{id: c.ID, startedAt: c.StartedAt, state: c.State, tab: m.containerTab}
	if want == m.detailsKey {
		return nil
	}
	fetch := m.fetchDetails(want)
	if fetch == nil {
		return nil // no CLI injected (tests): nothing to load
	}
	m.detailsKey = want
	m.detailsGen++
	return fetch
}

// fetchDetails builds the command that reads the details for key off the UI
// goroutine. It returns nil when the needed function is not injected.
func (m model) fetchDetails(key detailsKey) tea.Cmd {
	gen := m.detailsGen + 1
	if key.tab == containerConfigTab {
		get := m.getConfig
		if get == nil {
			return nil
		}
		return func() tea.Msg {
			text, err := get(key.id)
			return detailsMsg{gen: gen, key: key, text: text, err: err}
		}
	}
	get := m.getContainer
	if get == nil {
		return nil
	}
	return func() tea.Msg {
		d, err := get(key.id)
		if err != nil {
			return detailsMsg{gen: gen, key: key, err: err}
		}
		return detailsMsg{gen: gen, key: key, text: formatInfo(d)}
	}
}

// applyDetails shows a fresh answer. The previous content stays on screen
// until now, so a quick answer never flashes an empty panel.
func (m *model) applyDetails(msg detailsMsg) {
	if msg.key.tab == containerConfigTab {
		m.applyConfig(msg.key.id, msg.text, msg.err)
		return
	}
	if msg.err != nil {
		m.infoBox = fmt.Sprintf("Error inspecting container %s: %v", msg.key.id, msg.err)
		return
	}
	m.infoBox = msg.text
}

// formatInfo is the text of the Info tab.
func formatInfo(d container.ContainerDetails) string {
	header := ""
	if d.Project != "" {
		header = fmt.Sprintf("Project: %s \nService: %s \n", d.Project, d.Service)
	}
	return header + fmt.Sprintf("ID: %s \nImage: %s \nCPU: %d \nMemory: %d \nNetworks: %s \nEnvironment: %s", d.ID, d.Image, d.CPU, d.Memory,
		lipgloss.JoinVertical(lipgloss.Left, d.Networks...),
		lipgloss.JoinVertical(lipgloss.Left, d.Environment...),
	)
}

// applyConfig stores the config of container id (or the error). The scroll
// offset is kept when it is the same container, and goes to the top otherwise.
func (m *model) applyConfig(id, text string, err error) {
	same := m.cfgID == id
	m.cfgID = id
	old := m.cfgLines
	if err != nil {
		m.cfgErr = fmt.Sprintf("Error inspecting container %s: %v", id, err)
		m.cfgLines = nil
	} else {
		m.cfgErr = ""
		m.cfgLines = strings.Split(text, "\n")
	}
	if !same || !slices.Equal(old, m.cfgLines) {
		m.clearSelection() // positions refer to the old text
	}
	m.cfgRows, m.cfgText, m.cfgStarts = nil, nil, nil
	m.renderConfig()
	if !same {
		m.cfgViewport.GotoTop()
	}
}

// renderConfig wraps and colors the config lines for the viewport width and
// feeds the viewport. The same text stays on top when only the width changed.
func (m *model) renderConfig() {
	w := max(1, m.cfgViewport.Width)
	topLine, topSub, hasTop := 0, 0, false
	if y := m.cfgViewport.YOffset; m.cfgWrapW != w && y >= 0 && y < len(m.cfgRows) {
		for i := 0; i+1 < len(m.cfgStarts); i++ {
			if y < m.cfgStarts[i+1] {
				topLine, topSub, hasTop = i, y-m.cfgStarts[i], true
				break
			}
		}
	}
	rows := make([]string, 0, len(m.cfgLines))
	text := make([]logRow, 0, len(m.cfgLines))
	starts := make([]int, 0, len(m.cfgLines)+1)
	for i, l := range m.cfgLines {
		starts = append(starts, len(rows))
		for _, r := range wrapJSONLine(l, w) {
			r.line = i
			rows = append(rows, r.text)
			text = append(text, r)
		}
	}
	starts = append(starts, len(rows))
	m.cfgRows, m.cfgText, m.cfgStarts, m.cfgWrapW = rows, text, starts, w
	m.cfgViewport.SetContent(strings.Join(rows, "\n"))
	if hasTop && topLine+1 < len(starts) {
		n := starts[topLine+1] - starts[topLine]
		m.cfgViewport.SetYOffset(starts[topLine] + min(topSub, max(0, n-1)))
	}
}

// configView renders the Config tab: the scrolling JSON with its scrollbar, or
// a plain message (no container, loading, error).
func (m model) configView(width int) string {
	h := max(1, m.cfgViewport.Height)
	msg := func(s string) string {
		return lipgloss.NewStyle().Width(width).MaxWidth(width).MaxHeight(h).Render(s)
	}
	if _, ok := m.selectedContainer(); !ok {
		return msg("No container selected")
	}
	if m.cfgErr != "" {
		return msg(m.cfgErr)
	}
	if len(m.cfgRows) == 0 {
		return msg(lipgloss.NewStyle().Foreground(lipgloss.Color("240")).Render("Loading config..."))
	}
	top := min(max(m.cfgViewport.YOffset, 0), len(m.cfgRows))
	end := min(top+h, len(m.cfgRows))
	w := m.cfgViewport.Width
	text := lipgloss.NewStyle().Width(w).Height(h).MaxWidth(w).MaxHeight(h).Render(strings.Join(m.highlightedRows(m.cfgText, top, end), "\n"))
	bar := termui.Scrollbar(h, len(m.cfgRows), m.cfgViewport.YOffset)
	return lipgloss.JoinHorizontal(lipgloss.Top, text, bar)
}

// wrapJSONLine hard-wraps a JSON line to width cells and colors every row (the
// text of each returned row; plain and width describe the visible text). The
// line is colored first and cut afterwards, so a wrapped string keeps its color
// on every row. If wrapping ever changed the text, rows are colored alone.
func wrapJSONLine(line string, width int) []logRow {
	rows := wrapRows(line, width)
	spans := termui.JSONSpans(line)
	pos := 0
	for i, p := range rows {
		if !strings.HasPrefix(line[pos:], p.plain) {
			for j := range rows { // not a plain cut: color each row on its own
				rows[j].text = termui.ColorizeJSONLine(rows[j].plain)
			}
			return rows
		}
		rows[i].text = termui.RenderSpans(spans, pos, pos+len(p.plain))
		pos += len(p.plain)
	}
	return rows
}

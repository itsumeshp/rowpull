//go:build linux

package integration

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/itsumeshp/rowpull/fixture"
	"github.com/itsumeshp/rowpull/internal/config"
	"github.com/itsumeshp/rowpull/internal/mask"
)

var update = flag.Bool("update", false, "write the expected screens again")

// display understands the few sequences that rowpull uses, like a real terminal.
// Anything else is an error, so a hostile name cannot hide in it.
type display struct {
	mu            sync.Mutex
	columns, rows int
	cells         [][]rune
	saved         [][]rune // The first screen, while the second one is shown.
	x, y          int
	savedX        int
	savedY        int
	hidden        bool // The cursor.
	pending       []byte
	raw           []byte
	unknown       []string
}

func blank(columns, rows int) [][]rune {
	out := make([][]rune, rows)
	for i := range out {
		out[i] = []rune(strings.Repeat(" ", columns))
	}
	return out
}

func (d *display) resize(columns, rows int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	fit := func(old [][]rune) [][]rune {
		if old == nil {
			return nil
		}
		out := blank(columns, rows)
		for y := range min(rows, len(old)) {
			copy(out[y], old[y])
		}
		return out
	}
	d.cells, d.saved = fit(d.cells), fit(d.saved)
	d.columns, d.rows, d.x, d.y = columns, rows, min(d.x, columns-1), min(d.y, rows-1)
}

var sequence = regexp.MustCompile(`^\x1b\[(\??)([0-9;]*)([A-Za-z])`)

func (d *display) Write(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.raw = append(d.raw, p...)
	d.pending = append(d.pending, p...)
	for len(d.pending) > 0 {
		b := d.pending
		switch {
		case b[0] == 0x1b:
			m := sequence.FindSubmatch(b)
			if m == nil {
				if len(b) < 12 {
					return len(p), nil // The rest may still come.
				}
				d.unknown = append(d.unknown, fmt.Sprintf("%q", b[:12]))
				d.pending = b[1:]
				continue
			}
			d.apply(string(m[1])+string(m[3]), string(m[2]))
			d.pending = b[len(m[0]):]
		case b[0] == '\r':
			d.x, d.pending = 0, b[1:]
		case b[0] == '\n':
			d.feed()
			d.pending = b[1:]
		case b[0] < 0x20 || b[0] == 0x7f:
			d.unknown = append(d.unknown, fmt.Sprintf("%q", b[:1]))
			d.pending = b[1:]
		default:
			if !utf8.FullRune(b) {
				return len(p), nil
			}
			r, n := utf8.DecodeRune(b)
			d.pending = b[n:]
			if d.x == d.columns {
				d.x = 0
				d.feed()
			}
			d.cells[d.y][d.x] = r
			d.x++
		}
	}
	return len(p), nil
}

func (d *display) feed() {
	if d.y++; d.y == d.rows {
		d.y--
		d.cells = append(d.cells[1:], blank(d.columns, 1)...)
	}
}

func (d *display) apply(name, args string) {
	n, _ := strconv.Atoi(args)
	clear := func(row []rune) {
		for i := range row {
			row[i] = ' '
		}
	}
	switch {
	case name == "m":
	case name == "A":
		d.y = max(0, d.y-max(1, n))
	case name == "H" && args == "":
		d.x, d.y = 0, 0
	case name == "K" && args == "":
		clear(d.cells[d.y][min(d.x, d.columns):])
	case name == "J" && args == "":
		clear(d.cells[d.y][min(d.x, d.columns):])
		for _, row := range d.cells[d.y+1:] {
			clear(row)
		}
	case name == "J" && args == "2":
		d.cells = blank(d.columns, d.rows)
	case name == "?l" && args == "25":
		d.hidden = true
	case name == "?h" && args == "25":
		d.hidden = false
	case name == "?h" && args == "1049":
		d.saved, d.savedX, d.savedY = d.cells, d.x, d.y
		d.cells = blank(d.columns, d.rows)
	case name == "?l" && args == "1049":
		d.cells, d.saved = d.saved, nil
		d.x, d.y = min(d.savedX, d.columns-1), min(d.savedY, d.rows-1)
	default:
		d.unknown = append(d.unknown, name+args)
	}
}

func (d *display) text() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	lines := make([]string, len(d.cells))
	for i, row := range d.cells {
		lines[i] = strings.TrimRight(string(row), " ")
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n") + "\n"
}

var (
	buildOnce sync.Once
	binary    string
	buildErr  error
)

// output returns all that was written so far. The reader of the terminal can still
// be adding to it.
func (d *display) output() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return string(d.raw)
}

// terminal runs the real binary in a pseudo terminal.
type terminal struct {
	*display
	t      *testing.T
	master *os.File
	slave  *os.File
	before unix.Termios
	cmd    *exec.Cmd
	done   chan struct{}
}

func (p *project) terminal(columns, rows int, args ...string) *terminal {
	t := p.t
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "rowpull-test-")
		if err != nil {
			buildErr = err
			return
		}
		binaryDir = dir
		binary = filepath.Join(dir, "rowpull")
		if out, err := exec.Command("go", "build", "-o", binary, "../../cmd/rowpull").CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("%w: %s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo terminal: %v", err)
	}
	number, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err := errors.Join(err, unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0)); err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile("/dev/pts/"+strconv.Itoa(number), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	term := &terminal{display: &display{columns: columns, rows: rows, cells: blank(columns, rows)}, t: t, master: master, slave: slave, done: make(chan struct{})}
	term.setSize(columns, rows)
	term.before = term.modes()
	term.cmd = exec.Command(binary, args...)
	term.cmd.Dir = p.dir
	env := map[string]string{"PATH": os.Getenv("PATH"), "HOME": p.dir, "TERM": "xterm-256color", "LANG": "C.UTF-8",
		"ROWPULL_DSN": readerDSN(p.database), mask.KeyVariable: strings.Repeat("k", 32)}
	for name, value := range p.env {
		env[name] = value
	}
	for name, value := range env {
		term.cmd.Env = append(term.cmd.Env, name+"="+value)
	}
	term.cmd.Stdin, term.cmd.Stdout, term.cmd.Stderr = slave, slave, slave
	term.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := term.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := master.Read(buf)
			_, _ = term.Write(buf[:n])
			if err != nil {
				return
			}
		}
	}()
	go func() {
		_ = term.cmd.Wait() // The state has the exit code.
		close(term.done)
	}()
	t.Cleanup(func() {
		_ = term.cmd.Process.Kill()
		<-term.done
		_ = slave.Close()
		_ = master.Close()
	})
	if p.asksDatabase(args) && env["ROWPULL_DSN"] != "" {
		term.waitFor(useDatabase)
		time.Sleep(50 * time.Millisecond)
		term.press(map[bool]string{true: "\n", false: enter}[env["TERM"] == "dumb"])
	}
	return term
}

func (r *terminal) modes() unix.Termios {
	r.t.Helper()
	m, err := unix.IoctlGetTermios(int(r.slave.Fd()), unix.TCGETS)
	if err != nil {
		r.t.Fatal(err)
	}
	return *m
}

func (r *terminal) setSize(columns, rows int) {
	r.t.Helper()
	if err := unix.IoctlSetWinsize(int(r.master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(rows), Col: uint16(columns)}); err != nil {
		r.t.Fatal(err)
	}
}

// waitFor returns the screen once it shows the text and has settled.
func (r *terminal) waitFor(text string) string {
	r.t.Helper()
	last := ""
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		now := r.text()
		if strings.Contains(now, text) && now == last {
			return now
		}
		last = now
	}
	r.t.Fatalf("no %q on the screen:\n%s", text, r.text())
	return ""
}

func (r *terminal) press(keys string) {
	r.t.Helper()
	if _, err := r.master.WriteString(keys); err != nil {
		r.t.Fatal(err)
	}
}

// end waits for the exit and checks that the terminal is as it was before.
func (r *terminal) end(code int, texts ...string) string {
	r.t.Helper()
	select {
	case <-r.done:
	case <-time.After(20 * time.Second):
		r.t.Fatalf("still running:\n%s", r.text())
	}
	for _, text := range texts {
		r.waitFor(text)
	}
	time.Sleep(30 * time.Millisecond) // The last output may still be on its way.
	screen := r.text()
	if got := r.cmd.ProcessState.ExitCode(); got != code {
		r.t.Fatalf("exit code %d, want %d:\n%s", got, code, screen)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hidden || r.saved != nil || r.modes() != r.before {
		r.t.Errorf("the terminal is not restored: cursor hidden %t, second screen %t, same modes %t", r.hidden, r.saved != nil, r.modes() == r.before)
	}
	if len(r.unknown) > 0 {
		r.t.Errorf("unexpected control sequences: %v", r.unknown)
	}
	for _, problem := range badStyles(string(r.raw)) {
		r.t.Error(problem)
	}
	for _, secret := range []string{"throwaway", "asha@example.test", "Asha Example", "+1 555 0100 501"} {
		if strings.Contains(string(r.raw), secret) {
			r.t.Errorf("the screen shows %q", secret)
		}
	}
	return screen
}

// snapshot compares a screen with testdata/screens. Names that differ between
// runs are replaced.
func (p *project) snapshot(name, screen string) {
	p.t.Helper()
	screen = regexp.MustCompile(`rowpull_test_\d+_\w+`).ReplaceAllString(screen, "shop")
	screen = regexp.MustCompile(`(calls itself  ).*`).ReplaceAllString(screen, "${1}SERVER")
	screen = strings.ReplaceAll(screen, p.dir, "/home/me/shop")
	path := filepath.Join("testdata", "screens", name+".txt")
	if *update {
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(screen), 0o644)); err != nil {
			p.t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		p.t.Fatal(err)
	}
	if string(want) != screen {
		p.t.Errorf("%s differs. If that is wanted, run the test with -update. Got:\n%s\nWant:\n%s", path, screen, want)
	}
}

func TestTerminalScreens(t *testing.T) {
	for _, size := range []struct{ columns, rows int }{{80, 24}, {120, 40}} {
		t.Run(fmt.Sprintf("%dx%d", size.columns, size.rows), func(t *testing.T) {
			p := newProjectDir(t, source)
			shot := func(name, screen string) { p.snapshot(fmt.Sprintf("%s-%dx%d", name, size.columns, size.rows), screen) }

			r := p.terminal(size.columns, size.rows, "orders:48213")
			shot("first-run", r.waitFor("Esc cancel"))
			r.press("d")
			shot("details", r.waitFor("Esc back"))
			r.press(esc)
			r.waitFor(question)
			r.press(down + down + down + enter)
			shot("choose-columns", r.waitFor("Tick what may"))
			r.press("\x1b[F") // End.
			shot("choose-links", r.waitFor("Without the link"))
			r.press("last_ip" + space)
			shot("confirm", r.waitFor("Press y"))
			r.press("y")
			r.waitFor("[x] last_ip")
			r.press(enter)
			shot("check", r.waitFor(isRight))
			r.press(esc)
			r.waitFor("Tick what may")
			r.press("last_ip")
			r.waitFor("[x] last_ip") // Going back keeps the ticks.
			r.press(esc + esc)
			r.waitFor(question)
			r.press("\x1b[H" + enter) // Home.
			shot("done", r.end(0, "--load"))
			if open := undecided(p.file()); len(open) > 0 {
				t.Errorf("undecided or kept: %v", open)
			}
			shot("second-run", p.terminal(size.columns, size.rows, "orders:48213").end(0, "--load"))

			name, _ := newDatabase(t, fixture.Schema)
			p.env["ROWPULL_LOCAL_DSN"] = dsn("root", "rowpull_throwaway", name)
			r = p.terminal(size.columns, size.rows, "orders:48213", "--load", sameServer)
			r.waitFor("Esc cancel")
			shot("load", r.text())
			r.press(enter) // Alone it must not load.
			r.end(1, "Nothing was loaded.")
			p.env["ROWPULL_DSN"] = ""
			shot("no-source", p.terminal(size.columns, size.rows, "orders:48213").end(1+1, "Next:"))
		})
	}
}

// Links without a table, and dates of birth and personal columns from older versions.
func TestTerminalBilling(t *testing.T) {
	for _, size := range []struct{ columns, rows int }{{80, 24}, {120, 40}} {
		t.Run(fmt.Sprintf("%dx%d", size.columns, size.rows), func(t *testing.T) {
			shot := func(p *project, name, screen string) {
				t.Helper()
				p.snapshot(fmt.Sprintf("%s-%dx%d", name, size.columns, size.rows), screen)
			}
			p := newBilling(t)
			r := p.terminal(size.columns, size.rows, "invoices:1")
			shot(p, "missed-links", r.waitFor("Esc cancel"))
			r.press(enter)
			shot(p, "missed-links-done", r.end(0, "--load"))

			p = movedBirths(t)
			r = p.terminal(size.columns, size.rows, "init", "invoices:1")
			shot(p, "birth-dates", r.waitFor("Esc cancel"))
			r.press(enter)
			r.waitFor("Your decisions so far")
			r.press(enter)
			shot(p, "birth-dates-saved", r.end(0, "Next:"))

			p, db := newShop(t)
			mustExec(t, db, additions[0].ddl)
			shot(p, "added-column", p.terminal(size.columns, size.rows, "orders:48213").end(0, "Change what is hidden"))

			p = oldNames(t)
			r = p.terminal(size.columns, size.rows, "init", "orders:48213")
			shot(p, "shown-personal", r.waitFor("Esc cancel"))
			r.press("d")
			for _, column := range []string{"orders.mobileno", "profiles.accountnumber", "subscribers.email_id"} {
				if screen := r.waitFor("Esc back"); !strings.Contains(screen, column) {
					t.Errorf("no %s in the details:\n%s", column, screen)
				}
			}
			r.press(esc)
			r.waitFor("Hide them?")
			r.press(down)
			shot(p, "shown-personal-no", r.waitFor("nobody asks again"))
			r.press("\x1b[H" + enter) // Home.
			r.waitFor("Your decisions so far")
			r.press(enter)
			shot(p, "shown-personal-saved", r.end(0, "Next:"))
		})
	}
}

func TestTerminalDatabase(t *testing.T) {
	for _, size := range []struct{ columns, rows int }{{80, 24}, {120, 40}} {
		t.Run(fmt.Sprintf("%dx%d", size.columns, size.rows), func(t *testing.T) {
			shot := func(p *project, name, screen string) {
				t.Helper()
				p.snapshot(fmt.Sprintf("%s-%dx%d", name, size.columns, size.rows), screen)
			}
			p, other := twoProjects(t)
			p.put(strings.Replace(p.text(), p.file().Databases[0], "club", 1)) // So that the screens name two.
			r := p.terminal(size.columns, size.rows, membersSeed)
			shot(p, "other-database", r.waitFor("Esc cancel"))
			r.press(enter)
			shot(p, "other-database-cancel", r.end(1, "Cancelled."))
			r = p.terminal(size.columns, size.rows, membersSeed)
			r.waitFor("Esc cancel")
			r.press(down + down + enter)
			shot(p, "other-database-always", r.end(0, "rowpull init"))
			p.wantDatabases("club", other)

			p = newProjectDir(t, other)
			p.asks = true
			r = p.terminal(size.columns, size.rows, membersSeed)
			shot(p, "new-file", r.waitFor("Esc cancel"))
			r.press(down + enter)
			shot(p, "new-file-cancel", r.end(1, "Cancelled."))
			p.put(oldFile)
			shot(p, "old-file", p.terminal(size.columns, size.rows, membersSeed).end(0, "rowpull init "+membersSeed))
		})
	}
	p, _ := twoProjects(t)
	r := p.terminal(80, 24, membersSeed)
	r.waitFor("Esc cancel")
	r.resize(44, 20)
	r.setSize(44, 20)
	time.Sleep(400 * time.Millisecond)
	if screen := r.waitFor("❯ Cancel"); strings.Count(screen, whatToDo) != 1 || !strings.Contains(screen, "Always allow it") {
		t.Errorf("not all answers are visible:\n%s", screen)
	}
	r.press(esc)
	r.end(1, "Cancelled.")
}

func TestTerminalLeftover(t *testing.T) {
	database, db := newDatabase(t, `CREATE TABLE members (id INT PRIMARY KEY, email VARCHAR(100) NOT NULL, memo VARCHAR(200) NOT NULL)`)
	mustExec(t, db, "INSERT INTO members VALUES (1, 'asha@example.test', 'wrote from asha@example.test')")
	p := newProjectDir(t, database)
	if err := os.WriteFile(filepath.Join(p.dir, config.Name), []byte(`{"version": 1, "tables": {"members": {"id": "keep", "email": "email", "memo": "keep"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r := p.terminal(80, 24, "members:1")
	p.snapshot("leftover-80x24", r.waitFor("Esc cancel"))
	r.press(enter)
	r.end(0, "DONE")
	if data, err := os.ReadFile(filepath.Join(p.dir, "members-1.sql")); err != nil || strings.Contains(string(data), "asha") {
		t.Errorf("the original is still in the file, or there is none: %v", err)
	}
}

// Every way out leaves the terminal as it was, and no file.
func TestTerminalCancel(t *testing.T) {
	list := func(r *terminal) {
		r.press(down + down + down + enter)
		r.waitFor("Tick what may")
	}
	for name, leave := range map[string]func(r *terminal){
		"Ctrl+C":              func(r *terminal) { r.press("\x03") },
		"Esc":                 func(r *terminal) { r.press(esc) },
		"SIGINT":              func(r *terminal) { _ = r.cmd.Process.Signal(syscall.SIGINT) },
		"SIGTERM":             func(r *terminal) { _ = r.cmd.Process.Signal(syscall.SIGTERM) },
		"SIGINT in the list":  func(r *terminal) { list(r); _ = r.cmd.Process.Signal(syscall.SIGINT) },
		"Ctrl+C in the list":  func(r *terminal) { list(r); r.press("\x03") },
		"SIGINT with details": func(r *terminal) { r.press("d"); r.waitFor("Esc back"); _ = r.cmd.Process.Signal(syscall.SIGINT) },
	} {
		t.Run(name, func(t *testing.T) {
			p := newProjectDir(t, source)
			r := p.terminal(80, 24, "orders:48213")
			r.waitFor(question)
			leave(r)
			r.end(1, "Cancelled. No data was exported.")
			if p.has(config.Name) || p.has("orders-48213.sql") {
				t.Error("a file was written")
			}
		})
	}
}

func TestTerminalResize(t *testing.T) {
	p := newProjectDir(t, source)
	r := p.terminal(80, 24, "orders:48213")
	r.waitFor(question)
	change := func(columns, rows int, text string) string {
		t.Helper()
		r.resize(columns, rows)
		r.setSize(columns, rows)
		time.Sleep(400 * time.Millisecond)
		return r.waitFor(text)
	}
	for _, size := range [][2]int{{44, 14}, {120, 40}, {80, 24}} {
		screen := change(size[0], size[1], question)
		if n := strings.Count(screen, question); n != 1 {
			t.Errorf("%v: the question is there %d times:\n%s", size, n, screen)
		}
	}
	r.press(down + down + down + enter)
	r.waitFor("Tick what may")
	if screen := change(40, 12, "Esc back"); !strings.Contains(screen, "❯") {
		t.Errorf("the selected line is gone:\n%s", screen)
	}
	change(100, 30, "App data")
	r.press("\t" + space)
	r.waitFor("[x] Check these")
	r.press(enter)
	r.waitFor(isRight)
	for _, size := range [][2]int{{44, 14}, {80, 24}} {
		if screen := change(size[0], size[1], isRight); strings.Count(screen, isRight) != 1 || !strings.Contains(screen, "more (d lists them)") && size[1] == 14 {
			t.Errorf("%v:\n%s", size, screen)
		}
	}
	r.press(enter)
	r.end(0, "DONE")
}

func TestTerminalNarrow(t *testing.T) {
	p := newProjectDir(t, source)
	r := p.terminal(40, 15, "orders:48213")
	if screen := r.waitFor("❯ Hide everything unclear"); !strings.Contains(screen, "Cancel") {
		t.Errorf("not all answers are visible:\n%s", screen)
	}
	r.press(enter)
	r.end(0, "--load") // DONE is above the edge.
}

func TestTerminalStyles(t *testing.T) {
	colour := regexp.MustCompile(`\x1b\[[0-9;]*[1-9][0-9;]*m`)
	run := func(env map[string]string, keys string) (string, string) {
		p := newProjectDir(t, source)
		p.env = env
		r := p.terminal(80, 24, "orders:48213")
		r.waitFor("Cancel")
		time.Sleep(50 * time.Millisecond)
		r.press(keys)
		screen := r.end(0, "DONE")
		if open := undecided(p.file()); len(open) > 0 {
			t.Errorf("%v: undecided or kept: %v", env, open)
		}
		return r.output(), screen
	}
	if raw, _ := run(map[string]string{}, enter); !colour.MatchString(raw) {
		t.Error("no colour on a normal terminal, so this test proves nothing")
	}
	if raw, _ := run(map[string]string{"NO_COLOR": "1"}, enter); colour.MatchString(raw) {
		t.Error("colour in spite of NO_COLOR")
	}
	if raw, _ := run(map[string]string{"TERM": "dumb"}, "\n"); strings.Contains(raw, "\x1b") {
		t.Errorf("a dumb terminal got a control sequence: %q", raw)
	}
	raw, screen := run(map[string]string{"LANG": "C"}, enter)
	if strings.ContainsFunc(raw, func(r rune) bool { return r > 0x7e }) || !strings.Contains(screen, "* DONE") {
		t.Errorf("not plain ASCII:\n%s", screen)
	}
}

// Names and values from the database must not reach the terminal as commands.
func TestTerminalHostileNames(t *testing.T) {
	const evil = "x\x1b]0;owned\x07\x1b[2J\u009b31m"
	database, db := newDatabase(t, "CREATE TABLE parents (id INT PRIMARY KEY, name VARCHAR(100), `"+evil+"` VARCHAR(100), email VARCHAR(100)); "+
		"CREATE TABLE `t"+evil+"` (id INT PRIMARY KEY, parent_id INT, `c"+evil+"` DATETIME, CONSTRAINT f FOREIGN KEY (parent_id) REFERENCES parents (id)); "+
		"CREATE TABLE things (id INT PRIMARY KEY, linkable_id INT, linkable_type VARCHAR(100))")
	mustExec(t, db, "INSERT INTO parents VALUES (1, '"+evil+"', '"+evil+"', '"+evil+"@example.test'); INSERT INTO `t"+evil+"` VALUES (1, 1, NOW()); "+
		"INSERT INTO things VALUES (1, 1, 'App\\\\Models\\\\Parent"+evil+"')")
	check := func(r *terminal, code int, texts ...string) {
		t.Helper()
		r.end(code, texts...) // It reports every sequence that rowpull itself does not use.
		if strings.Contains(r.output(), "\x1b]") || strings.Contains(r.output(), "\u009b") || strings.Contains(r.output(), "\x07") {
			t.Errorf("a control sequence got through: %q", r.output())
		}
	}
	p := newProjectDir(t, database)
	r := p.terminal(80, 24, "parents:1")
	r.waitFor("tx?]0;owned??[2J?31m 1")
	r.press("d")
	r.waitFor("Esc back")
	r.press(esc)
	r.waitFor(question)
	r.press(down + down + enter)
	r.waitFor("Tick what may")
	r.press(space)
	r.waitFor("[x] Check these")
	r.press(enter)
	r.waitFor(isRight)
	r.press("d")
	r.waitFor("All columns")
	r.press(esc)
	r.waitFor(isRight)
	r.press(enter)
	r.waitFor("CHECK THIS") // The strange column holds the hidden name.
	r.press(enter)
	check(r, 0, "DONE")
	check(p.terminal(80, 24, "parents:1", "--dry-run", "--verbose"), 0, "TOTAL")
	check(p.terminal(80, 24, evil+":1"), 1, "There is no table")
	check(p.terminal(80, 24, "policy", "check"), 1)
	check(p.terminal(80, 24, "relations", "suggest"), 0)
	out := p.run(nil, "init", "parents:1")
	if text := out.stdout + out.stderr; strings.ContainsAny(text, "\x1b\x07\u009b") {
		t.Errorf("a control sequence without a terminal: %q", text)
	}
}

// With SQL in a pipe, the screen still belongs to the questions only.
func TestTerminalWithPipe(t *testing.T) {
	p := newProjectDir(t, source)
	p.piped = true
	out := p.run(answer(enter), "orders:48213")
	if out.code != 0 || !strings.HasPrefix(out.stdout, "-- ") || strings.Contains(out.stdout, "ROWPULL ") || p.has("orders-48213.sql") {
		t.Errorf("code %d, stdout starts with %q", out.code, out.stdout[:min(80, len(out.stdout))])
	}
	if !slices.Contains(strings.Split(out.stdout, "\n"), "COMMIT;") {
		t.Error("the SQL is not complete")
	}
}

// The screens of a first user who knows only the name of a table.
func TestTerminalFindAndReview(t *testing.T) {
	p := newFair(t)
	r := p.terminal(80, 24, "fairs")
	p.snapshot("choose-record-80x24", r.waitFor("Esc cancel"))
	r.press(enter)
	r.waitFor(question)
	r.press(down)
	p.snapshot("settings-80x24", r.waitFor("Also real:"))
	r.press(enter)
	p.snapshot("settings-done-80x24", r.end(0, "rowpull init"))
	p.snapshot("not-found-80x24", p.terminal(80, 24, "fairs:1").end(1, "Next:"))
	p.snapshot("shared-value-80x24", p.terminal(80, 24, "users:1").end(0, "rowpull init"))
	r = p.terminal(80, 24, "init", "fairs:24")
	p.snapshot("review-80x24", r.waitFor("Esc back"))
	r.press("title" + space)
	r.waitFor("[x] title")
	r.press(enter)
	p.snapshot("review-check-80x24", r.waitFor(isRight))
	r.press(enter)
	p.snapshot("reviewed-80x24", r.end(0, "1 decision changed"))
}

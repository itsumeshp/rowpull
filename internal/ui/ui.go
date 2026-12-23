package ui

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Ways to leave a question without an answer.
var (
	ErrCancelled   = errors.New("cancelled")
	ErrInterrupted = errors.New("interrupted")
)

// Config describes a terminal.
type Config struct {
	In  io.Reader
	Out io.Writer
	// Size returns the columns and rows. Nil means 80 by 24.
	Size func() (columns, rows int)
	// Raw makes keys arrive one by one and without an echo, until restore runs.
	// Nil if that is not needed.
	Raw     func() (restore func(), err error)
	Colour  bool
	Unicode bool
	// Dumb terminals cannot move the cursor. They get numbered questions.
	Dumb bool
}

// UI is a terminal with somebody in front of it.
type UI struct {
	in              io.Reader
	out             io.Writer
	size            func() (int, int)
	raw             func() (func(), error)
	colour, unicode bool
	dumb            bool

	start   sync.Once
	input   chan []byte
	pending []byte
	ended   bool
	busy    sync.Mutex // Held by whoever writes.
}

// New returns a UI for the terminal.
func New(c Config) *UI {
	u := &UI{in: c.In, out: c.Out, size: c.Size, raw: c.Raw, colour: c.Colour && !c.Dumb, unicode: c.Unicode, dumb: c.Dumb, input: make(chan []byte)}
	if u.size == nil {
		u.size = func() (int, int) { return 80, 24 }
	}
	if u.raw == nil {
		u.raw = func() (func(), error) { return func() {}, nil }
	}
	return u
}

// Size returns the usable columns and rows. Very odd values are corrected.
func (u *UI) Size() (columns, rows int) {
	columns, rows = u.size()
	if columns <= 0 || rows <= 0 {
		return 80, 24
	}
	return max(columns, 20), max(rows, 6)
}

func (u *UI) write(text string) {
	u.busy.Lock()
	defer u.busy.Unlock()
	_, _ = io.WriteString(u.out, text) // There is nowhere left to report a failure.
}

// Print writes lines. Lines that are too long are cut.
func (u *UI) Print(lines ...Line) {
	columns, _ := u.Size()
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(u.render(l, columns-1) + "\n")
	}
	u.write(b.String())
}

// PrintWhole writes lines and lets the terminal break long ones. It is for
// commands that somebody wants to copy.
func (u *UI) PrintWhole(lines ...Line) {
	for _, l := range lines {
		u.write(u.render(l, 1<<20) + "\n")
	}
}

const (
	busyDelay = 500 * time.Millisecond
	busyStep  = 120 * time.Millisecond
)

// Busy shows that a step is running, if it takes longer than half a second. The
// returned function removes the message.
func (u *UI) Busy(text string) (stop func()) {
	if u.dumb {
		return func() {}
	}
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		select {
		case <-done:
			return
		case <-time.After(busyDelay):
		}
		frames := []string{"|", "/", "-", "\\"}
		tick := time.NewTicker(busyStep)
		defer tick.Stop()
		columns, _ := u.Size()
		for i := 0; ; i++ {
			u.write("\r" + u.render(Line{{Accent, "  " + frames[i%len(frames)]}, {Dim, " " + text}}, columns-1) + "\x1b[K")
			select {
			case <-done:
				u.write("\r\x1b[K")
				return
			case <-tick.C:
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(done)
			<-finished
		})
	}
}

// read delivers input until it ends. A blocked read cannot be stopped, so it runs
// on its own and an interrupt does not have to wait for it.
func (u *UI) read() {
	for {
		buf := make([]byte, 256)
		n, err := u.in.Read(buf)
		if n > 0 {
			u.input <- buf[:n]
		}
		if err != nil {
			close(u.input)
			return
		}
	}
}

// fill waits for more input. It returns false when wait is over.
func (u *UI) fill(ctx context.Context, wait <-chan time.Time) (bool, error) {
	u.start.Do(func() { go u.read() })
	if u.ended {
		return false, ErrCancelled
	}
	select {
	case <-ctx.Done():
		return false, ErrInterrupted
	case <-wait:
		return false, nil
	case data, ok := <-u.input:
		if ctx.Err() != nil {
			return false, ErrInterrupted
		}
		if !ok {
			u.ended = true
			return false, ErrCancelled // The end of the input counts as cancel.
		}
		u.pending = append(u.pending, data...)
		return true, nil
	}
}

// key is a named key, or the text of a character.
type key string

const (
	keyUp, keyDown       key = "up", "down"
	keyPageUp, keyPageDn key = "pgup", "pgdn"
	keyHome, keyEnd      key = "home", "end"
	keyEnter, keyEsc     key = "enter", "esc"
	keySpace, keyErase   key = "space", "erase"
	keyTab, keyBackTab   key = "tab", "backtab"
	keyResize, keyOther  key = "resize", "other"
)

var sequences = map[string]key{
	"[A": keyUp, "[B": keyDown, "OA": keyUp, "OB": keyDown, "[5~": keyPageUp, "[6~": keyPageDn,
	"[H": keyHome, "[F": keyEnd, "OH": keyHome, "OF": keyEnd, "[1~": keyHome, "[4~": keyEnd, "[Z": keyBackTab,
}

// escapeWait tells the Esc key from the start of an arrow key.
const escapeWait = 60 * time.Millisecond

// next returns the next key. It also wakes up when the size changes.
func (u *UI) next(ctx context.Context, columns, rows int) (key, error) {
	for len(u.pending) == 0 {
		more, err := u.fill(ctx, time.After(150*time.Millisecond))
		if err != nil {
			return "", err
		}
		if c, r := u.Size(); !more && (c != columns || r != rows) {
			return keyResize, nil
		}
	}
	if ctx.Err() != nil {
		return "", ErrInterrupted
	}
	first := u.pending[0]
	take := func(n int) string {
		s := string(u.pending[:n])
		u.pending = u.pending[n:]
		return s
	}
	switch {
	case first == 0x03: // Ctrl+C, which is no signal in raw mode.
		u.pending = nil
		return "", ErrInterrupted
	case first == 0x04:
		u.pending = nil
		return "", ErrCancelled
	case first == '\r' || first == '\n':
		if take(1) == "\r" && len(u.pending) > 0 && u.pending[0] == '\n' {
			take(1)
		}
		return keyEnter, nil
	case first == ' ':
		take(1)
		return keySpace, nil
	case first == '\t':
		take(1)
		return keyTab, nil
	case first == 0x7f || first == 0x08:
		take(1)
		return keyErase, nil
	case first == 0x1b:
		if len(u.pending) == 1 {
			if more, err := u.fill(ctx, time.After(escapeWait)); err != nil && !errors.Is(err, ErrCancelled) {
				return "", err
			} else if !more {
				take(1)
				return keyEsc, nil
			}
		}
		// A sequence ends with a letter or with ~.
		if c := u.pending[1]; c == '[' || c == 'O' {
			for i := 2; i < len(u.pending); i++ {
				if b := u.pending[i]; b >= 0x40 && b <= 0x7e {
					if k, ok := sequences[take(i + 1)[1:]]; ok {
						return k, nil
					}
					return keyOther, nil
				}
			}
			u.pending = nil
			return keyOther, nil
		}
		take(1)
		return keyEsc, nil
	case first < 0x20:
		take(1)
		return keyOther, nil
	}
	n := 1
	for n < len(u.pending) && u.pending[n]&0xc0 == 0x80 {
		n++
	}
	return key(take(n)), nil
}

// line reads a line of text, for terminals that cannot move the cursor.
func (u *UI) line(ctx context.Context, question string) (string, error) {
	u.write(u.render(L(question), 1<<20) + " ")
	for {
		if i := strings.IndexAny(string(u.pending), "\r\n"); i >= 0 {
			text := string(u.pending[:i])
			u.pending = u.pending[i+1:]
			return strings.TrimSpace(text), nil
		}
		if _, err := u.fill(ctx, nil); err != nil {
			u.write("\n")
			return "", err
		}
	}
}

// session runs fn with a hidden cursor and single keys, and always restores the
// terminal: after an error, an interrupt and a panic. With full it uses the second
// screen that terminals have, so the text before it stays as it was.
func (u *UI) session(full bool, fn func() error) (err error) {
	restore, err := u.raw()
	if err != nil {
		return err
	}
	on, off := "\x1b[?25l", "\x1b[0m\x1b[?25h"
	if full {
		on, off = "\x1b[?1049h"+on, "\x1b[?1049l"+off
	}
	defer func() {
		u.write(off)
		restore()
	}()
	u.write(on)
	return fn()
}

func up(lines int) string {
	if lines < 1 {
		return "\r\x1b[J"
	}
	return "\r\x1b[" + strconv.Itoa(lines) + "A\x1b[J"
}

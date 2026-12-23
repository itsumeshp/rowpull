package ui

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

type buffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"plain é 日本":          "plain é 日本",
		"\x1b[2J\x1b]0;x\x07": "?[2J?]0;x?",
		"a\r\nb\tc":           "a? b c",
		"\u009b31m\u202eabc":  "?31m?abc",
		"bad\xff":             "bad?",
		"\u200bzero\ufeff":    "?zero?",
	} {
		if got := Clean(in); got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
	}
	if got := CleanLines("a\n\tb\x1b"); got != "a\n\tb?" {
		t.Errorf("CleanLines: %q", got)
	}
}

func TestWidths(t *testing.T) {
	for _, tt := range []struct {
		text  string
		cells int
		want  string
	}{{"short", 5, "short"}, {"longer", 5, "long…"}, {"日本語", 5, "日本…"}, {"日本語", 4, "日…"}, {"x", 0, ""}} {
		if got := Cut(tt.text, tt.cells); got != tt.want || Width(got) > tt.cells {
			t.Errorf("Cut(%q, %d) = %q", tt.text, tt.cells, got)
		}
	}
	long := strings.Repeat("abcdefghij", 5) + " tail 日本語日本語日本語"
	parts := Wrap(long, 12)
	for _, p := range parts {
		if Width(p) > 12 {
			t.Errorf("%q is too wide", p)
		}
	}
	if strings.Join(parts, "") != strings.ReplaceAll(long, " ", "") && !strings.Contains(strings.Join(parts, ""), "tail") {
		t.Errorf("Wrap lost something: %q", parts)
	}
}

func TestCutStart(t *testing.T) {
	for _, tt := range []struct {
		text  string
		cells int
		want  string
	}{{"/a/shop.json", 12, "/a/shop.json"}, {"/a/shop.json", 10, "…shop.json"}, {"日本語", 4, "…語"}, {"abc", 1, "…"}} {
		if got := CutStart(tt.text, tt.cells); got != tt.want {
			t.Errorf("CutStart(%q, %d) = %q, want %q", tt.text, tt.cells, got, tt.want)
		}
	}
}

func TestKeys(t *testing.T) {
	in, feed := io.Pipe()
	u := New(Config{In: in, Out: io.Discard})
	go func() {
		// An arrow key can arrive in pieces.
		for _, part := range []string{"\x1b[A", "\x1b", "[B", "\x1bOA\x1b[5~\x1b[99;5u", "é \r\n\x7f", "\x01q"} {
			_, _ = feed.Write([]byte(part))
			time.Sleep(5 * time.Millisecond)
		}
		_, _ = feed.Write([]byte("\x1b"))
		time.Sleep(3 * escapeWait)
		_, _ = feed.Write([]byte("\x03"))
	}()
	for i, want := range []key{keyUp, keyDown, keyUp, keyPageUp, keyOther, "é", keySpace, keyEnter, keyErase, keyOther, "q", keyEsc} {
		if got, err := u.next(context.Background(), 80, 24); err != nil || got != want {
			t.Fatalf("key %d is %q, want %q (%v)", i, got, want, err)
		}
	}
	if _, err := u.next(context.Background(), 80, 24); !errors.Is(err, ErrInterrupted) {
		t.Errorf("Ctrl+C: %v", err)
	}
}

// Whatever happens in a question, the terminal gets its settings and cursor back.
func TestSessionRestores(t *testing.T) {
	for name, fn := range map[string]func() error{
		"error": func() error { return io.ErrUnexpectedEOF },
		"panic": func() error { panic("boom") },
		"fine":  func() error { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			var out buffer
			restored := false
			u := New(Config{In: strings.NewReader(""), Out: &out, Raw: func() (func(), error) { return func() { restored = true }, nil }})
			func() {
				defer func() { _ = recover() }()
				_ = u.session(true, fn)
			}()
			if !restored || !strings.HasSuffix(out.String(), "\x1b[?1049l\x1b[0m\x1b[?25h") {
				t.Errorf("restored %t, output %q", restored, out.String())
			}
		})
	}
}

func TestBusy(t *testing.T) {
	var out buffer
	u := New(Config{Out: &out})
	u.Busy("quick")()
	if out.String() != "" {
		t.Errorf("a quick step shows %q", out.String())
	}
	stop := u.Busy("slow")
	time.Sleep(busyDelay + 2*busyStep)
	stop()
	stop()
	if text := out.String(); !strings.Contains(text, "slow") || !strings.HasSuffix(text, "\r\x1b[K") {
		t.Errorf("a slow step shows %q", text)
	}
	dumb := buffer{}
	stop = New(Config{Out: &dumb, Dumb: true}).Busy("slow")
	time.Sleep(busyDelay + busyStep)
	if stop(); dumb.String() != "" {
		t.Errorf("a dumb terminal got %q", dumb.String())
	}
}

func TestLocale(t *testing.T) {
	for _, tt := range []struct {
		env  map[string]string
		want bool
	}{
		{map[string]string{"LANG": "en_US.UTF-8"}, true},
		{map[string]string{"LANG": "de_DE.utf8@euro"}, true},
		{map[string]string{"LANG": "en_US.UTF-8", "LC_ALL": "C"}, false},
		{map[string]string{"LANG": "en_US.UTF-8", "LC_CTYPE": "de_DE.ISO-8859-1"}, false},
		{map[string]string{}, false},
	} {
		if got := isUTF8(func(name string) string { return tt.env[name] }); got != tt.want {
			t.Errorf("%v: %t", tt.env, got)
		}
	}
}

package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Ways to leave a question without an answer.
var (
	errQuit        = errors.New("stopped by the user")
	errInterrupted = errors.New("interrupted")
)

// prompter asks questions on a terminal. Questions go to stderr, so that stdout
// stays free for SQL.
type prompter struct {
	in    io.Reader
	out   io.Writer
	lines chan string
}

func newPrompter(in io.Reader, out io.Writer) *prompter { return &prompter{in: in, out: out} }

// read delivers lines until the input ends. A blocked read cannot be stopped, so
// it runs on its own and Ctrl+C does not have to wait for it.
func (p *prompter) read() {
	r := bufio.NewReader(p.in)
	for {
		line, err := r.ReadString('\n')
		if err == nil || line != "" {
			p.lines <- line
		}
		if err != nil {
			close(p.lines)
			return
		}
	}
}

func (p *prompter) say(format string, args ...any) { _, _ = fmt.Fprintf(p.out, format+"\n", args...) }

// line asks for free text. The end of the input counts as quit.
func (p *prompter) line(ctx context.Context, question string) (string, error) {
	if p.lines == nil {
		p.lines = make(chan string)
		go p.read()
	}
	_, _ = fmt.Fprint(p.out, question+" ")
	select {
	case <-ctx.Done():
		p.say("")
		return "", errInterrupted
	case text, ok := <-p.lines:
		if ctx.Err() != nil {
			p.say("")
			return "", errInterrupted
		}
		if !ok {
			p.say("")
			return "", errQuit
		}
		return strings.TrimSpace(text), nil
	}
}

// option is one possible answer. The first letter of the word is its key.
type option struct {
	word string
	hint string // Shown after the word, for example the mask.
}

// choose asks until the answer is one of the options. It accepts the letter or
// the word. With an empty fallback, Enter alone is not an answer.
func (p *prompter) choose(ctx context.Context, fallback string, options ...option) (string, error) {
	parts := make([]string, len(options))
	for i, o := range options {
		parts[i] = "[" + o.word[:1] + "]" + o.word[1:]
		if o.hint != "" {
			parts[i] += " " + o.hint
		}
	}
	question := "  " + strings.Join(parts, "  ")
	if fallback != "" {
		question += "  (Enter = " + fallback + ")"
	}
	for {
		answer, err := p.line(ctx, question+" >")
		if err != nil {
			return "", err
		}
		answer = strings.ToLower(answer)
		if answer == "" && fallback != "" {
			return fallback, nil
		}
		for _, o := range options {
			if answer == o.word || answer == o.word[:1] {
				return o.word, nil
			}
		}
		if answer == "" {
			p.say("  There is no safe default here, so please choose.")
		} else {
			p.say("  Please type one of the letters in brackets.")
		}
	}
}

// yes asks a yes or no question.
func (p *prompter) yes(ctx context.Context, question string, fallback bool) (bool, error) {
	hint := "[y/N]"
	if fallback {
		hint = "[Y/n]"
	}
	for {
		answer, err := p.line(ctx, question+" "+hint)
		if err != nil {
			return false, err
		}
		switch strings.ToLower(answer) {
		case "":
			return fallback, nil
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		case "q", "quit":
			return false, errQuit
		}
		p.say("  Please type y or n, or q to stop.")
	}
}

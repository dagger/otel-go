package gotest

import (
	"io"
	"strings"
)

// test2json attributes process-wide diagnostics to whichever test printed
// last. Recognize them in the package's output stream, before logging or
// buffering anything on that test. Verbose output goes straight through Run.
type packageOutput struct {
	pkg   string
	ps    *testSpan
	spans map[string]*testSpan
	out   io.Writer // non-verbose output, if requested

	// Hold only a possible signature, not whole lines or reports. A race
	// starts with two lines; a separator alone is ordinary output.
	separator, head outputFragment
	midLine         bool // the current line no longer matches a signature
	inRace          bool
	dump            *timeoutDump
}

type outputFragment struct {
	test string
	text string
}

const (
	raceSeparator = "=================="
	raceWarning   = "WARNING: DATA RACE"
)

func (p *packageOutput) write(test, text string) {
	for part := range strings.Lines(text) {
		if p.dump != nil {
			p.diagnostic(part)
		} else {
			p.writePart(outputFragment{test, part})
		}
	}
}

// writePart consumes at most one line, which may span several output events.
func (p *packageOutput) writePart(part outputFragment) {
	line := p.head.text + part.text
	body, complete := strings.CutSuffix(line, "\n")
	body = strings.TrimSuffix(body, "\r")
	start := !p.midLine
	if start && !complete && (strings.HasPrefix(raceSeparator, body) ||
		(p.separator.text != "" && strings.HasPrefix(raceWarning, body)) ||
		(len(line) < len(timeoutPanicPrefix) && strings.HasPrefix(timeoutPanicPrefix, line))) {
		if p.head.text == "" {
			p.head.test = part.test
		}
		p.head.text = line
		return
	}
	head := p.head
	p.head = outputFragment{}
	p.midLine = !complete

	if p.separator.text != "" {
		if body == raceWarning {
			p.inRace = true
			p.diagnostic(p.separator.text)
		} else {
			p.ordinary(p.separator)
		}
		p.separator = outputFragment{}
	}
	switch {
	case start && strings.HasPrefix(line, timeoutPanicPrefix):
		// Unlike a race report, a timeout takes over until package end.
		p.dump = &timeoutDump{retained: p.ps != nil && p.ps.streams != nil}
		p.diagnostic(line)
	case p.inRace:
		p.diagnostic(line)
		if start && body == raceSeparator {
			p.inRace = false
		}
	case start && body == raceSeparator:
		if head.text != "" {
			part.test = head.test
		}
		p.separator = outputFragment{part.test, line}
	default:
		p.ordinary(head)
		p.ordinary(part)
	}
}

// Return unconfirmed markers to their test before its output is closed.
// Once a report starts, test results don't affect the package's stream.
func (p *packageOutput) finishTest(test string) {
	if !p.inRace && (p.separator.test == test || p.head.test == test) {
		p.flushPending()
	}
}

func (p *packageOutput) flushPending() {
	p.ordinary(p.separator)
	p.ordinary(p.head)
	p.separator, p.head = outputFragment{}, outputFragment{}
}

func (p *packageOutput) flush() {
	if p.inRace && p.head.text != "" {
		p.diagnostic(p.head.text)
	} else {
		p.flushPending()
	}
	if p.dump != nil && p.out != nil {
		p.dump.flush(p.out)
	}
}

func (p *packageOutput) diagnostic(text string) {
	if p.ps != nil && p.ps.streams != nil {
		_, _ = io.WriteString(p.ps.streams.Stdout, text)
	}
	if p.out != nil {
		if p.dump != nil {
			p.dump.copyTo(p.out, text)
		} else {
			_, _ = io.WriteString(p.out, text)
		}
	}
}

func (p *packageOutput) ordinary(f outputFragment) {
	if f.text == "" {
		return
	}
	trimmed := strings.TrimSpace(f.text)
	if f.test == "" {
		if trimmed == "PASS" {
			return
		}
		if p.out != nil {
			_, _ = io.WriteString(p.out, f.text)
		}
		if p.ps != nil && p.ps.streams != nil {
			if isBuildFailedLine(p.pkg, f.text) {
				// The fail event names the build whose output goes first.
				p.ps.heldOutput += f.text
			} else {
				_, _ = io.WriteString(p.ps.streams.Stdout, f.text)
			}
		}
		return
	}

	ts := p.spans[p.pkg+"/"+f.test]
	if ts == nil {
		return
	}
	if p.out != nil {
		ts.bufferedOut.WriteString(f.text)
	}
	// Keep test framing lines out of the span logs.
	if trimmed == "" ||
		strings.HasPrefix(trimmed, "=== RUN") ||
		strings.HasPrefix(trimmed, "=== PAUSE") ||
		strings.HasPrefix(trimmed, "=== CONT") ||
		strings.HasPrefix(trimmed, "--- PASS") ||
		strings.HasPrefix(trimmed, "--- FAIL") ||
		strings.HasPrefix(trimmed, "--- SKIP") {
		return
	}
	ts.output.WriteString(f.text)
	if ts.streams != nil {
		_, _ = io.WriteString(ts.streams.Stdout, f.text)
	}
}

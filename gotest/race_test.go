package gotest_test

import (
	"strings"
	"testing"

	"github.com/dagger/otel-go/gotest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
)

const raceReport = `==================
WARNING: DATA RACE
Read at 0x000000600000 by goroutine 9:
  example.com/p.read()
      /src/p.go:10 +0x12

Previous write at 0x000000600000 by goroutine 8:
  example.com/p.write()
      /src/p.go:20 +0x34
==================
`

// test2json attributes the process-wide report to the last test to print,
// even when that parallel test has already printed its PASS line.
func TestRaceReportOnPassingParallelTest(t *testing.T) {
	t.Parallel()

	ev := testEvent("p")
	events := []gotest.TestEvent{
		ev("start", "", ""),
		ev("run", "TestOther", ""),
		ev("pause", "TestOther", ""),
		ev("run", "TestWorker", ""),
		ev("pause", "TestWorker", ""),
		ev("cont", "TestWorker", ""),
		ev("cont", "TestOther", ""),
		ev("output", "TestOther", "ordinary output\n"),
		ev("output", "TestOther", "--- PASS: TestOther (0.01s)\n"),
	}
	for line := range strings.Lines(raceReport) {
		events = append(events, ev("output", "TestOther", line))
	}
	const failure = "    testing.go:123: race detected during execution of test\n"
	events = append(events,
		ev("pass", "TestOther", ""),
		ev("output", "TestWorker", failure),
		ev("fail", "TestWorker", ""),
		ev("output", "", "FAIL\n"),
		ev("fail", "", ""),
	)

	spans, out, logs := runWithOutput(t, events)
	assert.Equal(t, raceReport+failure+"FAIL\n", out)
	pkg := findSpan(spans, "p")
	require.NotNil(t, pkg)
	assert.Equal(t, codes.Error, pkg.Status().Code)
	assert.Equal(t, raceReport+"FAIL\n", logsOn(logs.Records(), pkg))
	other := findSpan(spans, "TestOther")
	require.NotNil(t, other)
	assert.Equal(t, "ordinary output\n", logsOn(logs.Records(), other))
	continued := findContinuationSpanFor(spans, other)
	require.NotNil(t, continued)
	assert.Equal(t, codes.Ok, continued.Status().Code)
	worker := findSpan(spans, "TestWorker")
	require.NotNil(t, worker)
	assert.Equal(t, failure, logsOn(logs.Records(), worker))
	continued = findContinuationSpanFor(spans, worker)
	require.NotNil(t, continued)
	assert.Equal(t, codes.Error, continued.Status().Code)
}

func TestRaceReportsSplitAcrossEvents(t *testing.T) {
	t.Parallel()

	// Split every line of the first report, including both separators.
	// The next event finishes it and contains a second complete report
	// surrounded by ordinary output from the same test.
	ev := testEvent("p")
	second := strings.ReplaceAll(raceReport, "0x000000600000", "0x000000600008")
	for _, result := range []string{"fail", "pass", "skip"} {
		t.Run(result, func(t *testing.T) {
			events := []gotest.TestEvent{
				ev("start", "", ""),
				ev("run", "TestA", ""),
				ev("output", "TestA", "before\n"+raceReport[:1]),
			}
			for i := 1; i < len(raceReport)-1; i++ {
				events = append(events, ev("output", "TestA", raceReport[i:i+1]))
			}
			events = append(events,
				ev("output", "TestA", "\nbetween\n"+second+"after\n"),
				ev(result, "TestA", ""),
				ev("fail", "", ""),
			)

			const ordinary = "before\nbetween\nafter\n"
			want := raceReport + second
			if result == "fail" {
				want += ordinary
			}
			spans, out, logs := runWithOutput(t, events)
			assert.Equal(t, want, out)
			assert.Equal(t, raceReport+second, logsOn(logs.Records(), findSpan(spans, "p")))
			assert.Equal(t, ordinary, logsOn(logs.Records(), findSpan(spans, "TestA")))

			_, out = runWithoutLogs(t, events)
			assert.Equal(t, want, out)
			_, out = runWithoutLogs(t, events, gotest.WithVerbose(true))
			assert.Equal(t, "before\n"+raceReport+"between\n"+second+"after\n", out)
		})
	}
}

func TestRaceSeparatorsAfterPartialOutput(t *testing.T) {
	t.Parallel()

	// A progress write without a newline can share a line with either
	// separator. Only the text before the opening separator belongs to A.
	const footer = "==================\n"
	withDot := strings.TrimSuffix(raceReport, footer) + "." + footer
	for _, tc := range []struct {
		name, progress, report string
		split                  bool
	}{
		{"opening", "progress...", raceReport, false},
		{"closing", "", withDot, false},
		{"both split", "progress...", withDot, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := testEvent("p")
			events := []gotest.TestEvent{
				ev("start", "", ""),
				ev("run", "TestA", ""),
			}
			for line := range strings.Lines(tc.progress + tc.report) {
				if tc.split && strings.HasSuffix(line, footer) {
					cut := len(line) - 8
					events = append(events, ev("output", "TestA", line[:cut]))
					line = line[cut:]
				}
				events = append(events, ev("output", "TestA", line))
			}
			events = append(events,
				ev("pass", "TestA", ""),
				ev("run", "TestB", ""),
				ev("output", "TestB", "later detail\n"),
				ev("pass", "TestB", ""),
				ev("fail", "", ""),
			)

			spans, out, logs := runWithOutput(t, events)
			assert.Equal(t, tc.report, out)
			assert.Equal(t, tc.report, logsOn(logs.Records(), findSpan(spans, "p")))
			assert.Equal(t, tc.progress, logsOn(logs.Records(), findSpan(spans, "TestA")))
			assert.Equal(t, "later detail\n", logsOn(logs.Records(), findSpan(spans, "TestB")))
			_, out = runWithoutLogs(t, events, gotest.WithVerbose(true))
			assert.Equal(t, tc.progress+tc.report+"later detail\n", out)
		})
	}
}

func TestPackageRaceReportAndTimeout(t *testing.T) {
	t.Parallel()

	p, other := testEvent("p"), testEvent("other")
	const panicText = "panic: test timed out after 1s\ngoroutine 1 [running]:\n"
	spans, out, logs := runWithOutput(t, []gotest.TestEvent{
		p("start", "", ""),
		other("start", "", ""),
		other("run", "TestOther", ""),
		p("output", "", raceReport[:50]),
		other("output", "TestOther", "unrelated\n"),
		p("output", "", raceReport[50:]+"package output\n"),
		other("pass", "TestOther", ""),
		other("pass", "", ""),
		p("run", "TestA", ""),
		p("output", "TestA", raceReport+"quiet\npanic: test ti"),
		p("output", "TestA", "med out after 1s\ngoroutine 1 [running]:\n"),
		p("pass", "TestA", ""),
		p("output", "", "FAIL\n"),
		p("fail", "", ""),
	})

	want := raceReport + "package output\n" + raceReport + panicText + "FAIL\n"
	assert.Equal(t, want, out)
	assert.Equal(t, want, logsOn(logs.Records(), findSpan(spans, "p")))
	assert.Equal(t, "quiet\n", logsOn(logs.Records(), findSpan(spans, "TestA")))
	assert.Equal(t, "unrelated\n", logsOn(logs.Records(), findSpan(spans, "TestOther")))
	assert.Empty(t, logsOn(logs.Records(), findSpan(spans, "other")))
}

func TestOrdinaryRaceTextStaysOnTest(t *testing.T) {
	t.Parallel()

	ev := testEvent("p")
	const text = "log: WARNING: DATA RACE\nprogress...==================\nWARNING: DATA RACE example\n==================\n"
	spans, out, logs := runWithOutput(t, []gotest.TestEvent{
		ev("start", "", ""),
		ev("run", "TestA", ""),
		ev("output", "TestA", text),
		ev("pass", "TestA", ""),
		ev("pass", "", ""),
	})
	assert.Empty(t, out)
	assert.Empty(t, logsOn(logs.Records(), findSpan(spans, "p")))
	assert.Equal(t, text, logsOn(logs.Records(), findSpan(spans, "TestA")))
}

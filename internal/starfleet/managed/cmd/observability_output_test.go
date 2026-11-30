package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pgEdge/pgedge-cli/internal/starfleet/managed/api"
	"github.com/pgEdge/pgedge-cli/internal/testsupport"
)

// mixedLogsBody mixes levels and cases. The ERROR record is in the
// middle, where a head-and-tail read would lose it.
const mixedLogsBody = `{"logs":[` +
	`{"level":"log","message":"checkpoint complete","time":1786988160069},` +
	`{"level":"ERROR","message":"relation \"t\" does not exist",` +
	`"time":1786988160065},` +
	`{"level":"warning","message":"Relation t is bloated",` +
	`"time":1786988160063},` +
	`{"message":"no level here","time":1786988160062}]}`

// logsBodyOf returns n log-level records, for the --max-lines note.
func logsBodyOf(n int) string {
	recs := make([]string, n)
	for i := range recs {
		recs[i] = fmt.Sprintf(
			`{"level":"log","message":"m%d","time":%d}`,
			i, 1786988160000+int64(n-i))
	}
	return `{"logs":[` + strings.Join(recs, ",") + `]}`
}

func TestLogsFilterAndCountLine(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		args       []string
		wantOut    []string
		notOut     []string
		wantErr    []string
		notErr     []string
		wantNoLine bool
	}{
		{
			name:    "unfiltered prints a count and span",
			body:    mixedLogsBody,
			wantOut: []string{"checkpoint complete", "no level here"},
			wantErr: []string{"4 records, 2026-08-17T17:36:00.062Z to " +
				"2026-08-17T17:36:00.069Z."},
			notErr: []string{"--max-lines limit"},
		},
		{
			name:    "level matches in any case and drops records with none",
			body:    mixedLogsBody,
			args:    []string{"--level", "error,Warning"},
			wantOut: []string{"does not exist", "is bloated"},
			notOut:  []string{"checkpoint complete", "no level here"},
			wantErr: []string{"2 of 4 fetched records match"},
		},
		{
			name:    "contains matches the message in any case",
			body:    mixedLogsBody,
			args:    []string{"--contains", "RELATION"},
			wantOut: []string{"does not exist", "is bloated"},
			notOut:  []string{"checkpoint complete"},
			wantErr: []string{"2 of 4 fetched records match"},
		},
		{
			name:    "level and contains must both match",
			body:    mixedLogsBody,
			args:    []string{"--level", "error", "--contains", "bloated"},
			notOut:  []string{"does not exist", "is bloated"},
			wantErr: []string{"0 of 4 fetched records match."},
		},
		{
			name:    "a full default page says older records were not read",
			body:    logsBodyOf(logsMaxLinesDefault),
			wantErr: []string{"--max-lines limit of 100", "raise --max-lines"},
		},
		{
			name: "a filter on a full page still warns",
			body: logsBodyOf(logsMaxLinesDefault),
			args: []string{"--level", "error"},
			wantErr: []string{"0 of 100 fetched records match.", "limit of 100",
				"--end-time 2026-08-17T17:36:00.001Z"},
		},
		{
			name:    "a page short of an explicit limit does not warn",
			body:    logsBodyOf(logsMaxLinesDefault),
			args:    []string{"--max-lines", "500"},
			wantErr: []string{"100 records"},
			notErr:  []string{"--max-lines limit"},
		},
		{
			name: "at the maximum the note cannot say raise",
			body: logsBodyOf(logsMaxLinesMax),
			args: []string{"--max-lines", "1000"},
			wantErr: []string{"limit of 1000",
				"read again with --end-time 2026-08-17T17:36:00.001Z"},
			notErr: []string{"raise --max-lines"},
		},
	}
	for _, cmdArgs := range [][]string{
		{"database", "logs", testDatabaseID},
		{"database", "branch", "logs", testDatabaseID, testBranchID},
	} {
		for _, tc := range tests {
			t.Run(cmdArgs[1]+"/"+tc.name, func(t *testing.T) {
				rt, out, errb := testsupport.NewRuntime(t, "", "text")
				url := testsupport.NewAuthedServer(t,
					testsupport.JSONHandler(http.StatusOK, tc.body))
				args := append(append([]string{}, cmdArgs...), tc.args...)
				if err := runAuthed(t, rt, out, url, args...); err != nil {
					t.Fatalf("logs: %v", err)
				}
				for _, w := range tc.wantOut {
					if !strings.Contains(out.String(), w) {
						t.Errorf("stdout missing %q:\n%s", w, out.String())
					}
				}
				for _, w := range tc.notOut {
					if strings.Contains(out.String(), w) {
						t.Errorf("stdout has %q:\n%s", w, out.String())
					}
				}
				for _, w := range tc.wantErr {
					if !strings.Contains(errb.String(), w) {
						t.Errorf("stderr missing %q:\n%s", w, errb.String())
					}
				}
				for _, w := range tc.notErr {
					if strings.Contains(errb.String(), w) {
						t.Errorf("stderr has %q:\n%s", w, errb.String())
					}
				}
			})
		}
	}
}

func TestLogsFilterAppliesToJSON(t *testing.T) {
	rt, out, errb := testsupport.NewRuntime(t, "", "json")
	url := testsupport.NewAuthedServer(t,
		testsupport.JSONHandler(http.StatusOK, mixedLogsBody))
	if err := runAuthed(t, rt, out, url, "database", "logs",
		testDatabaseID, "--level", "error"); err != nil {
		t.Fatalf("logs: %v", err)
	}
	var got api.DatabaseLogsResponse
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out.String())
	}
	if len(got.Logs) != 1 || got.Logs[0]["level"] != "ERROR" {
		t.Errorf("logs = %v, want the one ERROR record", got.Logs)
	}
	if errb.Len() != 0 {
		t.Errorf("json mode wrote to stderr: %q", errb.String())
	}
}

// TestNewFlagChecksPrecedeTheClient runs with no credentials: a test
// that supplies them cannot see a check that moved after clientFromCmd.
func TestNewFlagChecksPrecedeTheClient(t *testing.T) {
	tests := []struct {
		name   string
		format string
		args   []string
	}{
		{"empty level", "text",
			[]string{"database", "logs", testDatabaseID, "--level", "error,"}},
		{"level given no value", "text",
			[]string{"database", "logs", testDatabaseID, "--level", ""}},
		{"empty contains", "json",
			[]string{"database", "branch", "logs", testDatabaseID,
				testBranchID, "--contains", ""}},
		{"every with text", "text",
			[]string{"database", "metrics", testDatabaseID, "--every", "10m"}},
		{"every below a second", "json",
			[]string{"database", "branch", "metrics", testDatabaseID,
				testBranchID, "--every", "500ms"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rt, out, _ := testsupport.NewRuntime(t, "", tc.format)
			err := runManaged(t, rt, out, tc.args...)
			if !isUsageExit(err) {
				t.Errorf("err = %v, want exit %d (auth instead means the "+
					"client is built before the check)", err, ExitUsage)
			}
		})
	}
}

func TestMetricsSampleCountIgnoresInstanceTies(t *testing.T) {
	rt, out, errb := testsupport.NewRuntime(t, "", "text")
	url := testsupport.NewAuthedServer(t,
		testsupport.JSONHandler(http.StatusOK, tiedMetricsBody))
	if err := runAuthed(t, rt, out, url, "database", "metrics",
		testDatabaseID); err != nil {
		t.Fatalf("metrics: %v", err)
	}
	if !strings.Contains(errb.String(), "MIN and MAX span 1 sample in") {
		t.Errorf("two instances at one time counted as two:\n%s",
			errb.String())
	}
}

// TestLogsFilterKeepsAnEmptyBodyAsSent: a filter must not turn a body
// with no logs into a different JSON shape than the unfiltered read.
func TestLogsFilterKeepsAnEmptyBodyAsSent(t *testing.T) {
	for _, body := range []string{"null", `{}`, `{"logs":null}`} {
		t.Run(body, func(t *testing.T) {
			read := func(extra ...string) string {
				rt, out, _ := testsupport.NewRuntime(t, "", "json")
				url := testsupport.NewAuthedServer(t,
					testsupport.JSONHandler(http.StatusOK, body))
				if err := runAuthed(t, rt, out, url, append([]string{
					"database", "logs", testDatabaseID}, extra...)...); err != nil {
					t.Fatalf("logs: %v", err)
				}
				return out.String()
			}
			plain, filtered := read(), read("--level", "error")
			if plain != filtered {
				t.Errorf("unfiltered %q, filtered %q", plain, filtered)
			}
		})
	}
}

func TestMetricsTextSummarisesEverySample(t *testing.T) {
	rt, out, errb := testsupport.NewRuntime(t, "", "text")
	url := testsupport.NewAuthedServer(t,
		testsupport.JSONHandler(http.StatusOK, managedMetricsBody))
	if err := runAuthed(t, rt, out, url, "database", "metrics",
		testDatabaseID); err != nil {
		t.Fatalf("metrics: %v", err)
	}
	rows := map[string][]string{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()),
		"\n") {
		f := strings.Fields(line)
		rows[f[0]] = f[1:]
	}
	want := map[string][]string{
		"METRIC":            {"VALUE", "MIN", "MAX"},
		"cpu_seconds_total": {"283.303779", "270.734698", "283.303779"},
		"instance_name":     {"db-1", "-", "-"},
		"memory_used_bytes": {"930353152", "930353152", "931725312"},
	}
	for k, w := range want {
		if strings.Join(rows[k], " ") != strings.Join(w, " ") {
			t.Errorf("%s = %v, want %v", k, rows[k], w)
		}
	}
	if !strings.Contains(errb.String(), "MIN and MAX span 2 samples") {
		t.Errorf("stderr has no sample count:\n%s", errb.String())
	}
}

// TestMetricsTextKeepsAColumnThePartialSampleLacks: with no complete
// sample, VALUE comes from a row shorter than the columns, and the
// metrics past its end still need their MIN and MAX.
func TestMetricsTextKeepsAColumnThePartialSampleLacks(t *testing.T) {
	rt, out, _ := testsupport.NewRuntime(t, "", "text")
	url := testsupport.NewAuthedServer(t, testsupport.JSONHandler(
		http.StatusOK, `{"series":[{"name":"","columns":["time","a","b"],`+
			`"values":[[1000,null,9],[2000,2]]}]}`))
	if err := runAuthed(t, rt, out, url, "database", "metrics",
		testDatabaseID); err != nil {
		t.Fatalf("metrics: %v", err)
	}
	for _, line := range strings.Split(out.String(), "\n") {
		if f := strings.Fields(line); len(f) > 0 && f[0] == "b" {
			if got := strings.Join(f[1:], " "); got != "- 9 9" {
				t.Errorf("b = %q, want \"- 9 9\"", got)
			}
			return
		}
	}
	t.Errorf("no row for b:\n%s", out.String())
}

func TestMetricsEvery(t *testing.T) {
	t.Run("thins json to the newest sample per bucket",
		func(t *testing.T) {
			rt, out, _ := testsupport.NewRuntime(t, "", "json")
			url := testsupport.NewAuthedServer(t,
				testsupport.JSONHandler(http.StatusOK, managedMetricsBody))
			if err := runAuthed(t, rt, out, url, "database", "branch",
				"metrics", testDatabaseID, testBranchID,
				"--every", "1h"); err != nil {
				t.Fatalf("metrics: %v", err)
			}
			var got api.MetricSeriesContainer
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatalf("stdout is not JSON: %v", err)
			}
			// Both fixture samples fall in one epoch-aligned hour.
			if len(got.Series) != 1 || len(got.Series[0].Values) != 1 ||
				got.Series[0].Values[0][0] != 283.303779 {
				t.Errorf("series = %v, want only the newer sample",
					got.Series)
			}
		})
}

func TestThinSeries(t *testing.T) {
	cols := []string{"v", "time"}
	tests := []struct {
		name   string
		cols   []string
		values [][]interface{}
		want   []interface{} // the v cell of each kept row, in order
	}{
		{
			name: "newest per bucket, order kept",
			cols: cols,
			values: [][]interface{}{
				{1.0, 0.0}, {2.0, 30000.0}, {3.0, 60000.0}, {4.0, 90000.0},
			},
			want: []interface{}{2.0, 4.0},
		},
		{
			name: "rows sharing the newest time are all kept",
			cols: cols,
			values: [][]interface{}{
				{1.0, 0.0}, {2.0, 30000.0}, {3.0, 30000.0},
			},
			want: []interface{}{2.0, 3.0},
		},
		{
			name:   "a row with no readable time is kept",
			cols:   cols,
			values: [][]interface{}{{1.0, 0.0}, {2.0, 30000.0}, {3.0, nil}},
			want:   []interface{}{2.0, 3.0},
		},
		{
			name:   "no time column returns the series whole",
			cols:   []string{"v"},
			values: [][]interface{}{{1.0}, {2.0}},
			want:   []interface{}{1.0, 2.0},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := thinSeries(api.MetricSeries{
				Columns: tc.cols, Values: tc.values}, time.Minute)
			var vs []interface{}
			for _, row := range got.Values {
				vs = append(vs, row[0])
			}
			if fmt.Sprint(vs) != fmt.Sprint(tc.want) {
				t.Errorf("kept %v, want %v", vs, tc.want)
			}
		})
	}
}

// TestThinSeriesKeepsSubMillisecondEvery: truncating 10m500us to 10m
// moves the bucket edges, and with them which rows survive.
func TestThinSeriesKeepsSubMillisecondEvery(t *testing.T) {
	got := thinSeries(api.MetricSeries{
		Columns: []string{"time"},
		Values: [][]interface{}{
			{1776001480000.0}, {1776002080000.0}, {1776002140000.0},
		},
	}, 10*time.Minute+500*time.Microsecond)
	want := "[[1.77600208e+12] [1.77600214e+12]]"
	if fmt.Sprint(got.Values) != want {
		t.Errorf("kept %v, want %s", got.Values, want)
	}
}

func isUsageExit(err error) bool {
	var ee *ExitError
	return asExitError(err, &ee) && ee.Code() == ExitUsage
}

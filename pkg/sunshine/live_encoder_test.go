package sunshine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEncoderProblem(t *testing.T) {
	const vaapi = "Info: Found H.264 encoder: h264_vaapi [vaapi]\n"
	const soft = "Info: Found H.264 encoder: libx264 [software]\n"
	for name, tc := range map[string]struct {
		log, encoder string
		want         string // a part of the problem, or "" for none
	}{
		"software needs no check":  {"anything\n", "software", ""},
		"picked":                   {"a\n" + vaapi + "b\n", "vaapi", ""},
		"fell back":                {"a\n" + soft + "b\n", "vaapi", "Found H.264 encoder: libx264 [software]"},
		"error then fallback":      {"Error: Couldn't find any working encoder matching [vaapi]\n" + soft, "vaapi", "Couldn't find any working encoder matching [vaapi]"},
		"no wording":               {"a\nb\n", "nvenc", "no line shows"},
		"other encoder":            {vaapi, "nvenc", "Found H.264 encoder: h264_vaapi"},
		"vaapi line then software": {vaapi + soft, "vaapi", "Found H.264 encoder: libx264 [software]"},
	} {
		t.Run(name, func(t *testing.T) {
			got := encoderProblem(tc.log, tc.encoder)
			if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
				t.Fatalf("encoderProblem = %q, want %q", got, tc.want)
			}
			if tc.want == "no line shows" && !strings.Contains(got, "b\n") {
				t.Fatalf("the log tail is missing: %q", got)
			}
		})
	}
}

// The log keeps every start of Sunshine: the check reads only the latest one.
func TestEncoderProblemLatestStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sunshine.log")
	g := &liveGuest{t: t, log: path}
	appendLog := func(text string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if _, err := f.WriteString(text); err != nil {
			t.Fatal(err)
		}
	}
	startAgain := func() { g.from = len(read(t, path)) } // what start does before it starts Sunshine

	// An earlier start that picked vaapi must not hide a later one that
	// logged no encoder.
	appendLog("Info: Found H.264 encoder: h264_vaapi [vaapi]\nInfo: Configuration UI available\n")
	startAgain()
	appendLog("Info: Configuration UI available\n")
	if got := encoderProblem(read(t, path), "vaapi"); got != "" {
		t.Fatalf("the whole log shows vaapi picked, as the test must not rely on: %q", got)
	}
	if got := encoderProblem(g.current(), "vaapi"); !strings.Contains(got, "no line shows") {
		t.Fatalf("the later start is hidden: %q", got)
	}

	// An earlier start that failed must not fail a later one that picked it.
	startAgain()
	appendLog("Error: Couldn't find any working encoder matching [vaapi]\n")
	startAgain()
	appendLog("Info: Found H.264 encoder: h264_vaapi [vaapi]\n")
	if got := encoderProblem(g.current(), "vaapi"); got != "" {
		t.Fatalf("the earlier failure is held against the later start: %q", got)
	}
}

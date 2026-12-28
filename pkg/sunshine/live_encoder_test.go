package sunshine

import (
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
		"software needs no check": {"anything\n", "software", ""},
		"picked":                  {"a\n" + vaapi + "b\n", "vaapi", ""},
		"fell back":               {"a\n" + soft + "b\n", "vaapi", "Found H.264 encoder: libx264 [software]"},
		"no wording":              {"a\nb\n", "nvenc", "no line shows"},
		"other encoder":           {vaapi, "nvenc", "Found H.264 encoder: h264_vaapi"},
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

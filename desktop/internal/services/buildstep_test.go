package services

import "testing"

func TestParseBuildStep(t *testing.T) {
	for line, want := range map[string][2]int{
		"#7 [claude-code 2/3] RUN set -eux;":        {2, 3},
		"#7 [stage-1  2/12] COPY a b":               {2, 12},
		"#12 [ 1/12] FROM docker.io/library/alpine": {1, 12},
		"#12 [2/2] RUN true":                        {2, 2},
		"#12 [linux/arm64 stage-1 3/4] RUN true":    {3, 4},
		"#3 [internal] load build definition":       {},
		"#7 sha256:0a1b 10.49MB / 50.33MB 1.2s":     {},
		"#7 DONE 2.1s":                              {},
		"echo #7 [a 1/2] RUN":                       {},
		"#7 [a 3/2] RUN":                            {},
		"#7 [a 0/2] RUN":                            {},
		"#7 [a 1/9999] RUN":                         {},
		"":                                          {},
	} {
		step, steps, ok := parseBuildStep(line)
		if [2]int{step, steps} != want || ok != (want != [2]int{}) {
			t.Errorf("parseBuildStep(%q) = %d, %d, %v, want %v", line, step, steps, ok, want)
		}
	}
}

func FuzzParseBuildStep(f *testing.F) {
	f.Add("#7 [stage-1  2/12] COPY a b")
	f.Add("#1 [ 0001/1000]")
	f.Add("#7 [a b 1/2] RUN")
	f.Fuzz(func(t *testing.T, line string) {
		step, steps, ok := parseBuildStep(line)
		if !ok && (step != 0 || steps != 0) || ok && (step < 1 || step > steps || steps > maxBuildSteps) {
			t.Errorf("parseBuildStep(%q) = %d, %d, %v", line, step, steps, ok)
		}
	})
}
